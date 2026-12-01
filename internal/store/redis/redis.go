// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Package redis implements a store.Store backed by a Redis list.
//
// A list is a natural fit for the sequence: LRANGE 0 n-1 reads a prefix in one
// round trip, and RPUSH appends to it. Sharing the cache through Redis lets every
// replica of the service, and every new pod after a rollout, start warm.
package redis

import (
	"context"
	"fmt"

	goredis "github.com/redis/go-redis/v9"

	"github.com/marcciosilva/fibonacci/internal/fibonacci"
	"github.com/marcciosilva/fibonacci/internal/store"
)

// DefaultKey is the Redis key holding the sequence when none is configured.
const DefaultKey = "fibonacci:sequence"

// maxChunk caps the number of terms sent in a single append.
//
// Large n can mean megabytes of digits; splitting the write keeps each command
// (and the time Redis spends blocked on it, since scripts run atomically) small.
// Each chunk is conditional on its own offset, so a partially applied append
// still leaves a valid prefix that the next writer will extend.
const maxChunk = 1000

// appendScript appends ARGV[2..] to the list at KEYS[1] only if its length is
// exactly ARGV[1], atomically. Without the check, two replicas computing the same
// terms would both push them and duplicate part of the sequence.
//
// Elements are pushed one by one rather than with unpack(), which is limited by
// the Lua stack size.
//
//nolint:gochecknoglobals // immutable after init; go-redis caches it by SHA
var appendScript = goredis.NewScript(`
if redis.call('LLEN', KEYS[1]) ~= tonumber(ARGV[1]) then
	return 0
end
for i = 2, #ARGV do
	redis.call('RPUSH', KEYS[1], ARGV[i])
end
return 1
`)

// Store is a store.Store backed by a Redis list.
type Store struct {
	client goredis.UniversalClient
	key    string
}

var _ store.Store = (*Store)(nil)

// New returns a Store keeping the sequence in key, using client. An empty key
// means DefaultKey. The caller owns the client and is responsible for closing it.
func New(client goredis.UniversalClient, key string) *Store {
	if key == "" {
		key = DefaultKey
	}

	return &Store{client: client, key: key}
}

// Range implements store.Store.
//
// Every term is validated before it is returned: this data comes from outside
// the process and ends up verbatim in a JSON response, so a corrupted or
// tampered-with list must be reported as an error, not served.
func (s *Store) Range(ctx context.Context, n int) ([]string, error) {
	if n < 0 {
		return nil, store.ErrInvalidLength
	}

	if n == 0 {
		return nil, nil
	}

	terms, err := s.client.LRange(ctx, s.key, 0, int64(n)-1).Result()
	if err != nil {
		return nil, fmt.Errorf("redis: reading sequence: %w", err)
	}

	for i, term := range terms {
		if !fibonacci.ValidTerm(term) {
			return nil, fmt.Errorf("redis: invalid term at index %d in %q", i, s.key)
		}
	}

	return terms, nil
}

// Append implements store.Store.
func (s *Store) Append(ctx context.Context, from int, terms []string) error {
	for start := 0; start < len(terms); start += maxChunk {
		chunk := terms[start:min(start+maxChunk, len(terms))]

		args := make([]any, 0, len(chunk)+1)
		args = append(args, from+start)

		for _, term := range chunk {
			args = append(args, term)
		}

		appended, err := appendScript.Run(ctx, s.client, []string{s.key}, args...).Int()
		if err != nil {
			return fmt.Errorf("redis: appending to sequence: %w", err)
		}

		if appended == 0 {
			// Someone else got there first; the rest of our chunks are stale too.
			return nil
		}
	}

	return nil
}

// Ping checks connectivity to Redis.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.client.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("redis: ping: %w", err)
	}

	return nil
}
