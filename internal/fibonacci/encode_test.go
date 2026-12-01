// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package fibonacci_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marcciosilva/fibonacci/internal/fibonacci"
)

func TestWriteJSON(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		n    int
		want string
	}{
		{n: 0, want: "[]"},
		{n: 1, want: "[0]"},
		{n: 5, want: "[0,1,1,2,3]"},
	} {
		t.Run(strconv.Itoa(tc.n), func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer

			require.NoError(t, fibonacci.WriteJSON(&buf, mustExtend(t, nil, tc.n)))
			assert.Equal(t, tc.want, buf.String())
		})
	}
}

// TestWriteJSONLarge checks that a response much larger than the internal buffer
// is valid JSON and that big numbers survive the round trip exactly.
func TestWriteJSONLarge(t *testing.T) {
	t.Parallel()

	const n = 3000

	terms := mustExtend(t, nil, n)

	var buf bytes.Buffer

	require.NoError(t, fibonacci.WriteJSON(&buf, terms))
	require.True(t, json.Valid(buf.Bytes()))

	// json.Number keeps the literal digits instead of converting to float64.
	var decoded []json.Number

	dec := json.NewDecoder(&buf)
	dec.UseNumber()

	require.NoError(t, dec.Decode(&decoded))
	require.Len(t, decoded, n)

	for i, num := range decoded {
		require.Equal(t, terms[i], num.String(), "term %d", i)
	}
}

func TestWriteJSONPropagatesWriteErrors(t *testing.T) {
	t.Parallel()

	errBroken := errors.New("broken pipe")

	err := fibonacci.WriteJSON(failingWriter{err: errBroken}, mustExtend(t, nil, 10))

	assert.ErrorIs(t, err, errBroken)
}

func BenchmarkWriteJSON(b *testing.B) {
	for _, n := range []int{100, 1_000, 10_000} {
		terms, err := fibonacci.Extend(nil, n)
		if err != nil {
			b.Fatal(err)
		}

		b.Run(strconv.Itoa(n), func(b *testing.B) {
			for b.Loop() {
				if err := fibonacci.WriteJSON(io.Discard, terms); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// ExampleWriteJSON shows the wire format produced for n = 5.
func ExampleWriteJSON() {
	terms, err := fibonacci.Extend(nil, 5)
	if err != nil {
		panic(err)
	}

	if err := fibonacci.WriteJSON(os.Stdout, terms); err != nil {
		panic(err)
	}

	fmt.Println()
	// Output: [0,1,1,2,3]
}

type failingWriter struct {
	err error
}

func (w failingWriter) Write([]byte) (int, error) {
	return 0, w.err
}
