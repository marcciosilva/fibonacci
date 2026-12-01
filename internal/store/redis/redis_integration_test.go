// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

//go:build integration

package redis_test

import (
	"crypto/rand"
	"os"
	"testing"

	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marcciosilva/fibonacci/internal/fibonacci"
	"github.com/marcciosilva/fibonacci/internal/store"
	"github.com/marcciosilva/fibonacci/internal/store/redis"
	"github.com/marcciosilva/fibonacci/internal/store/storetest"
)

// newClient connects to the Redis instance given by FIB_TEST_REDIS_ADDR
// (started by `make test-integration`).
func newClient(t *testing.T) *goredis.Client {
	t.Helper()

	addr := os.Getenv("FIB_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("FIB_TEST_REDIS_ADDR is not set; run `make test-integration`")
	}

	client := goredis.NewClient(&goredis.Options{Addr: addr})

	t.Cleanup(func() { client.Close() })

	require.NoError(t, client.Ping(t.Context()).Err())

	return client
}

// newStore returns a store on a random key, so subtests are isolated and can
// share one Redis instance.
func newStore(t *testing.T, client *goredis.Client) *redis.Store {
	t.Helper()

	key := "fibonacci:test:" + rand.Text()

	t.Cleanup(func() { client.Del(t.Context(), key) })

	return redis.New(client, key)
}

func TestConformance(t *testing.T) {
	client := newClient(t)

	storetest.Run(t, func(t *testing.T) store.Store {
		t.Helper()

		return newStore(t, client)
	})
}

// TestChunkedAppend appends more terms than fit in one script call.
func TestChunkedAppend(t *testing.T) {
	client := newClient(t)
	st := newStore(t, client)

	terms, err := fibonacci.Extend(nil, 2500)
	require.NoError(t, err)

	require.NoError(t, st.Append(t.Context(), 0, terms))

	got, err := st.Range(t.Context(), len(terms))
	require.NoError(t, err)
	assert.Equal(t, terms, got)
}

// TestCorruptData checks that tampered data in Redis is reported, not served.
func TestCorruptData(t *testing.T) {
	client := newClient(t)

	key := "fibonacci:test:" + rand.Text()

	t.Cleanup(func() { client.Del(t.Context(), key) })

	require.NoError(t, client.RPush(t.Context(), key, "0", "1", `1,"injected":true`).Err())

	_, err := redis.New(client, key).Range(t.Context(), 3)
	assert.Error(t, err)
}
