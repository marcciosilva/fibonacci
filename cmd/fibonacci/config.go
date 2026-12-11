// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/marcciosilva/fibonacci/internal/service"
	"github.com/marcciosilva/fibonacci/internal/store/redis"
)

// Store backends selectable with -store.
const (
	storeMemory = "memory"
	storeRedis  = "redis"
)

// maxMaxN is the largest -max-n allowed. Responses grow with n²: at this limit a
// single response is about 1 GB, which is already far more than any client
// should ask for. It also keeps any n that overflows an int out of range.
const maxMaxN = 100_000

// envPrefix prefixes the environment variable equivalent of every flag, e.g.
// -max-n can also be set with FIB_MAX_N. Flags take precedence over the
// environment, which takes precedence over defaults.
const envPrefix = "FIB_"

// writeTimeout is the HTTP server's write timeout. It leaves room for the
// largest responses (around 10MB at the default max n) on slow links.
const writeTimeout = 60 * time.Second

// config is the process configuration.
type config struct {
	addr            string
	maxN            int
	prewarm         int
	maxComputations int
	maxWait         time.Duration
	store           string
	redisAddr       string
	redisKey        string
	storeTimeout    time.Duration
	shutdownDelay   time.Duration
	shutdownTimeout time.Duration
	logLevel        slog.Level
	logFormat       string
	version         bool
}

// parseConfig parses command line arguments, falling back to environment
// variables looked up with getenv. It takes both as parameters so it can be
// tested without touching the process state.
func parseConfig(args []string, getenv func(string) string, output io.Writer) (config, error) {
	var cfg config

	fs := flag.NewFlagSet("fibonacci", flag.ContinueOnError)
	fs.SetOutput(output)

	fs.StringVar(&cfg.addr, "addr", ":8080", "address to listen on")
	fs.IntVar(&cfg.maxN, "max-n", 10_000, "largest n accepted; bounds CPU, memory and response size per request")
	fs.IntVar(&cfg.maxComputations, "max-computations", service.DefaultMaxComputations,
		"how many sequences may be computed at once; bounds CPU and memory when the cache can't help")
	fs.DurationVar(&cfg.maxWait, "max-wait", service.DefaultMaxWait,
		"how long a request waits for a computation slot before getting a 503")
	fs.IntVar(&cfg.prewarm, "prewarm", 0, "compute and cache this many terms at startup, before reporting ready")
	fs.StringVar(&cfg.store, "store", storeMemory, "cache backend: memory or redis")
	fs.StringVar(&cfg.redisAddr, "redis-addr", "localhost:6379", "Redis address, with -store=redis")
	fs.StringVar(&cfg.redisKey, "redis-key", redis.DefaultKey, "Redis key holding the sequence, with -store=redis")
	fs.DurationVar(&cfg.storeTimeout, "store-timeout", 500*time.Millisecond, "timeout for each cache operation")
	fs.DurationVar(&cfg.shutdownDelay, "shutdown-delay", 0,
		"on shutdown, how long to keep serving while reporting not ready, so load balancers can stop sending traffic")
	fs.DurationVar(&cfg.shutdownTimeout, "shutdown-timeout", 15*time.Second, "how long to wait for in-flight requests on shutdown")
	fs.TextVar(&cfg.logLevel, "log-level", slog.LevelInfo, "log level: debug, info, warn or error")
	fs.StringVar(&cfg.logFormat, "log-format", "json", "log format: json or text")
	fs.BoolVar(&cfg.version, "version", false, "print the version and exit")

	// Apply environment variables as new defaults before parsing the command line.
	var envErr error

	fs.VisitAll(func(f *flag.Flag) {
		name := envPrefix + strings.ToUpper(strings.ReplaceAll(f.Name, "-", "_"))

		if value := getenv(name); value != "" {
			if err := f.Value.Set(value); err != nil {
				envErr = errors.Join(envErr, fmt.Errorf("invalid value %q for %s: %w", value, name, err))
			}
		}
	})

	if envErr != nil {
		return config{}, envErr
	}

	if err := fs.Parse(args); err != nil {
		return config{}, err
	}

	if fs.NArg() > 0 {
		return config{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	return cfg, cfg.validate()
}

func (cfg config) validate() error {
	var errs []error

	if cfg.maxN < 0 || cfg.maxN > maxMaxN {
		errs = append(errs, fmt.Errorf("-max-n must be between 0 and %d", maxMaxN))
	}

	if cfg.maxComputations < 1 {
		errs = append(errs, errors.New("-max-computations must be at least 1"))
	}

	// A request that waits for a slot still has to compute and send its response
	// before the write timeout, so it may wait for half of it at most.
	if cfg.maxWait <= 0 || cfg.maxWait > writeTimeout/2 {
		errs = append(errs, fmt.Errorf("-max-wait must be positive and at most %s", writeTimeout/2))
	}

	if cfg.prewarm < 0 || cfg.prewarm > cfg.maxN {
		errs = append(errs, fmt.Errorf("-prewarm must be between 0 and -max-n (%d)", cfg.maxN))
	}

	if cfg.store != storeMemory && cfg.store != storeRedis {
		errs = append(errs, fmt.Errorf("-store must be %s or %s, got %s", storeMemory, storeRedis, strconv.Quote(cfg.store)))
	}

	if cfg.logFormat != "json" && cfg.logFormat != "text" {
		errs = append(errs, fmt.Errorf("-log-format must be json or text, got %s", strconv.Quote(cfg.logFormat)))
	}

	for name, d := range map[string]time.Duration{
		"-store-timeout":    cfg.storeTimeout,
		"-shutdown-delay":   cfg.shutdownDelay,
		"-shutdown-timeout": cfg.shutdownTimeout,
	} {
		if d < 0 {
			errs = append(errs, fmt.Errorf("%s must not be negative", name))
		}
	}

	return errors.Join(errs...)
}
