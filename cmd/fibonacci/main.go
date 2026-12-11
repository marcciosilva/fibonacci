// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Command fibonacci serves the Fibonacci sequence over HTTP.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/marcciosilva/fibonacci/internal/server"
	"github.com/marcciosilva/fibonacci/internal/service"
	"github.com/marcciosilva/fibonacci/internal/store"
	"github.com/marcciosilva/fibonacci/internal/store/memory"
	"github.com/marcciosilva/fibonacci/internal/store/redis"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	// SIGTERM is what Kubernetes (and docker stop) send; SIGINT is Ctrl-C.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	// Once a signal arrives, restore default handling, so a second Ctrl-C kills
	// the process instead of waiting for the graceful shutdown.
	go func() {
		<-ctx.Done()
		stop()
	}()

	err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)

	stop()

	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}

		fmt.Fprintln(os.Stderr, "fibonacci:", err)
		os.Exit(1)
	}
}

// run is the whole program, minus signal handling and process exit, so that it
// reads top to bottom and can be tested in-process. It serves until ctx is
// canceled, then shuts down gracefully.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	cfg, err := parseConfig(args, getenv, stderr)
	if err != nil {
		return err
	}

	if cfg.version {
		fmt.Fprintln(stdout, version)

		return nil
	}

	logger := newLogger(cfg, stderr)

	st, closeStore := newStore(ctx, cfg, logger)
	defer closeStore()

	svc, err := service.New(st, logger, service.Config{
		MaxN:            cfg.maxN,
		StoreTimeout:    cfg.storeTimeout,
		MaxComputations: cfg.maxComputations,
		MaxWait:         cfg.maxWait,
	})
	if err != nil {
		return err
	}

	srv := server.New(svc, logger)

	httpServer := &http.Server{
		Handler: srv,
		// Timeouts protect against slow or idle clients holding connections (and
		// goroutines) forever. The write timeout leaves room for the largest
		// responses (around 10MB at the default max n) on slow links.
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	// Listen before serving so a bad address fails fast, and so the actual address
	// is known when listening on port 0.
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.addr)
	if err != nil {
		return fmt.Errorf("listening: %w", err)
	}

	logger.Info("listening",
		slog.String("addr", listener.Addr().String()),
		slog.String("version", version),
		slog.String("store", cfg.store),
		slog.Int("max_n", cfg.maxN),
	)

	serveErr := make(chan error, 1)

	go func() {
		serveErr <- httpServer.Serve(listener)
	}()

	if cfg.prewarm > 0 {
		start := time.Now()

		if _, err := svc.Sequence(ctx, cfg.prewarm); err != nil {
			logger.Warn("prewarm failed", slog.Any("error", err))
		} else {
			logger.Info("prewarmed cache", slog.Int("terms", cfg.prewarm), slog.Duration("duration", time.Since(start)))
		}
	}

	srv.SetReady(true)

	select {
	case err := <-serveErr:
		return fmt.Errorf("serving: %w", err)
	case <-ctx.Done():
	}

	return shutdown(ctx, srv, httpServer, cfg, logger)
}

// shutdown stops the server gracefully.
//
// In Kubernetes, removing a pod from the Service endpoints races with the pod
// receiving SIGTERM, so the pod first reports not ready and keeps serving for
// shutdownDelay while load balancers catch up, then stops accepting connections
// and waits up to shutdownTimeout for in-flight requests to finish.
func shutdown(ctx context.Context, srv *server.Server, httpServer *http.Server, cfg config, logger *slog.Logger) error {
	logger.Info("shutting down", slog.Duration("delay", cfg.shutdownDelay), slog.Duration("timeout", cfg.shutdownTimeout))

	srv.SetReady(false)
	time.Sleep(cfg.shutdownDelay)

	// ctx is already canceled (that is what started the shutdown), so the
	// deadline is derived from it without its cancellation.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.shutdownTimeout)
	defer cancel()

	if err := httpServer.Shutdown(ctx); err != nil {
		return fmt.Errorf("shutting down: %w", err)
	}

	logger.Info("stopped")

	return nil
}

// newStore returns the configured cache and a function releasing its resources.
//
// An unreachable Redis is not fatal: the service is correct without a cache, and
// the client reconnects on its own, so failing to start would only turn a
// degraded cache into an outage.
func newStore(ctx context.Context, cfg config, logger *slog.Logger) (store.Store, func()) {
	if cfg.store != storeRedis {
		return memory.New(), func() {}
	}

	client := goredis.NewClient(&goredis.Options{Addr: cfg.redisAddr})
	st := redis.New(client, cfg.redisKey)

	pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	if err := st.Ping(pingCtx); err != nil {
		logger.Warn("redis is unavailable, serving without a cache until it recovers",
			slog.String("redis_addr", cfg.redisAddr), slog.Any("error", err))
	}

	return st, func() {
		if err := client.Close(); err != nil {
			logger.Warn("closing redis client", slog.Any("error", err))
		}
	}
}

func newLogger(cfg config, w io.Writer) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.logLevel}

	if cfg.logFormat == "text" {
		return slog.New(slog.NewTextHandler(w, opts))
	}

	return slog.New(slog.NewJSONHandler(w, opts))
}
