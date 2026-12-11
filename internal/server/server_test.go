// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marcciosilva/fibonacci/internal/server"
	"github.com/marcciosilva/fibonacci/internal/service"
	"github.com/marcciosilva/fibonacci/internal/store/memory"
)

const testMaxN = 100

func TestFibonacciOK(t *testing.T) {
	t.Parallel()

	srv := newServer(t)

	for _, tc := range []struct {
		query string
		want  string
	}{
		{query: "n=0", want: "[]"},
		{query: "n=1", want: "[0]"},
		{query: "n=2", want: "[0,1]"},
		{query: "n=5", want: "[0,1,1,2,3]"},
		{query: "n=%2B5", want: "[0,1,1,2,3]"}, // an encoded "+"; a bare "+" decodes to a space
		{query: "n=005", want: "[0,1,1,2,3]"},
		{query: "n=-0", want: "[]"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			t.Parallel()

			rec := do(t, srv, http.MethodGet, "/v1/fibonacci?"+tc.query)

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
			assert.Contains(t, rec.Header().Get("Cache-Control"), "immutable")
			assert.Equal(t, tc.want, rec.Body.String())
		})
	}
}

func TestFibonacciMaxN(t *testing.T) {
	t.Parallel()

	rec := do(t, newServer(t), http.MethodGet, "/v1/fibonacci?n=100")

	require.Equal(t, http.StatusOK, rec.Code)

	var terms []json.Number

	dec := json.NewDecoder(rec.Body)
	dec.UseNumber()

	require.NoError(t, dec.Decode(&terms))
	require.Len(t, terms, testMaxN)
	assert.Equal(t, "218922995834555169026", terms[99].String())
}

func TestFibonacciBadRequest(t *testing.T) {
	t.Parallel()

	srv := newServer(t)

	for _, tc := range []struct {
		name   string
		query  string
		detail string
	}{
		{name: "negative", query: "n=-1", detail: "non-negative"},
		{name: "too large", query: "n=101", detail: "maximum is 100"},
		{name: "int overflow", query: "n=99999999999999999999999", detail: "maximum is 100"},
		{name: "negative int overflow", query: "n=-99999999999999999999999", detail: "non-negative"},
		{name: "missing", query: "", detail: "missing"},
		{name: "empty", query: "n=", detail: "integer"},
		{name: "not a number", query: "n=abc", detail: "integer"},
		{name: "decimal", query: "n=1.5", detail: "integer"},
		{name: "exponent", query: "n=1e3", detail: "integer"},
		{name: "whitespace", query: "n=%205", detail: "integer"},
		{name: "repeated", query: "n=1&n=2", detail: "exactly once"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec := do(t, srv, http.MethodGet, "/v1/fibonacci?"+tc.query)

			problem := requireProblem(t, rec, http.StatusBadRequest)
			assert.Contains(t, problem.Detail, tc.detail)
		})
	}
}

func TestNotFound(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"/", "/nope", "/v1/fibonacci/5", "/v2/fibonacci?n=5"} {
		rec := do(t, newServer(t), http.MethodGet, path)

		requireProblem(t, rec, http.StatusNotFound)
	}
}

func TestMethodNotAllowed(t *testing.T) {
	t.Parallel()

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		rec := do(t, newServer(t), method, "/v1/fibonacci?n=5")

		requireProblem(t, rec, http.StatusMethodNotAllowed)
		assert.Equal(t, []string{http.MethodGet, http.MethodHead}, rec.Header().Values("Allow"))
	}
}

func TestHead(t *testing.T) {
	t.Parallel()

	srv := newServer(t)

	for path, status := range map[string]int{
		"/v1/fibonacci?n=5":  http.StatusOK,
		"/v1/fibonacci?n=-1": http.StatusBadRequest,
		"/healthz":           http.StatusOK,
	} {
		rec := do(t, srv, http.MethodHead, path)

		assert.Equal(t, status, rec.Code, path)
		assert.Equal(t, do(t, srv, http.MethodGet, path).Header().Get("Content-Type"), rec.Header().Get("Content-Type"), path)
	}

	// net/http drops a HEAD body on the wire; the handler shouldn't produce one.
	assert.Empty(t, do(t, srv, http.MethodHead, "/v1/fibonacci?n=5").Body.String())
}

func TestHealth(t *testing.T) {
	t.Parallel()

	srv := newServer(t)

	assert.Equal(t, http.StatusOK, do(t, srv, http.MethodGet, "/healthz").Code)

	// Not ready until the process lifecycle says so, and not ready again once
	// shutdown starts; liveness is unaffected.
	assert.Equal(t, http.StatusServiceUnavailable, do(t, srv, http.MethodGet, "/readyz").Code)

	srv.SetReady(true)
	assert.Equal(t, http.StatusOK, do(t, srv, http.MethodGet, "/readyz").Code)

	srv.SetReady(false)
	assert.Equal(t, http.StatusServiceUnavailable, do(t, srv, http.MethodGet, "/readyz").Code)
	assert.Equal(t, http.StatusOK, do(t, srv, http.MethodGet, "/healthz").Code)
}

func TestRequestID(t *testing.T) {
	t.Parallel()

	srv := newServer(t)

	// A client-supplied ID is propagated...
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/fibonacci?n=-1", nil)
	req.Header.Set("X-Request-ID", "client-id-123")

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	assert.Equal(t, "client-id-123", rec.Header().Get("X-Request-ID"))
	assert.Equal(t, "client-id-123", requireProblem(t, rec, http.StatusBadRequest).RequestID)

	// ...and one is generated otherwise.
	rec = do(t, srv, http.MethodGet, "/v1/fibonacci?n=1")
	assert.NotEmpty(t, rec.Header().Get("X-Request-ID"))
}

func TestCanceledWhileWaiting(t *testing.T) {
	t.Parallel()

	seq := sequencerFunc(func(context.Context, int) ([]string, error) {
		return nil, fmt.Errorf("waiting: %w", context.Canceled)
	})

	rec := do(t, server.New(seq, nil), http.MethodGet, "/v1/fibonacci?n=5")

	requireProblem(t, rec, http.StatusServiceUnavailable)
}

func TestBusy(t *testing.T) {
	t.Parallel()

	seq := sequencerFunc(func(context.Context, int) ([]string, error) {
		return nil, fmt.Errorf("waiting: %w", service.ErrBusy)
	})

	rec := do(t, server.New(seq, nil), http.MethodGet, "/v1/fibonacci?n=5")

	problem := requireProblem(t, rec, http.StatusServiceUnavailable)
	assert.Equal(t, service.ErrBusy.Error(), problem.Detail)
	assert.Equal(t, "1", rec.Header().Get("Retry-After"))
}

func TestInternalErrors(t *testing.T) {
	t.Parallel()

	for name, seq := range map[string]server.Sequencer{
		"error": sequencerFunc(func(context.Context, int) ([]string, error) {
			return nil, errors.New("database on fire")
		}),
		"panic": sequencerFunc(func(context.Context, int) ([]string, error) {
			panic("boom")
		}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rec := do(t, server.New(seq, nil), http.MethodGet, "/v1/fibonacci?n=5")

			problem := requireProblem(t, rec, http.StatusInternalServerError)
			assert.Empty(t, problem.Detail, "internal details must not leak to clients")
			assert.NotContains(t, rec.Body.String(), "fire")
		})
	}
}

// FuzzFibonacci checks that no query string can make the endpoint return anything
// but a valid sequence of the requested length or a 400 problem.
func FuzzFibonacci(f *testing.F) {
	for _, seed := range []string{"5", "0", "-1", "100", "101", "abc", "", "1e3", "+7", "0x10", "9999999999999999999999"} {
		f.Add(seed)
	}

	srv := newServer(f)

	f.Fuzz(func(t *testing.T, n string) {
		rec := do(t, srv, http.MethodGet, "/v1/fibonacci?n="+url.QueryEscape(n))

		switch rec.Code {
		case http.StatusOK:
			var terms []json.Number

			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &terms))
			assert.LessOrEqual(t, len(terms), testMaxN)
		case http.StatusBadRequest:
			requireProblem(t, rec, http.StatusBadRequest)
		default:
			t.Fatalf("n=%q: unexpected status %d: %s", n, rec.Code, rec.Body)
		}
	})
}

func newServer(tb testing.TB) *server.Server {
	tb.Helper()

	svc, err := service.New(memory.New(), nil, service.Config{MaxN: testMaxN})
	require.NoError(tb, err)

	return server.New(svc, nil)
}

func do(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, target, nil))

	return rec
}

func requireProblem(t *testing.T, rec *httptest.ResponseRecorder, status int) server.Problem {
	t.Helper()

	require.Equal(t, status, rec.Code, "body: %s", rec.Body)
	require.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))

	var problem server.Problem

	require.NoError(t, json.NewDecoder(strings.NewReader(rec.Body.String())).Decode(&problem))

	assert.Equal(t, status, problem.Status)
	assert.Equal(t, http.StatusText(status), problem.Title)
	assert.Equal(t, "about:blank", problem.Type)

	return problem
}

type sequencerFunc func(ctx context.Context, n int) ([]string, error)

func (f sequencerFunc) Sequence(ctx context.Context, n int) ([]string, error) {
	return f(ctx, n)
}
