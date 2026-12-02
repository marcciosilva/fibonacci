// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package redis_test

import (
	"testing"

	"github.com/alicebob/miniredis/v2"
	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marcciosilva/fibonacci/internal/fibonacci"
	"github.com/marcciosilva/fibonacci/internal/store"
	"github.com/marcciosilva/fibonacci/internal/store/redis"
	"github.com/marcciosilva/fibonacci/internal/store/storetest"
)

// These tests run against miniredis, an in-process Redis implementation that
// supports Lua, so they need no external services. The same contract suite
// runs against a real Redis in redis_integration_test.go.

func newMiniredis(t *testing.T) (*miniredis.Miniredis, *goredis.Client) {
	t.Helper()

	mr := miniredis.RunT(t)

	client := goredis.NewClient(&goredis.Options{Addr: mr.Addr(), MaxRetries: -1})

	t.Cleanup(func() { client.Close() })

	return mr, client
}

func TestConformanceMiniredis(t *testing.T) {
	t.Parallel()

	storetest.Run(t, func(t *testing.T) store.Store {
		t.Helper()

		_, client := newMiniredis(t)

		return redis.New(client, "")
	})
}

func TestDefaultKey(t *testing.T) {
	t.Parallel()

	mr, client := newMiniredis(t)

	require.NoError(t, redis.New(client, "").Append(t.Context(), 0, []string{"0", "1"}))

	terms, err := mr.List(redis.DefaultKey)
	require.NoError(t, err)
	assert.Equal(t, []string{"0", "1"}, terms)
}

func TestChunkedAppendMiniredis(t *testing.T) {
	t.Parallel()

	_, client := newMiniredis(t)
	st := redis.New(client, "seq")

	terms, err := fibonacci.Extend(nil, 2500)
	require.NoError(t, err)

	require.NoError(t, st.Append(t.Context(), 0, terms))

	got, err := st.Range(t.Context(), len(terms))
	require.NoError(t, err)
	assert.Equal(t, terms, got)
}

func TestInvalidTerm(t *testing.T) {
	t.Parallel()

	mr, client := newMiniredis(t)

	_, err := mr.Push("seq", "0", "1", `1,"injected":true`)
	require.NoError(t, err)

	_, err = redis.New(client, "seq").Range(t.Context(), 3)
	assert.ErrorContains(t, err, "invalid term at index 2")
}

func TestErrors(t *testing.T) {
	t.Parallel()

	mr, client := newMiniredis(t)
	st := redis.New(client, "seq")

	mr.SetError("LOADING Redis is loading the dataset in memory")

	_, err := st.Range(t.Context(), 5)
	require.ErrorContains(t, err, "redis: reading sequence")

	err = st.Append(t.Context(), 0, []string{"0"})
	require.ErrorContains(t, err, "redis: appending to sequence")

	err = st.Ping(t.Context())
	require.ErrorContains(t, err, "redis: ping")

	mr.SetError("")
	require.NoError(t, st.Ping(t.Context()))
}
