// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Package memory implements an in-process store.Store.
package memory

import (
	"context"
	"sync"

	"github.com/marcciosilva/fibonacci/internal/store"
)

// Store is an in-memory store.Store, local to a single process.
//
// The zero value is an empty store ready to use.
type Store struct {
	mu    sync.RWMutex
	terms []string
}

var _ store.Store = (*Store)(nil)

// New returns an empty Store.
func New() *Store {
	return &Store{}
}

// Range implements store.Store.
//
// It returns a view of the internal slice without copying it. That is safe
// because terms are immutable strings, Append only ever writes past the end of
// the current slice, and the view's capacity is clipped so a caller appending to
// it gets a fresh array instead of writing into the store.
func (s *Store) Range(_ context.Context, n int) ([]string, error) {
	if n < 0 {
		return nil, store.ErrInvalidLength
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	n = min(n, len(s.terms))

	return s.terms[:n:n], nil
}

// Append implements store.Store.
func (s *Store) Append(_ context.Context, from int, terms []string) error {
	if len(terms) == 0 {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if from != len(s.terms) {
		return nil
	}

	s.terms = append(s.terms, terms...)

	return nil
}
