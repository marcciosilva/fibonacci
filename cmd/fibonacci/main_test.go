// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunVersion(t *testing.T) {
	t.Parallel()

	var stdout bytes.Buffer

	require.NoError(t, run(t.Context(), []string{"-version"}, env(nil), &stdout, io.Discard))
	assert.Equal(t, "dev\n", stdout.String())
}

func TestRunHelp(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer

	err := run(t.Context(), []string{"-h"}, env(nil), io.Discard, &stderr)
	require.ErrorIs(t, err, flag.ErrHelp)
	assert.Contains(t, stderr.String(), "-max-n")
}

func TestRunStartupErrors(t *testing.T) {
	t.Parallel()

	for name, args := range map[string][]string{
		"invalid config":   {"-store", "memcached"},
		"invalid address":  {"-addr", "127.0.0.1:99999"},
		"invalid max n":    {"-max-n", "-5"},
		"unexpected value": {"extra"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.Error(t, run(t.Context(), args, env(nil), io.Discard, io.Discard))
		})
	}
}

func TestRunServesAndShutsDown(t *testing.T) {
	t.Parallel()

	inst := startRun(t, "-prewarm", "100")

	assert.Equal(t, "[0,1,1,2,3]", inst.get(t, "/v1/fibonacci?n=5"))
	assert.Contains(t, inst.logs(), "prewarmed cache")

	inst.stop(t)
	assert.Contains(t, inst.logs(), `"msg":"stopped"`)
}

func TestRunRedis(t *testing.T) {
	t.Parallel()

	mr := miniredis.RunT(t)
	inst := startRun(t, "-store", "redis", "-redis-addr", mr.Addr(), "-redis-key", "seq")

	assert.Equal(t, "[0,1,1,2,3]", inst.get(t, "/v1/fibonacci?n=5"))

	length, err := mr.List("seq")
	require.NoError(t, err)
	assert.Len(t, length, 5, "the computed terms are written to Redis")

	inst.stop(t)
}

// TestRunRedisUnavailable checks that the service starts and serves without its
// cache rather than failing.
func TestRunRedisUnavailable(t *testing.T) {
	t.Parallel()

	inst := startRun(t, "-store", "redis", "-redis-addr", "127.0.0.1:1", "-store-timeout", "50ms")

	assert.Contains(t, inst.logs(), "redis is unavailable")
	assert.Equal(t, "[0,1,1,2,3]", inst.get(t, "/v1/fibonacci?n=5"))

	inst.stop(t)
}

func TestNewLogger(t *testing.T) {
	t.Parallel()

	for format, want := range map[string]string{
		"json": `"msg":"hello"`,
		"text": "msg=hello",
	} {
		var buf bytes.Buffer

		newLogger(config{logFormat: format, logLevel: slog.LevelInfo}, &buf).Info("hello")
		newLogger(config{logFormat: format, logLevel: slog.LevelInfo}, &buf).Debug("filtered")

		assert.Contains(t, buf.String(), want, format)
		assert.NotContains(t, buf.String(), "filtered", format)
	}
}

// running is an in-process instance of the program started by startRun.
type running struct {
	baseURL string
	cancel  context.CancelFunc
	done    chan error

	lines chan string
	seen  []string
}

// startRun runs the program on a random port and waits for it to listen.
func startRun(t *testing.T, args ...string) *running {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	pr, pw := io.Pipe()

	inst := &running{cancel: cancel, done: make(chan error, 1), lines: make(chan string, 1000)}

	go func() {
		scanner := bufio.NewScanner(pr)
		for scanner.Scan() {
			inst.lines <- scanner.Text()
		}

		close(inst.lines)
	}()

	go func() {
		inst.done <- run(ctx, append([]string{"-addr", "127.0.0.1:0"}, args...), env(nil), io.Discard, pw)

		pw.Close()
	}()

	t.Cleanup(func() {
		cancel()
		<-inst.done
	})

	deadline := time.After(10 * time.Second)

	for inst.baseURL == "" {
		select {
		case line := <-inst.lines:
			inst.seen = append(inst.seen, line)

			var entry struct {
				Msg  string `json:"msg"`
				Addr string `json:"addr"`
			}

			if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == "listening" {
				inst.baseURL = "http://" + entry.Addr
			}
		case err := <-inst.done:
			t.Fatalf("run returned before listening: %v", err)
		case <-deadline:
			t.Fatal("timed out waiting for the server to listen")
		}
	}

	return inst
}

// logs returns everything logged so far.
func (inst *running) logs() string {
	for {
		select {
		case line, ok := <-inst.lines:
			if !ok {
				return strings.Join(inst.seen, "\n")
			}

			inst.seen = append(inst.seen, line)
		case <-time.After(50 * time.Millisecond):
			return strings.Join(inst.seen, "\n")
		}
	}
}

func (inst *running) get(t *testing.T, path string) string {
	t.Helper()

	// Readiness is set after the listener starts (and after prewarming).
	require.Eventually(t, func() bool {
		resp, err := http.Get(inst.baseURL + "/readyz")
		if err != nil {
			return false
		}

		resp.Body.Close()

		return resp.StatusCode == http.StatusOK
	}, 10*time.Second, 10*time.Millisecond)

	resp, err := http.Get(inst.baseURL + path)
	require.NoError(t, err)

	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return string(body)
}

// stop cancels the context, as a signal would, and checks for a clean exit.
func (inst *running) stop(t *testing.T) {
	t.Helper()

	inst.cancel()

	select {
	case err := <-inst.done:
		require.NoError(t, err)

		inst.done <- nil // for the cleanup
	case <-time.After(10 * time.Second):
		t.Fatal("run did not return after cancellation")
	}
}
