// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

//go:build integration

// Package integration_test runs the real binary and talks to it over HTTP.
package integration_test

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// binary is the path to the binary built once by TestMain.
var binary string //nolint:gochecknoglobals // set once by TestMain

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fibonacci-integration")
	if err != nil {
		panic(err)
	}

	binary = filepath.Join(dir, "fibonacci")

	build := exec.Command("go", "build", "-race", "-o", binary, "github.com/marcciosilva/fibonacci/cmd/fibonacci")
	build.Stdout, build.Stderr = os.Stderr, os.Stderr

	if err := build.Run(); err != nil {
		panic(err)
	}

	code := m.Run()

	os.RemoveAll(dir)

	os.Exit(code)
}

// instance is a running copy of the service.
type instance struct {
	cmd     *exec.Cmd
	baseURL string
	done    chan struct{} // closed when the process exits
	err     error         // exit error, valid once done is closed
}

// wait waits up to timeout for the process to exit and returns its exit error.
func (inst *instance) wait(t *testing.T, timeout time.Duration) error {
	t.Helper()

	select {
	case <-inst.done:
		return inst.err
	case <-time.After(timeout):
		t.Fatalf("the process did not exit within %s", timeout)

		return nil
	}
}

// start runs the binary on a random port and waits until it is ready.
func start(t *testing.T, args ...string) *instance {
	t.Helper()

	cmd := exec.Command(binary, append([]string{"-addr", "127.0.0.1:0", "-log-level", "debug"}, args...)...)

	stderr, err := cmd.StderrPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())

	inst := &instance{cmd: cmd, done: make(chan struct{})}

	// The first log line announcing the listener tells us the port.
	addr := make(chan string, 1)

	go func() {
		scanner := bufio.NewScanner(stderr)

		for scanner.Scan() {
			t.Log(scanner.Text())

			var line struct {
				Msg  string `json:"msg"`
				Addr string `json:"addr"`
			}

			if json.Unmarshal(scanner.Bytes(), &line) == nil && line.Msg == "listening" {
				addr <- line.Addr
			}
		}

		inst.err = cmd.Wait()
		close(inst.done)
	}()

	t.Cleanup(func() {
		cmd.Process.Kill()
		<-inst.done
	})

	select {
	case a := <-addr:
		inst.baseURL = "http://" + a
	case <-inst.done:
		t.Fatalf("binary exited before listening: %v", inst.err)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the binary to listen")
	}

	require.Eventually(t, func() bool {
		resp, err := http.Get(inst.baseURL + "/readyz")
		if err != nil {
			return false
		}

		resp.Body.Close()

		return resp.StatusCode == http.StatusOK
	}, 10*time.Second, 20*time.Millisecond)

	return inst
}

func (inst *instance) get(t *testing.T, path string) (*http.Response, []byte) {
	t.Helper()

	resp, err := http.Get(inst.baseURL + path)
	require.NoError(t, err)

	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return resp, body
}

func TestEndpoints(t *testing.T) {
	t.Parallel()

	inst := start(t, "-max-n", "1000")

	resp, body := inst.get(t, "/v1/fibonacci?n=5")
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "[0,1,1,2,3]", string(body))

	// The response for the largest n is valid JSON with exact big numbers.
	resp, body = inst.get(t, "/v1/fibonacci?n=1000")
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var terms []json.Number
	require.NoError(t, json.Unmarshal(body, &terms))
	require.Len(t, terms, 1000)
	assert.Equal(t, "354224848179261915075", terms[100].String())

	for path, status := range map[string]int{
		"/v1/fibonacci?n=-1":   http.StatusBadRequest,
		"/v1/fibonacci?n=abc":  http.StatusBadRequest,
		"/v1/fibonacci?n=1001": http.StatusBadRequest,
		"/v1/fibonacci":        http.StatusBadRequest,
		"/nope":                http.StatusNotFound,
		"/healthz":             http.StatusOK,
	} {
		resp, _ := inst.get(t, path)
		assert.Equal(t, status, resp.StatusCode, path)
	}

	resp, err := http.Post(inst.baseURL+"/v1/fibonacci?n=5", "text/plain", nil)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
}

func TestGracefulShutdown(t *testing.T) {
	t.Parallel()

	inst := start(t)

	require.NoError(t, inst.cmd.Process.Signal(syscall.SIGTERM))

	assert.NoError(t, inst.wait(t, 10*time.Second), "the process should exit cleanly on SIGTERM")
}

// TestShutdownDelay checks that during the shutdown delay the service keeps
// serving requests but reports not ready, so load balancers can drain it.
func TestShutdownDelay(t *testing.T) {
	t.Parallel()

	inst := start(t, "-shutdown-delay", "2s")

	require.NoError(t, inst.cmd.Process.Signal(syscall.SIGTERM))

	require.Eventually(t, func() bool {
		resp, _ := inst.get(t, "/readyz")

		return resp.StatusCode == http.StatusServiceUnavailable
	}, time.Second, 10*time.Millisecond)

	resp, body := inst.get(t, "/v1/fibonacci?n=5")
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "[0,1,1,2,3]", string(body))

	assert.NoError(t, inst.wait(t, 10*time.Second))
}

// TestRedisStore runs the service against Redis, if one is available.
func TestRedisStore(t *testing.T) {
	t.Parallel()

	addr := os.Getenv("FIB_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("FIB_TEST_REDIS_ADDR is not set; run `make test-integration`")
	}

	key := "fibonacci:integration:" + t.Name()

	// Two replicas sharing one Redis: the second serves what the first cached.
	first := start(t, "-store", "redis", "-redis-addr", addr, "-redis-key", key)
	second := start(t, "-store", "redis", "-redis-addr", addr, "-redis-key", key)

	for _, inst := range []*instance{first, second, first} {
		resp, body := inst.get(t, "/v1/fibonacci?n=50")
		require.Equal(t, http.StatusOK, resp.StatusCode)

		var terms []json.Number
		require.NoError(t, json.Unmarshal(body, &terms))
		assert.Equal(t, "7778742049", terms[49].String())
	}
}

// TestRedisUnavailable checks that a missing cache degrades performance, not
// availability.
func TestRedisUnavailable(t *testing.T) {
	t.Parallel()

	inst := start(t, "-store", "redis", "-redis-addr", "127.0.0.1:1", "-store-timeout", "100ms")

	resp, body := inst.get(t, "/v1/fibonacci?n=5")
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "[0,1,1,2,3]", string(body))
}
