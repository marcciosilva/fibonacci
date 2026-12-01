// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Package fibonacci generates and encodes the Fibonacci sequence.
//
// Terms are arbitrary-precision integers: F(94) already overflows uint64, and
// silently wrapping around (or capping n at 93) is not an acceptable answer for
// a service that is supposed to return the sequence.
//
// Terms are represented as base-10 strings rather than *big.Int. Profiling showed
// that for large n the cost is not in the additions but in the binary-to-decimal
// conversion needed to serialize them (roughly 1ms to compute 10,000 terms vs.
// 60ms and 30MB of garbage to format them). Keeping terms in their decimal form
// means that conversion is paid exactly once per term, and serving a cached
// sequence is just copying bytes. As a bonus, strings are immutable, so sequences
// can be shared between concurrent requests and the cache without copying.
package fibonacci

import (
	"fmt"
	"math/big"
)

// Extend returns the first n terms of the Fibonacci sequence, starting at F(0) = 0,
// as base-10 strings.
//
// prefix must hold the first len(prefix) terms of the sequence (it may be empty).
// Only the missing terms are computed: the last two prefix terms seed the
// recurrence and the rest of the prefix is reused as-is, without copying the
// strings. If prefix already holds at least n terms, prefix[:n] is returned.
//
// An error is returned if the seed terms are not valid non-negative integers,
// which can only happen if the prefix came from a corrupted cache. Extend does not
// otherwise verify that prefix is the Fibonacci sequence.
//
// Extend panics if n is negative: input validation is the caller's job, and a
// negative n here is a programming error.
func Extend(prefix []string, n int) ([]string, error) {
	if n < 0 {
		panic("fibonacci: negative length")
	}

	if len(prefix) >= n {
		// Clip the capacity so that appending to the result can't overwrite prefix.
		return prefix[:n:n], nil
	}

	// prev2 and prev1 hold F(i-2) and F(i-1) for the term being computed; next is
	// scratch space for F(i). The three values are rotated rather than reallocated,
	// so generating k terms allocates only the k result strings.
	prev2, prev1, next := new(big.Int), new(big.Int), new(big.Int)

	start := len(prefix)

	if start >= 1 {
		if err := parseTerm(prev1, prefix, start-1); err != nil {
			return nil, err
		}
	}

	if start >= 2 {
		if err := parseTerm(prev2, prefix, start-2); err != nil {
			return nil, err
		}
	}

	terms := make([]string, n)
	copy(terms, prefix)

	for i := start; i < n; i++ {
		switch i {
		case 0:
			next.SetInt64(0)
		case 1:
			next.SetInt64(1)
		default:
			next.Add(prev2, prev1)
		}

		terms[i] = next.String()

		prev2, prev1, next = prev1, next, prev2
	}

	return terms, nil
}

func parseTerm(dst *big.Int, prefix []string, index int) error {
	if _, ok := dst.SetString(prefix[index], 10); !ok || dst.Sign() < 0 {
		return fmt.Errorf("fibonacci: invalid term F(%d) in prefix: %q", index, prefix[index])
	}

	return nil
}

// ValidTerm reports whether s is the canonical base-10 form of a non-negative
// integer: only ASCII digits, and no leading zeros except for "0" itself.
//
// Stores use it to reject corrupted data before it reaches a response; a term
// that passes ValidTerm is always a valid JSON number.
func ValidTerm(s string) bool {
	if s == "" || (len(s) > 1 && s[0] == '0') {
		return false
	}

	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}

	return true
}
