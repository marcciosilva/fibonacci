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
	"sync/atomic"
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

	// ErrBusy means the request waited Config.MaxWait for a computation slot
	// without getting one.
	ErrBusy = errors.New("too many requests are being computed; try again later")
)

// DefaultStoreTimeout bounds every cache operation when Config.StoreTimeout is zero.
const DefaultStoreTimeout = 500 * time.Millisecond

// DefaultMaxWait bounds how long a request waits for a computation slot when
// Config.MaxWait is zero.
const DefaultMaxWait = 5 * time.Second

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
	// wait for a slot until their context is done or MaxWait passes.
	MaxComputations int

	// MaxWait bounds how long a request waits for a computation slot before
	// failing with ErrBusy. Without it, under sustained overload the queue would
	// grow for as long as clients keep their connections open, and requests
	// would end up computing responses that their write deadline no longer
	// allows to be sent.
	MaxWait time.Duration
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

	// cacheFailing is set when the last cache read failed and cleared when one
	// succeeds. While it is set, requests don't write to the cache, or read it
	// again after queuing: with the cache down, each call would hold a
	// computation slot until StoreTimeout. It is shared by all requests, so it is
	// a best-effort hint: a request may skip a write because another request's
	// read just timed out, which only costs a later recomputation.
	cacheFailing atomic.Bool

	// onWait, if set, is called when a request starts waiting for a computation
	// slot. Tests use it to know when requests are queued.
	onWait func()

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

	if cfg.MaxWait < 0 {
		return nil, fmt.Errorf("service: invalid max wait %s", cfg.MaxWait)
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

	if cfg.MaxWait == 0 {
		cfg.MaxWait = DefaultMaxWait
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
// ErrBusy if no computation slot freed up within Config.MaxWait, and one
// wrapping ctx.Err() if ctx is done before the computation starts; any other
// failure is handled internally. The returned slice
// is shared and must not be modified.
func (s *Service) Sequence(ctx context.Context, n int) ([]string, error) {
	switch {
	case n < 0:
		return nil, ErrNegative
	case n > s.cfg.MaxN:
		return nil, fmt.Errorf("%w: the maximum is %d", ErrTooLarge, s.cfg.MaxN)
	}

	if n == 0 {
		// Nothing to read or compute. Skipping the cache also keeps this request
		// from clearing cacheFailing: stores answer it without a round trip, so it
		// would say nothing about whether the cache works.
		return nil, nil
	}

	cached, err := s.readCache(ctx, n)
	if err != nil {
		return nil, err
	}

	if len(cached) == n {
		return cached, nil
	}

	// Wait for a computation slot with the caller's context, so a client that
	// hangs up or times out leaves the queue instead of computing for nobody.
	waited, err := s.acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("service: waiting for a computation slot: %w", err)
	}
	defer s.computations.Release(1)

	if waited && !s.cacheFailing.Load() {
		// While this request waited, an identical one may have cached the answer.
		fresh, err := s.readCache(ctx, n)
		if err != nil {
			return nil, err
		}

		if len(fresh) == n {
			return fresh, nil
		}

		if len(fresh) > len(cached) {
			cached = fresh
		}
	}

	// Once started, the computation and the cache write are shared by every
	// request for n that has a slot, and they are not cancelable: a client hanging
	// up must not throw away work that the others are waiting for, or that the
	// next request would have to redo.
	terms, _, _ := s.flight.Do(strconv.Itoa(n), func() (any, error) {
		return s.extend(context.WithoutCancel(ctx), cached, n), nil
	})

	return terms.([]string), nil //nolint:forcetypeassert // the flight function always returns []string
}

// acquire takes a computation slot, waiting with ctx and for at most MaxWait if
// none is free. waited reports whether it had to wait. It fails if ctx is
// already done, so a request whose client has left never computes, even when a
// slot is free.
func (s *Service) acquire(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}

	if s.computations.TryAcquire(1) {
		return false, nil
	}

	if s.onWait != nil {
		s.onWait()
	}

	waitCtx, cancel := context.WithTimeout(ctx, s.cfg.MaxWait)
	defer cancel()

	if err := s.computations.Acquire(waitCtx, 1); err != nil {
		if ctx.Err() == nil {
			return true, ErrBusy
		}

		return true, err
	}

	return true, nil
}

// extend computes the terms missing from cached and writes them back to the
// cache.
//
// The write is skipped while the cache is failing (see Service.cacheFailing): a
// cache that is down would only make the request wait for StoreTimeout again,
// while holding its slot.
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

	if s.cacheFailing.Load() {
		return terms
	}

	ctx, cancel := context.WithTimeout(ctx, s.cfg.StoreTimeout)
	defer cancel()

	if err := s.store.Append(ctx, len(cached), terms[len(cached):]); err != nil {
		s.logger.WarnContext(ctx, "cache write failed", slog.Int("from", len(cached)), slog.Int("n", n), slog.Any("error", err))
	}

	return terms
}

// readCache returns the cached prefix of the first n terms, or nil if the cache
// is unavailable. It records whether the cache works in s.cacheFailing.
//
// It only returns an error, wrapping ctx.Err(), if the read failed because the
// caller's ctx is done: that says nothing about the cache, and the client is
// gone anyway.
func (s *Service) readCache(ctx context.Context, n int) ([]string, error) {
	readCtx, cancel := context.WithTimeout(ctx, s.cfg.StoreTimeout)
	defer cancel()

	cached, err := s.store.Range(readCtx, n)
	if err == nil {
		s.cacheFailing.Store(false)

		return cached, nil
	}

	if ctx.Err() != nil {
		return nil, fmt.Errorf("service: reading the cache: %w", ctx.Err())
	}

	s.cacheFailing.Store(true)
	s.logger.WarnContext(ctx, "cache read failed, computing from scratch", slog.Int("n", n), slog.Any("error", err))

	return nil, nil
}
