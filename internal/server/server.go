// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Package server implements the HTTP API.
package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/marcciosilva/fibonacci/internal/fibonacci"
	"github.com/marcciosilva/fibonacci/internal/service"
)

// Sequencer returns the first n Fibonacci numbers as base-10 strings.
//
// It is implemented by *service.Service. Validation errors are expected to wrap
// service.ErrNegative or service.ErrTooLarge (answered with a 400), overload
// errors to wrap service.ErrBusy (answered with a 503 and Retry-After), and errors
// wrapping context.Canceled or context.DeadlineExceeded mean the client is gone
// (answered with a 503). Any other error is a 500.
type Sequencer interface {
	Sequence(ctx context.Context, n int) ([]string, error)
}

// Server is the HTTP handler for the API.
type Server struct {
	seq    Sequencer
	logger *slog.Logger
	router *chi.Mux

	// ready reports whether the instance should receive traffic. It starts false
	// and is flipped by the process lifecycle: true once serving, false as soon as
	// shutdown begins, so load balancers stop routing to it before it stops.
	ready atomic.Bool
}

// New returns a Server answering with seq. A nil logger discards log output.
func New(seq Sequencer, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	s := &Server{seq: seq, logger: logger, router: chi.NewRouter()}

	// Order matters: the request ID must exist before anything logs, and the
	// access log wraps the recoverer so that recovered panics are logged as 500s.
	s.router.Use(middleware.RequestID, echoRequestID, s.accessLog, s.recoverer)

	s.router.NotFound(s.handleNotFound)
	s.router.MethodNotAllowed(s.handleMethodNotAllowed)

	// Every route answers HEAD as well as GET, as RFC 9110 expects of a server
	// that supports GET. net/http discards the body of a HEAD response.
	for path, handler := range map[string]http.HandlerFunc{
		"/healthz":      s.handleHealthz,
		"/readyz":       s.handleReadyz,
		"/v1/fibonacci": s.handleFibonacci,
	} {
		s.router.Get(path, handler)
		s.router.Head(path, handler)
	}

	return s
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.router.ServeHTTP(w, r)
}

// SetReady sets the readiness reported by /readyz.
func (s *Server) SetReady(ready bool) {
	s.ready.Store(ready)
}

// handleFibonacci serves GET /v1/fibonacci?n=<n>.
func (s *Server) handleFibonacci(w http.ResponseWriter, r *http.Request) {
	n, err := parseN(r)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, err.Error())

		return
	}

	terms, err := s.seq.Sequence(r.Context(), n)

	switch {
	case errors.Is(err, service.ErrNegative), errors.Is(err, service.ErrTooLarge):
		writeProblem(w, r, http.StatusBadRequest, err.Error())

		return
	case errors.Is(err, service.ErrBusy):
		// Logged at debug like a departed client: under overload this happens for
		// many requests, and a log line each would only add to the load.
		s.logger.DebugContext(r.Context(), "no computation slot freed up in time", slog.Int("n", n))
		w.Header().Set("Retry-After", "1")
		writeProblem(w, r, http.StatusServiceUnavailable, service.ErrBusy.Error())

		return
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		// The client went away before the computation started (while the cache was
		// read or while waiting for a computation slot). It won't read this
		// response, but the access log will show why the request ended.
		s.logger.DebugContext(r.Context(), "request ended before computing", slog.Int("n", n), slog.Any("error", err))
		writeProblem(w, r, http.StatusServiceUnavailable, "")

		return
	case err != nil:
		s.logger.ErrorContext(r.Context(), "computing sequence", slog.Int("n", n), slog.Any("error", err))
		writeProblem(w, r, http.StatusInternalServerError, "")

		return
	}

	w.Header().Set("Content-Type", "application/json")
	// The response for a given n never changes, so clients and proxies may cache
	// it indefinitely. Errors are deliberately not cached: the limits are config.
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.WriteHeader(http.StatusOK)

	// HEAD gets the same status and headers as GET, so it costs the same: on a
	// cold cache it computes the sequence too. Nothing here depends on HEAD being
	// cheap, and keeping one code path keeps the two methods from drifting apart.
	if r.Method == http.MethodHead {
		return
	}

	if err := fibonacci.WriteJSON(w, terms); err != nil {
		// The status line is already sent, so there is nothing left to tell the
		// client. This is almost always the client disconnecting mid-response.
		s.logger.DebugContext(r.Context(), "writing response", slog.Any("error", err))
	}
}

// parseN extracts n from the query string. It only checks syntax; range checks
// belong to the service, which owns the limits.
func parseN(r *http.Request) (int, error) {
	values, ok := r.URL.Query()["n"]

	switch {
	case !ok:
		return 0, errors.New("missing required query parameter n")
	case len(values) > 1:
		return 0, errors.New("query parameter n must be given exactly once")
	}

	n, err := strconv.Atoi(values[0])

	switch {
	case err == nil:
		return n, nil
	case errors.Is(err, strconv.ErrRange):
		// The number is valid but doesn't fit in an int. Atoi returns it clamped
		// to math.MinInt or math.MaxInt, so the service rejects it like any other
		// negative or too-large n, with the same message (including the limit).
		return n, nil
	default:
		return 0, errors.New("n must be a non-negative integer")
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeText(w, http.StatusOK, "ok")
}

func (s *Server) handleReadyz(w http.ResponseWriter, _ *http.Request) {
	if !s.ready.Load() {
		writeText(w, http.StatusServiceUnavailable, "not ready")

		return
	}

	writeText(w, http.StatusOK, "ok")
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	writeProblem(w, r, http.StatusNotFound, "")
}

// handleMethodNotAllowed answers 405 with the Allow header required by RFC 9110.
//
// chi only sets Allow in its built-in 405 handler and doesn't expose the allowed
// methods to custom ones, so they are recomputed by matching the path against
// every method. This only runs on the error path.
func (s *Server) handleMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	for _, method := range []string{
		http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions,
	} {
		if s.router.Match(chi.NewRouteContext(), method, r.URL.Path) {
			w.Header().Add("Allow", method)
		}
	}

	writeProblem(w, r, http.StatusMethodNotAllowed, "")
}

func writeText(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)

	_, _ = w.Write([]byte(body + "\n"))
}
