// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package fibonacci_test

import (
	"math/big"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marcciosilva/fibonacci/internal/fibonacci"
)

func TestExtendFromScratch(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		n    int
		want []string
	}{
		{n: 0, want: nil}, // still encoded as [], see TestWriteJSON
		{n: 1, want: []string{"0"}},
		{n: 2, want: []string{"0", "1"}},
		{n: 5, want: []string{"0", "1", "1", "2", "3"}},
		{n: 12, want: []string{"0", "1", "1", "2", "3", "5", "8", "13", "21", "34", "55", "89"}},
	} {
		t.Run(strconv.Itoa(tc.n), func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, mustExtend(t, nil, tc.n))
		})
	}
}

// TestExtendBigValues checks values around the uint64 overflow boundary, which is
// exactly where a naive implementation would silently start returning garbage.
func TestExtendBigValues(t *testing.T) {
	t.Parallel()

	terms := mustExtend(t, nil, 101)

	for _, tc := range []struct {
		index int
		want  string
	}{
		{index: 93, want: "12200160415121876738"},   // largest term that fits in uint64
		{index: 94, want: "19740274219868223167"},   // first term that overflows uint64
		{index: 100, want: "354224848179261915075"}, // well-known reference value
	} {
		assert.Equal(t, tc.want, terms[tc.index], "F(%d)", tc.index)
	}
}

// TestExtendPrefix checks that extending any prefix, including the 0, 1 and 2 term
// edge cases where the seed is incomplete, yields the same sequence as computing
// it from scratch.
func TestExtendPrefix(t *testing.T) {
	t.Parallel()

	const n = 50

	want := mustExtend(t, nil, n)

	for _, prefixLen := range []int{0, 1, 2, 3, 25, 49, 50} {
		prefix := mustExtend(t, nil, prefixLen)

		assert.Equal(t, want, mustExtend(t, prefix, n), "prefix length %d", prefixLen)
	}
}

func TestExtendShorterThanPrefix(t *testing.T) {
	t.Parallel()

	prefix := mustExtend(t, nil, 10)
	got := mustExtend(t, prefix, 4)

	assert.Equal(t, []string{"0", "1", "1", "2"}, got)

	// The capacity is clipped, so appending to the result can't overwrite prefix[4].
	_ = append(got, "42")

	assert.Equal(t, "3", prefix[4])
}

func TestExtendRecurrence(t *testing.T) {
	t.Parallel()

	terms := mustExtend(t, nil, 2000)

	var a, b, sum big.Int

	for i := 2; i < len(terms); i++ {
		a.SetString(terms[i-2], 10)
		b.SetString(terms[i-1], 10)
		sum.Add(&a, &b)

		require.Equal(t, sum.String(), terms[i], "F(%d) != F(%d) + F(%d)", i, i-1, i-2)
	}
}

func TestExtendCorruptPrefix(t *testing.T) {
	t.Parallel()

	for _, prefix := range [][]string{
		{"0", "1", "1", "two"},
		{"0", "1", "-1", "2"},
		{""},
	} {
		_, err := fibonacci.Extend(prefix, len(prefix)+1)

		assert.Error(t, err, "prefix %q", prefix)
	}
}

func TestExtendNegativePanics(t *testing.T) {
	t.Parallel()

	assert.Panics(t, func() { fibonacci.Extend(nil, -1) })
}

func TestValidTerm(t *testing.T) {
	t.Parallel()

	for _, s := range []string{"0", "1", "354224848179261915075"} {
		assert.True(t, fibonacci.ValidTerm(s), s)
	}

	for _, s := range []string{"", "00", "01", "-1", "+1", "1.5", "1e3", " 1", "１"} {
		assert.False(t, fibonacci.ValidTerm(s), s)
	}
}

func BenchmarkExtend(b *testing.B) {
	for _, n := range []int{100, 1_000, 10_000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			for b.Loop() {
				if _, err := fibonacci.Extend(nil, n); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func mustExtend(t *testing.T, prefix []string, n int) []string {
	t.Helper()

	terms, err := fibonacci.Extend(prefix, n)
	require.NoError(t, err)

	return terms
}
