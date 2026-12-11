// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package main

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseConfigDefaults(t *testing.T) {
	t.Parallel()

	cfg, err := parseConfig(nil, env(nil), io.Discard)
	require.NoError(t, err)

	assert.Equal(t, ":8080", cfg.addr)
	assert.Equal(t, 10_000, cfg.maxN)
	assert.Equal(t, storeMemory, cfg.store)
	assert.Equal(t, slog.LevelInfo, cfg.logLevel)
	assert.Equal(t, 15*time.Second, cfg.shutdownTimeout)
}

func TestParseConfigPrecedence(t *testing.T) {
	t.Parallel()

	getenv := env(map[string]string{
		"FIB_ADDR":           ":9090",
		"FIB_MAX_N":          "500",
		"FIB_STORE":          "redis",
		"FIB_LOG_LEVEL":      "debug",
		"FIB_SHUTDOWN_DELAY": "5s",
	})

	cfg, err := parseConfig([]string{"-max-n", "42"}, getenv, io.Discard)
	require.NoError(t, err)

	assert.Equal(t, ":9090", cfg.addr, "environment overrides defaults")
	assert.Equal(t, 42, cfg.maxN, "flags override the environment")
	assert.Equal(t, storeRedis, cfg.store)
	assert.Equal(t, slog.LevelDebug, cfg.logLevel)
	assert.Equal(t, 5*time.Second, cfg.shutdownDelay)
}

func TestParseConfigErrors(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		args []string
		env  map[string]string
	}{
		"bad env value":     {env: map[string]string{"FIB_MAX_N": "lots"}},
		"bad flag value":    {args: []string{"-max-n", "lots"}},
		"unknown flag":      {args: []string{"-nope"}},
		"extra args":        {args: []string{"serve"}},
		"negative max n":    {args: []string{"-max-n", "-1"}},
		"huge max n":        {args: []string{"-max-n", "100001"}},
		"prewarm over max":  {args: []string{"-max-n", "10", "-prewarm", "11"}},
		"no computations":   {args: []string{"-max-computations", "0"}},
		"no wait":           {args: []string{"-max-wait", "0s"}},
		"long wait":         {args: []string{"-max-wait", "31s"}},
		"unknown store":     {args: []string{"-store", "memcached"}},
		"unknown log level": {args: []string{"-log-level", "loud"}},
		"unknown format":    {args: []string{"-log-format", "xml"}},
		"negative timeout":  {args: []string{"-shutdown-timeout", "-1s"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := parseConfig(tc.args, env(tc.env), io.Discard)
			assert.Error(t, err)
		})
	}
}

func env(vars map[string]string) func(string) string {
	return func(key string) string {
		return vars[key]
	}
}
