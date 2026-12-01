// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Package store defines the cache abstraction for computed Fibonacci terms.
//
// The first n terms of the sequence are a prefix of the first m terms for any
// m > n, so instead of caching one response per n (which would store F(0..9)
// once for every n >= 10) the cache holds a single sequence that only ever grows.
// A request for n terms reads a prefix of it, and a request for more terms than
// are known extends it.
//
// The sequence is deterministic, so concurrent writers can never disagree about
// the value of a term; they can only race to append the same terms. Append is
// therefore conditional on the current length, which makes it idempotent and
// keeps the sequence free of gaps and duplicates without any locking between
// service replicas.
//
// The cache is bounded by the service's maximum n, not by an eviction policy:
// the service never extends the sequence past the largest n it accepts.
package store

import (
	"context"
	"errors"
)

// ErrInvalidLength is returned when a negative length is passed to Range.
var ErrInvalidLength = errors.New("store: invalid length")

// Store holds a prefix of the Fibonacci sequence as base-10 strings.
//
// Implementations must be safe for concurrent use. Returned slices may be shared
// with the store and with other callers: they must not be modified.
type Store interface {
	// Range returns the first min(n, known) terms, where known is the number of
	// terms currently held. It returns ErrInvalidLength if n is negative.
	Range(ctx context.Context, n int) ([]string, error)

	// Append stores terms as F(from), F(from+1), ... if exactly from terms are
	// currently known. Otherwise it does nothing and returns nil: either another
	// writer already appended these terms, or appending would leave a gap.
	Append(ctx context.Context, from int, terms []string) error
}
