// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Package service implements the Fibonacci sequence use case on top of a cache.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"golang.org/x/sync/semaphore"
	"golang.org/x/sync/singleflight"

	"github.com/marcciosilva/fibonacci/internal/fibonacci"
	"github.com/marcciosilva/fibonacci/internal/store"
)

// Validation errors returned by Sequence. Their messages are meant to be shown to
// API clients.
var (
	ErrNegative = errors.New("n must be a non-negative integer")
	ErrTooLarge = errors.New("n is too large")
)

// DefaultStoreTimeout bounds every cache operation when Config.StoreTimeout is zero.
const DefaultStoreTimeout = 500 * time.Millisecond

// DefaultMaxComputations bounds concurrent computations when
// Config.MaxComputations is zero.
const DefaultMaxComputations = 2

// Config configures a Service.
type Config struct {
	// MaxN is the largest n accepted by Sequence. It bounds the CPU, memory and
	// response size of a single request, and therefore also the size of the cache.
	MaxN int

	// StoreTimeout bounds each cache operation. A slow cache must not make the
	// service slower than not having a cache at all.
	StoreTimeout time.Duration

	// MaxComputations bounds how many requests compute a sequence at the same
	// time.
	//
	// singleflight only merges requests for the same n. On a cold or unavailable
	// cache, requests for different n each compute from scratch, and computing
	// 10,000 terms takes tens of milliseconds of CPU and tens of megabytes of
	// short-lived allocations. Without a bound, a burst of such requests during a
	// cache outage could saturate the CPU and the heap. Requests over the bound
	// wait for a slot until their context is done.
	MaxComputations int
}

// Service returns prefixes of the Fibonacci sequence, using a store.Store to
// avoid recomputing (and, more importantly, re-formatting) terms.
//
// The store is strictly an optimization: if it fails, is slow or returns
// corrupted data, the error is logged and the sequence is computed from scratch.
// A cache outage degrades latency, never correctness or availability.
type Service struct {
	store  store.Store
	logger *slog.Logger
	cfg    Config

	// computations bounds concurrent computations; see Config.MaxComputations.
	computations *semaphore.Weighted

	// compute is fibonacci.Extend; tests replace it to observe concurrency.
	compute func(prefix []string, n int) ([]string, error)

	// flight collapses concurrent cache misses for the same n into a single
	// computation, so a burst of identical requests on a cold cache (e.g. right
	// after a deploy) costs one computation instead of one per request.
	flight singleflight.Group
}

// New returns a Service backed by st. A nil logger discards log output.
func New(st store.Store, logger *slog.Logger, cfg Config) (*Service, error) {
	if st == nil {
		return nil, errors.New("service: nil store")
	}

	if cfg.MaxN < 0 {
		return nil, fmt.Errorf("service: invalid max n %d", cfg.MaxN)
	}

	if cfg.MaxComputations < 0 {
		return nil, fmt.Errorf("service: invalid max computations %d", cfg.MaxComputations)
	}

	if cfg.StoreTimeout <= 0 {
		cfg.StoreTimeout = DefaultStoreTimeout
	}

	if cfg.MaxComputations == 0 {
		cfg.MaxComputations = DefaultMaxComputations
	}

	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	return &Service{
		store:        st,
		logger:       logger,
		cfg:          cfg,
		computations: semaphore.NewWeighted(int64(cfg.MaxComputations)),
		compute:      fibonacci.Extend,
	}, nil
}

// MaxN returns the largest n accepted by Sequence.
func (s *Service) MaxN() int {
	return s.cfg.MaxN
}

// Sequence returns the first n Fibonacci numbers as base-10 strings.
//
// It returns an error wrapping ErrNegative or ErrTooLarge if n is out of range,
// and ctx.Err() if ctx is done while the request waits for a computation slot;
// any other failure is handled internally. The returned slice is shared and must
// not be modified.
func (s *Service) Sequence(ctx context.Context, n int) ([]string, error) {
	switch {
	case n < 0:
		return nil, ErrNegative
	case n > s.cfg.MaxN:
		return nil, fmt.Errorf("%w: the maximum is %d", ErrTooLarge, s.cfg.MaxN)
	}

	cached := s.readCache(ctx, n)
	if len(cached) == n {
		return cached, nil
	}

	// Wait for a computation slot with the caller's context, so a client that
	// hangs up or times out leaves the queue instead of computing for nobody.
	// The slot is held until the flight returns, including the cache write,
	// which StoreTimeout bounds.
	if err := s.computations.Acquire(ctx, 1); err != nil {
		return nil, fmt.Errorf("service: waiting for a computation slot: %w", err)
	}
	defer s.computations.Release(1)

	// Once started, the computation and the cache write are detached from the
	// caller's cancellation: they are shared by every request waiting on this
	// flight, and a client hanging up should not throw away work that the next
	// request would have to redo.
	result, _, _ := s.flight.Do(strconv.Itoa(n), func() (any, error) {
		return s.extend(context.WithoutCancel(ctx), cached, n), nil
	})

	return result.([]string), nil //nolint:forcetypeassert // the flight function always returns []string
}

// readCache returns the cached prefix of the first n terms, or nil if the cache
// is unavailable.
func (s *Service) readCache(ctx context.Context, n int) []string {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.StoreTimeout)
	defer cancel()

	cached, err := s.store.Range(ctx, n)
	if err != nil {
		s.logger.WarnContext(ctx, "cache read failed, computing from scratch", slog.Int("n", n), slog.Any("error", err))

		return nil
	}

	return cached
}

// extend computes the terms missing from cached and writes them back to the cache.
//
// ctx must not be cancelable: every request waiting on this flight shares the
// result, so the work can't be abandoned halfway.
func (s *Service) extend(ctx context.Context, cached []string, n int) []string {
	terms, err := s.compute(cached, n)
	if err != nil {
		// The cache holds data we can't parse. Serve a correct answer and leave the
		// cache alone: appending to a corrupted sequence would only make it longer.
		// This needs an operator, hence the error level.
		s.logger.ErrorContext(ctx, "cache holds an invalid sequence, bypassing it", slog.Any("error", err))

		// Extend can only fail on a bad prefix, and there is none here.
		terms, _ = s.compute(nil, n)

		return terms
	}

	ctx, cancel := context.WithTimeout(ctx, s.cfg.StoreTimeout)
	defer cancel()

	if err := s.store.Append(ctx, len(cached), terms[len(cached):]); err != nil {
		s.logger.WarnContext(ctx, "cache write failed", slog.Int("from", len(cached)), slog.Int("n", n), slog.Any("error", err))
	}

	return terms
}
