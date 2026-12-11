// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package service_test

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marcciosilva/fibonacci/internal/fibonacci"
	"github.com/marcciosilva/fibonacci/internal/service"
	"github.com/marcciosilva/fibonacci/internal/store"
	"github.com/marcciosilva/fibonacci/internal/store/memory"
)

const testMaxN = 500

func TestNewValidation(t *testing.T) {
	t.Parallel()

	_, err := service.New(nil, nil, service.Config{MaxN: 10})
	require.Error(t, err)

	_, err = service.New(memory.New(), nil, service.Config{MaxN: -1})
	require.Error(t, err)

	_, err = service.New(memory.New(), nil, service.Config{MaxN: 10, MaxComputations: -1})
	require.Error(t, err)

	_, err = service.New(memory.New(), nil, service.Config{MaxN: 10, MaxWait: -1})
	require.Error(t, err)
}

func TestSequenceValidation(t *testing.T) {
	t.Parallel()

	svc := newService(t, memory.New())

	_, err := svc.Sequence(t.Context(), -1)
	require.ErrorIs(t, err, service.ErrNegative)

	_, err = svc.Sequence(t.Context(), testMaxN+1)
	require.ErrorIs(t, err, service.ErrTooLarge)
	assert.Contains(t, err.Error(), "500", "the error should tell clients what the limit is")

	got, err := svc.Sequence(t.Context(), testMaxN)
	require.NoError(t, err)
	assert.Len(t, got, testMaxN)
}

func TestSequence(t *testing.T) {
	t.Parallel()

	svc := newService(t, memory.New())

	for _, tc := range []struct {
		n    int
		want []string
	}{
		{n: 0, want: nil},
		{n: 1, want: []string{"0"}},
		{n: 5, want: []string{"0", "1", "1", "2", "3"}},
		{n: 3, want: []string{"0", "1", "1"}}, // served from the cache filled by n=5
	} {
		got, err := svc.Sequence(t.Context(), tc.n)
		require.NoError(t, err)

		assert.Equal(t, tc.want, emptyToNil(got), "n=%d", tc.n)
	}
}

// TestSequencePopulatesCache checks a miss writes the computed terms back, and
// that later misses only append the missing suffix.
func TestSequencePopulatesCache(t *testing.T) {
	t.Parallel()

	st := &recordingStore{Store: memory.New()}
	svc := newService(t, st)

	_, err := svc.Sequence(t.Context(), 10)
	require.NoError(t, err)

	_, err = svc.Sequence(t.Context(), 25)
	require.NoError(t, err)

	// A hit must not write anything.
	_, err = svc.Sequence(t.Context(), 20)
	require.NoError(t, err)

	assert.Equal(t, []appendCall{{from: 0, count: 10}, {from: 10, count: 15}}, st.appends())

	cached, err := st.Range(t.Context(), 100)
	require.NoError(t, err)
	assert.Equal(t, sequence(t, 25), cached)
}

// TestSequenceServesFromCache proves a hit is answered by the store, not recomputed.
func TestSequenceServesFromCache(t *testing.T) {
	t.Parallel()

	st := memory.New()
	require.NoError(t, st.Append(t.Context(), 0, []string{"0", "1", "1", "2", "3"}))

	svc := newService(t, st)

	got, err := svc.Sequence(t.Context(), 5)
	require.NoError(t, err)
	assert.Equal(t, []string{"0", "1", "1", "2", "3"}, got)
}

// TestSequenceStoreFailure checks the cache is an optimization only: when every
// store call fails, requests still succeed with correct results.
func TestSequenceStoreFailure(t *testing.T) {
	t.Parallel()

	svc := newService(t, failingStore{})

	got, err := svc.Sequence(t.Context(), 50)
	require.NoError(t, err)
	assert.Equal(t, sequence(t, 50), got)
}

func TestSequenceCorruptCache(t *testing.T) {
	t.Parallel()

	st := &recordingStore{Store: memory.New()}
	require.NoError(t, st.Append(t.Context(), 0, []string{"0", "1", "1", "banana"}))

	svc := newService(t, st)

	got, err := svc.Sequence(t.Context(), 10)
	require.NoError(t, err)
	assert.Equal(t, sequence(t, 10), got)

	assert.Len(t, st.appends(), 1, "a corrupted cache must not be extended")
}

// TestSequenceSlowStore checks a hanging cache can only delay a request by the
// configured timeout, on both the read and the write.
func TestSequenceSlowStore(t *testing.T) {
	t.Parallel()

	const timeout = 50 * time.Millisecond

	svc, err := service.New(hangingStore{}, nil, service.Config{MaxN: testMaxN, StoreTimeout: timeout})
	require.NoError(t, err)

	start := time.Now()

	got, err := svc.Sequence(t.Context(), 20)
	require.NoError(t, err)
	assert.Equal(t, sequence(t, 20), got)

	assert.Less(t, time.Since(start), 10*timeout)
}

// TestSequenceCanceledClient checks a client hanging up mid-computation doesn't
// prevent the computed terms from being cached for the next request.
func TestSequenceCanceledClient(t *testing.T) {
	t.Parallel()

	st := memory.New()
	svc := newService(t, st)

	ctx, cancel := context.WithCancel(t.Context())

	svc.SetCompute(func(prefix []string, n int) ([]string, error) {
		cancel()

		return fibonacci.Extend(prefix, n)
	})

	got, err := svc.Sequence(ctx, 10)
	require.NoError(t, err)
	assert.Len(t, got, 10)

	cached, err := st.Range(t.Context(), 10)
	require.NoError(t, err)
	assert.Len(t, cached, 10)
}

// TestSequenceConcurrent hammers a shared service with overlapping requests; it
// is mostly useful under -race.
func TestSequenceConcurrent(t *testing.T) {
	t.Parallel()

	svc := newService(t, memory.New())
	want := sequence(t, testMaxN)

	var wg sync.WaitGroup

	for range 32 {
		wg.Go(func() {
			for range 20 {
				n := rand.IntN(testMaxN + 1)

				got, err := svc.Sequence(t.Context(), n)
				if err != nil {
					t.Errorf("n=%d: %v", n, err)

					return
				}

				if !assert.Equal(t, emptyToNil(want[:n]), emptyToNil(got)) {
					return
				}
			}
		})
	}

	wg.Wait()
}

// TestSequenceBoundsComputations checks that requests for different n on a cache
// that can't help (here, one that always fails) never compute more sequences at
// once than allowed, and that requests over the bound wait instead of failing.
func TestSequenceBoundsComputations(t *testing.T) {
	t.Parallel()

	const (
		limit    = 2
		requests = 8
	)

	svc, err := service.New(failingStore{}, nil, service.Config{MaxN: testMaxN, MaxComputations: limit})
	require.NoError(t, err)

	var (
		mu            sync.Mutex
		running, peak int
		full          = make(chan struct{})
		fullOnce      sync.Once
	)

	svc.SetCompute(func(prefix []string, n int) ([]string, error) {
		mu.Lock()
		running++
		peak = max(peak, running)

		if running >= limit {
			fullOnce.Do(func() { close(full) })
		}
		mu.Unlock()

		// Hold every slot until all of them are taken at once, so that requests
		// over the bound are all queued (or, without the bound, all running) by
		// the time the first slot frees up.
		<-full

		mu.Lock()
		running--
		mu.Unlock()

		return fibonacci.Extend(prefix, n)
	})

	var wg sync.WaitGroup

	for n := range requests {
		wg.Go(func() {
			got, err := svc.Sequence(t.Context(), 100+n) // a distinct n each, so singleflight can't merge them
			if assert.NoError(t, err) {
				assert.Len(t, got, 100+n)
			}
		})
	}

	wg.Wait()

	assert.Equal(t, limit, peak)
}

// TestSequenceQueuedIdenticalRequests checks that requests for the same n that
// queue for a slot don't each compute it again: the first one to get a slot
// caches the terms, and the others find them in the cache.
func TestSequenceQueuedIdenticalRequests(t *testing.T) {
	t.Parallel()

	const queued = 8

	svc, err := service.New(memory.New(), nil, service.Config{MaxN: testMaxN, MaxComputations: 1})
	require.NoError(t, err)

	started, release := make(chan struct{}), make(chan struct{})

	var calls atomic.Int32

	svc.SetCompute(func(prefix []string, n int) ([]string, error) {
		if n == 10 {
			close(started)
			<-release
		} else {
			calls.Add(1)
		}

		return fibonacci.Extend(prefix, n)
	})

	waiting := make(chan struct{}, queued)

	svc.SetOnWait(func() { waiting <- struct{}{} })

	var wg sync.WaitGroup

	wg.Go(func() {
		_, err := svc.Sequence(t.Context(), 10)
		assert.NoError(t, err)
	})

	<-started // the only slot is taken

	for range queued {
		wg.Go(func() {
			got, err := svc.Sequence(t.Context(), 20)
			if assert.NoError(t, err) {
				assert.Len(t, got, 20)
			}
		})
	}

	for range queued {
		<-waiting
	}

	close(release)
	wg.Wait()

	assert.Equal(t, int32(1), calls.Load())
}

// TestSequenceCacheDownSkipsWrite checks a request whose cache read failed
// doesn't also wait on a cache write, which would hold its computation slot for
// another StoreTimeout.
func TestSequenceCacheDownSkipsWrite(t *testing.T) {
	t.Parallel()

	svc, err := service.New(unreadableStore{}, nil, service.Config{MaxN: testMaxN, StoreTimeout: time.Minute})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	got, err := svc.Sequence(ctx, 20)
	require.NoError(t, err)
	assert.Equal(t, sequence(t, 20), got)
}

// TestSequenceCanceledWhileWaiting checks a request waiting for a computation
// slot gives up when its context is done, instead of computing for nobody.
func TestSequenceCanceledWhileWaiting(t *testing.T) {
	t.Parallel()

	svc, err := service.New(failingStore{}, nil, service.Config{MaxN: testMaxN, MaxComputations: 1})
	require.NoError(t, err)

	started, release := make(chan struct{}), make(chan struct{})

	var calls atomic.Int32

	svc.SetCompute(func(prefix []string, n int) ([]string, error) {
		if n == 10 {
			close(started)
			<-release
		} else {
			calls.Add(1)
		}

		return fibonacci.Extend(prefix, n)
	})

	done := make(chan struct{})

	go func() {
		defer close(done)

		_, err := svc.Sequence(t.Context(), 10)
		assert.NoError(t, err)
	}()

	<-started

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()

	_, err = svc.Sequence(ctx, 20)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	close(release)
	<-done

	assert.Zero(t, calls.Load(), "the abandoned request must not be computed")
}

// TestSequenceBusy checks a request that gets no computation slot within MaxWait
// fails with ErrBusy instead of waiting for as long as its client does.
func TestSequenceBusy(t *testing.T) {
	t.Parallel()

	svc, err := service.New(failingStore{}, nil, service.Config{MaxN: testMaxN, MaxComputations: 1, MaxWait: 20 * time.Millisecond})
	require.NoError(t, err)

	started, release := make(chan struct{}), make(chan struct{})

	svc.SetCompute(func(prefix []string, n int) ([]string, error) {
		if n == 10 {
			close(started)
			<-release
		}

		return fibonacci.Extend(prefix, n)
	})

	done := make(chan struct{})

	go func() {
		defer close(done)

		_, err := svc.Sequence(t.Context(), 10)
		assert.NoError(t, err)
	}()

	<-started

	_, err = svc.Sequence(t.Context(), 20)
	require.ErrorIs(t, err, service.ErrBusy)

	close(release)
	<-done
}

// TestSequenceClientGone checks a request whose client has left doesn't compute,
// whether it left before the request started or during its cache read, and that
// a read canceled by the client isn't taken for a cache outage.
func TestSequenceClientGone(t *testing.T) {
	t.Parallel()

	t.Run("before", func(t *testing.T) {
		t.Parallel()

		svc := newService(t, memory.New())
		svc.SetCompute(func([]string, int) ([]string, error) {
			t.Error("computed for a client that is gone")

			return nil, nil
		})

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := svc.Sequence(ctx, 10)
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("during the cache read", func(t *testing.T) {
		t.Parallel()

		svc, err := service.New(hangingStore{}, nil, service.Config{MaxN: testMaxN, StoreTimeout: time.Minute})
		require.NoError(t, err)

		svc.SetCompute(func([]string, int) ([]string, error) {
			t.Error("computed for a client that is gone")

			return nil, nil
		})

		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()

		_, err = svc.Sequence(ctx, 10)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

// TestSequenceCacheOutage checks requests stop writing to the cache while its
// reads fail, and start again once a read succeeds.
func TestSequenceCacheOutage(t *testing.T) {
	t.Parallel()

	st := &flakyStore{Store: memory.New()}
	svc := newService(t, st)

	st.down.Store(true)

	// While this request computes, a request for n=0 comes in. Stores answer it
	// without a round trip, so it must not count as a working cache.
	svc.SetCompute(func(prefix []string, n int) ([]string, error) {
		_, err := svc.Sequence(t.Context(), 0)
		require.NoError(t, err)

		return fibonacci.Extend(prefix, n)
	})

	got, err := svc.Sequence(t.Context(), 10)
	require.NoError(t, err)
	assert.Equal(t, sequence(t, 10), got)
	assert.Zero(t, st.appends.Load(), "wrote to a cache that is down")

	svc.SetCompute(fibonacci.Extend)
	st.down.Store(false)

	got, err = svc.Sequence(t.Context(), 10)
	require.NoError(t, err)
	assert.Equal(t, sequence(t, 10), got)
	assert.Equal(t, int32(1), st.appends.Load())
}

func newService(t *testing.T, st store.Store) *service.Service {
	t.Helper()

	svc, err := service.New(st, nil, service.Config{MaxN: testMaxN})
	require.NoError(t, err)

	return svc
}

func sequence(t *testing.T, n int) []string {
	t.Helper()

	terms, err := fibonacci.Extend(nil, n)
	require.NoError(t, err)

	return terms
}

func emptyToNil(s []string) []string {
	if len(s) == 0 {
		return nil
	}

	return s
}

type appendCall struct {
	from, count int
}

// recordingStore wraps a store and records every Append call.
type recordingStore struct {
	store.Store

	mu    sync.Mutex
	calls []appendCall
}

func (s *recordingStore) Append(ctx context.Context, from int, terms []string) error {
	s.mu.Lock()
	s.calls = append(s.calls, appendCall{from: from, count: len(terms)})
	s.mu.Unlock()

	return s.Store.Append(ctx, from, terms)
}

func (s *recordingStore) appends() []appendCall {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]appendCall(nil), s.calls...)
}

var errUnavailable = errors.New("cache unavailable")

type failingStore struct{}

func (failingStore) Range(context.Context, int) ([]string, error) { return nil, errUnavailable }
func (failingStore) Append(context.Context, int, []string) error  { return errUnavailable }

// unreadableStore fails every read and blocks every write until its context
// expires.
type unreadableStore struct{}

func (unreadableStore) Range(context.Context, int) ([]string, error) { return nil, errUnavailable }

func (unreadableStore) Append(ctx context.Context, _ int, _ []string) error {
	<-ctx.Done()

	return ctx.Err()
}

// flakyStore wraps a store, fails its reads (but for n=0) while down is set, and
// counts the Append calls that reach it.
type flakyStore struct {
	store.Store

	down    atomic.Bool
	appends atomic.Int32
}

func (s *flakyStore) Range(ctx context.Context, n int) ([]string, error) {
	if n == 0 {
		return nil, nil // like the Redis store, without a round trip
	}

	if s.down.Load() {
		return nil, errUnavailable
	}

	return s.Store.Range(ctx, n)
}

func (s *flakyStore) Append(ctx context.Context, from int, terms []string) error {
	s.appends.Add(1)

	return s.Store.Append(ctx, from, terms)
}

// hangingStore blocks every call until its context expires, like an unreachable
// remote cache with no timeout of its own.
type hangingStore struct{}

func (hangingStore) Range(ctx context.Context, _ int) ([]string, error) {
	<-ctx.Done()

	return nil, ctx.Err()
}

func (hangingStore) Append(ctx context.Context, _ int, _ []string) error {
	<-ctx.Done()

	return ctx.Err()
}
