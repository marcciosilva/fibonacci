// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Package storetest provides a conformance suite for store.Store implementations.
//
// Every implementation runs the same suite, so the contract documented on
// store.Store is enforced in one place and a new backend only needs a factory.
package storetest

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marcciosilva/fibonacci/internal/fibonacci"
	"github.com/marcciosilva/fibonacci/internal/store"
)

// Factory returns a new, empty store. It is called once per subtest.
type Factory func(t *testing.T) store.Store

// Run runs the conformance suite against the stores returned by newStore.
func Run(t *testing.T, newStore Factory) {
	t.Helper()

	for _, tc := range []struct {
		name string
		fn   func(*testing.T, store.Store)
	}{
		{"Empty", testEmpty},
		{"AppendAndRange", testAppendAndRange},
		{"AppendIncrementally", testAppendIncrementally},
		{"AppendStale", testAppendStale},
		{"AppendGap", testAppendGap},
		{"AppendEmpty", testAppendEmpty},
		{"NegativeLength", testNegativeLength},
		{"BigTerms", testBigTerms},
		{"ConcurrentAppend", testConcurrentAppend},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.fn(t, newStore(t))
		})
	}
}

func testEmpty(t *testing.T, st store.Store) {
	for _, n := range []int{0, 1, 100} {
		got, err := st.Range(t.Context(), n)
		require.NoError(t, err)
		assert.Empty(t, got, "n=%d", n)
	}
}

func testAppendAndRange(t *testing.T, st store.Store) {
	terms := sequence(t, 10)

	require.NoError(t, st.Append(t.Context(), 0, terms))

	for _, n := range []int{0, 1, 5, 10, 11, 1000} {
		got, err := st.Range(t.Context(), n)
		require.NoError(t, err)

		assert.Equal(t, terms[:min(n, len(terms))], nonNil(got), "n=%d", n)
	}
}

func testAppendIncrementally(t *testing.T, st store.Store) {
	terms := sequence(t, 30)

	for _, bounds := range [][2]int{{0, 1}, {1, 2}, {2, 10}, {10, 30}} {
		require.NoError(t, st.Append(t.Context(), bounds[0], terms[bounds[0]:bounds[1]]))
	}

	assertContents(t, st, terms)
}

// testAppendStale covers the common race: two writers computed the same terms,
// and the slower one must not duplicate them.
func testAppendStale(t *testing.T, st store.Store) {
	terms := sequence(t, 10)

	require.NoError(t, st.Append(t.Context(), 0, terms))
	require.NoError(t, st.Append(t.Context(), 0, terms))
	require.NoError(t, st.Append(t.Context(), 5, terms[5:]))

	assertContents(t, st, terms)
}

func testAppendGap(t *testing.T, st store.Store) {
	terms := sequence(t, 10)

	require.NoError(t, st.Append(t.Context(), 5, terms[5:]))
	assertContents(t, st, nil)

	require.NoError(t, st.Append(t.Context(), 0, terms[:3]))
	require.NoError(t, st.Append(t.Context(), 5, terms[5:]))
	assertContents(t, st, terms[:3])
}

func testAppendEmpty(t *testing.T, st store.Store) {
	require.NoError(t, st.Append(t.Context(), 0, nil))
	require.NoError(t, st.Append(t.Context(), 0, []string{}))

	assertContents(t, st, nil)
}

func testNegativeLength(t *testing.T, st store.Store) {
	_, err := st.Range(t.Context(), -1)

	assert.ErrorIs(t, err, store.ErrInvalidLength)
}

func testBigTerms(t *testing.T, st store.Store) {
	terms := sequence(t, 1000) // F(999) has 209 digits

	require.NoError(t, st.Append(t.Context(), 0, terms))

	assertContents(t, st, terms)
}

// testConcurrentAppend races many writers appending overlapping chunks, in the
// way independent service replicas would, and checks the result is exactly the
// sequence: no duplicates, no gaps, nothing out of order.
func testConcurrentAppend(t *testing.T, st store.Store) {
	const (
		writers = 8
		total   = 200
		chunk   = 20
	)

	terms := sequence(t, total)

	var wg sync.WaitGroup

	for w := range writers {
		wg.Go(func() {
			for from := 0; from < total; from += chunk {
				// Writers that lost the race will see a stale `from` and must be ignored.
				if err := st.Append(t.Context(), from, terms[from:from+chunk]); err != nil {
					t.Errorf("writer %d: append from %d: %v", w, from, err)

					return
				}
			}
		})
	}

	wg.Wait()

	assertContents(t, st, terms)
}

func assertContents(t *testing.T, st store.Store, want []string) {
	t.Helper()

	got, err := st.Range(t.Context(), len(want)+1)
	require.NoError(t, err)

	assert.Equal(t, nonNil(want), nonNil(got))
}

func sequence(t *testing.T, n int) []string {
	t.Helper()

	terms, err := fibonacci.Extend(nil, n)
	require.NoError(t, err)

	return terms
}

// nonNil normalizes nil and empty slices, which are equivalent for the contract.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}

	return s
}
