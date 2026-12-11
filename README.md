# fibonacci

An HTTP service that returns the first `n` numbers of the Fibonacci sequence.

```console
$ curl 'localhost:8080/v1/fibonacci?n=5'
[0,1,1,2,3]
```

It is written to be run in production and maintained for years: bounded resource use,
exact results for any `n` it accepts, a pluggable cache that can be shared between replicas,
graceful shutdown for Kubernetes, and tests from the arithmetic up to the real binary.

- [API](#api)
- [Running it](#running-it)
- [Development](#development)
- [Design](#design)
- [What I would do next](#what-i-would-do-next)

## API

### `GET /v1/fibonacci?n=<n>`

Returns a JSON array with the first `n` Fibonacci numbers, starting at 0.

| Request                      | Status | Body                                        |
| ---------------------------- | ------ | ------------------------------------------- |
| `n=5`                        | 200    | `[0,1,1,2,3]`                               |
| `n=0`                        | 200    | `[]`                                        |
| `n=-1`                       | 400    | problem: `n must be a non-negative integer` |
| `n=abc`, `n=1.5`, `n=`       | 400    | problem: `n must be a non-negative integer` |
| `n` missing or repeated      | 400    | problem describing the issue                |
| `n` above the limit (10,000) | 400    | problem: `n is too large: the maximum is …` |
| no slot free in `-max-wait`  | 503    | problem, with `Retry-After: 1`              |
| client gone while waiting    | 503    | problem (the client is not reading it)      |
| unknown path                 | 404    | problem                                     |
| method other than GET, HEAD  | 405    | problem, with an `Allow` header             |
| unexpected failure (a bug)   | 500    | problem, without internal details           |

Successful responses are `application/json` with `Cache-Control: public, max-age=31536000, immutable`:
the answer for a given `n` never changes, so any HTTP cache or CDN in front of the service can keep it forever.

Errors use [RFC 9457](https://www.rfc-editor.org/rfc/rfc9457) problem details (`application/problem+json`),
with the request ID so a client report can be matched to the server logs:

```json
{"type":"about:blank","title":"Bad Request","status":400,"detail":"n must be a non-negative integer","request_id":"host/abc-000002"}
```

Every response carries an `X-Request-Id` header; a client-supplied one is propagated.

**Large numbers.** F(93) is the largest Fibonacci number that fits in a `uint64`, and the 10,000th has 2,090 digits.
They are returned as exact JSON numbers, exactly as the spec's example shows. JSON itself has no size limit for numbers,
but some parsers do: JavaScript's `JSON.parse` silently rounds anything above 2^53 (from F(79) on).
Such clients should use a big-number-aware parser. If that turned out to be a common problem,
the fix would be a new API version returning strings, not a change to `/v1`.

### Operational endpoints

- `GET /healthz`: liveness. It is 200 while the process can serve HTTP.
- `GET /readyz`: readiness. It is 200 once the service is ready, and 503 before that and during shutdown.

## Running it

Everything goes through the Makefile; `make help` lists the targets.

**Locally** (Go 1.27):

```sh
make run          # in-memory cache, on :8080
make run-redis    # starts Redis in Docker and uses it as the cache
```

**Configuration.** Every flag can also be set as an environment variable: `-max-n` is `FIB_MAX_N`, and so on.
Flags win over the environment, and the environment wins over the defaults.

| Flag                | Default              | Purpose                                                                     |
| ------------------- | -------------------- | --------------------------------------------------------------------------- |
| `-addr`             | `:8080`              | Listen address                                                              |
| `-max-n`            | `10000`              | Largest `n` accepted (at most 100,000)                                      |
| `-store`            | `memory`             | Cache backend: `memory` or `redis`                                          |
| `-redis-addr`       | `localhost:6379`     | Redis address                                                               |
| `-redis-key`        | `fibonacci:sequence` | Redis key for the sequence                                                  |
| `-store-timeout`    | `500ms`              | Timeout for each cache operation                                            |
| `-prewarm`          | `0`                  | Terms to compute before reporting ready                                     |
| `-max-computations` | `2`                  | Requests computing at once; others wait for a slot (see `-max-wait`)        |
| `-max-wait`         | `5s`                 | How long a request waits for a slot before a 503 (at most 30s)              |
| `-shutdown-delay`   | `0`                  | Time to keep serving while not ready after SIGTERM (set it in Kubernetes)  |
| `-shutdown-timeout` | `15s`                | Maximum time to wait for in-flight requests                                 |
| `-log-level`        | `info`               | `debug`, `info`, `warn`, `error`                                            |
| `-log-format`       | `json`               | `json` or `text`                                                            |
| `-version`          |                      | Print the version and exit                                                  |

**Docker.** `make docker-build docker-run` builds the image and runs it.
The image is built from `scratch` and contains the static binary only (about 10 MB). It runs as a non-root user.

**Kubernetes.** `make docker-build k8s-deploy` applies [`deploy/kubernetes`](deploy/kubernetes) to the current context.
For a local cluster, load the image first, e.g. `kind load docker-image fibonacci:dev`.
For a real one, push the image to a registry and pin the image by digest. The Deployment runs two replicas with:

- readiness and liveness probes;
- a rolling update that never removes capacity (`maxUnavailable: 0`);
- resource requests and limits;
- a restricted security context: non-root, read-only root filesystem, all capabilities dropped, the default seccomp profile;
- a shutdown delay, so pods leave the Service before they stop accepting connections.

## Development

```sh
make test              # unit tests, race detector; fails if any package is under 80% coverage
make test-integration  # builds and runs the real binary; tests against a real Redis in a container
make fuzz              # fuzzes the HTTP endpoint (FUZZTIME=30s)
make bench             # benchmarks
make lint              # golangci-lint, pinned version
make fmt               # gofumpt + gci, go mod tidy
```

```text
cmd/fibonacci/          main: configuration, wiring, graceful shutdown
internal/fibonacci/     the arithmetic and the JSON encoder, with no I/O
internal/service/       validation, cache lookups, computing the rest, sharing work
internal/server/        HTTP: routing, parsing n, problem responses, middleware, health
internal/store/         the cache interface
  memory/               in-process implementation
  redis/                Redis implementation
  storetest/            the contract every implementation must pass
test/integration/       end-to-end tests against the compiled binary
deploy/kubernetes/      Deployment and Service
```

Dependencies are deliberately few:

- [chi](https://github.com/go-chi/chi) for routing and middleware; it is compatible with `net/http`.
- [go-redis](https://github.com/redis/go-redis).
- `golang.org/x/sync` for `singleflight`.
- [testify](https://github.com/stretchr/testify) and [miniredis](https://github.com/alicebob/miniredis) for tests.

Logging is the standard library's `log/slog`.

Conventions follow [Talos](https://github.com/siderolabs/talos):

- an MPL-2.0 header in every source file;
- conventional commits with a DCO sign-off (`git commit -s`);
- golangci-lint with every linter enabled, plus an explicit, commented list of exceptions;
- reusable contract tests for interchangeable backends;
- the Makefile as the single entrypoint.

## Design

### The limit on `n`

The sequence grows exponentially: F(n) has about 0.21·n decimal digits, so the response for `n` grows with n².
At n = 10,000 the response is about 10 MB, and n = 100,000 would be about 1 GB.
Without a limit, one request could exhaust the server's memory or saturate its network link, so `-max-n` bounds CPU,
memory and response size per request. 10,000 is far beyond any realistic use, and it is configurable up to 100,000.
Raising it also raises the memory a pod needs: the Deployment's 256 MiB limit is sized for the default.

Requests above the limit get a 400, not a 413 or 422:

- 413 (Content Too Large) is about the *request* body.
- 422 is reasonable, but it is mostly used for semantically invalid bodies.
- 400 is what clients and proxies universally understand.

The `detail` message states the limit.

### Computing exactly

Terms are computed with `math/big`. While prototyping, I found that converting a big number to decimal costs far
more than adding it to the previous one: the additions for 10,000 terms take a few milliseconds,
and converting the results to decimal takes over 20 times as long.
So terms are converted once, when computed, and cached as **decimal strings**.
Serving a cached response then involves no arithmetic and no conversion. Strings also serialize trivially to Redis,
and they are exactly what goes on the wire.

From `make bench` (Apple M-series laptop):

| Operation, 10,000 terms                                  | Time    | Allocated                    |
| -------------------------------------------------------- | ------- | ---------------------------- |
| Compute from scratch, incl. decimal (`fibonacci.Extend`) | ~66 ms  | ~41 MB, mostly short-lived   |
| Write the cached terms as JSON (`fibonacci.WriteJSON`)   | ~0.4 ms | one 32 KB buffer             |

Responses are streamed through a 32 KB buffer rather than built in memory, so a 10 MB response costs 32 KB.

### The cache

The first `n` numbers are a **prefix** of the first `m` numbers for any `m > n`. So the cache is not a map from `n` to responses,
which would store the same numbers thousands of times. It is **a single sequence that only grows**:

```go
type Store interface {
	// Range returns the first min(n, len) cached terms.
	Range(ctx context.Context, n int) ([]string, error)
	// Append adds terms starting at index from, only if exactly from terms are cached.
	Append(ctx context.Context, from int, terms []string) error
}
```

- **It is bounded.** The sequence never grows past `-max-n`: about 10 MB of digits at 10,000 terms.
  There is no eviction because there is nothing to evict.
- **A request** reads the cached prefix. If the prefix is long enough, that is the answer.
  Otherwise the service computes the missing terms *starting from the last two cached ones*, then appends them.
- **Concurrent writers are safe without locks.** `Append` only succeeds if the cache holds exactly `from` terms.
  Fibonacci numbers are deterministic, so when two replicas race to append the same terms, the loser's write is a no-op
  and the result is identical either way. In Redis this check-and-push is a Lua script, which is atomic.
- **Identical concurrent requests are computed once.** `singleflight` makes them share one computation and one
  cache write, which are not cancelable: one impatient client can't throw away the work that the others are waiting
  for. A request that had to queue for a slot (below) reads the cache again first, since an identical request may
  have filled it meanwhile.
- **Computations are bounded.** `singleflight` only merges requests for the same `n`. When the cache can't help
  (a cold start, or Redis down), requests for different `n` each compute from scratch, and 10,000 terms cost
  tens of milliseconds of CPU and tens of megabytes of short-lived allocations. At most `-max-computations` requests
  compute at once; the rest wait for a slot, and get a 503 with `Retry-After` if none frees up within `-max-wait`
  or if the client goes away first. This bounds the CPU and the garbage that computing creates, and keeps the queue
  from growing for as long as clients keep their connections open. It does not bound how many large responses are
  being written at once, which is what rate limiting (below) is for. The Deployment also sets `GOMEMLIMIT` a little under the memory limit,
  so the garbage collector works harder before the container is OOM-killed.
- **The cache is an optimization, never a dependency.** If the cache errors, times out (`-store-timeout`),
  or returns invalid data, the service logs it and computes from scratch. While reads fail, requests don't write
  to the cache either, so a Redis that is down doesn't make each request wait out `-store-timeout` twice.
  The client still gets a correct 200, so a Redis outage degrades latency, not availability.
  For the same reason, the service starts even if Redis is unreachable.
- **Data from Redis is validated** before it is used. Every term must be a canonical decimal number,
  because it is written verbatim into the JSON response, and a corrupted or tampered key must not become a corrupted
  (or injected) response.

**An honest note on Redis.** Computing all 10,000 terms in-process takes about 66 ms. The in-memory cache makes every
later request cost a fraction of a millisecond, so a Redis round trip is not faster than a warm local cache.
What Redis adds is *shared* state:

- new replicas, autoscaled pods and pods restarted after a rollout start warm;
- the work is done once per cluster instead of once per pod.

With this little to compute, `-prewarm` plus the in-memory store is a perfectly good deployment.
The interface exists so the choice can be made per deployment, and the contract suite in
`internal/store/storetest` guarantees that every backend behaves identically: both implementations pass it.

### HTTP and operations

- **Errors.** Every error is a problem document. Error responses are `no-store`, so a transient failure is never
  cached. Panics are recovered into a logged 500, and the response gives no internal details.
- **Timeouts.** The server sets timeouts for reading headers, reading the request, writing the response and idle
  connections, and caps the header size. Without them, slow clients can hold goroutines and file descriptors forever.
- **Graceful shutdown.** In Kubernetes, removing a pod from the Service endpoints and sending it SIGTERM happen at the
  same time, so a pod that stops immediately drops requests still being routed to it. On SIGTERM the service:
  1. reports not ready;
  2. keeps serving for `-shutdown-delay`;
  3. stops accepting connections;
  4. waits up to `-shutdown-timeout` for in-flight requests to finish.

  The integration tests check all of this against the real binary.
- **Logging.** Logs are structured JSON on stderr via `log/slog`: an access log line per request (probes at debug level),
  plus warnings for degraded cache operations. Talos uses zap. Here `slog` provides the same structure from the standard
  library, which is one dependency fewer to maintain.

### Tests

- **Arithmetic:**
  - known values, including the `uint64` overflow boundary (F(93), F(94)) and F(100);
  - the recurrence checked over 2,000 terms;
  - extending from a cached prefix;
  - a corrupt prefix.
- **Store contract.** One suite, run against both backends: ordering, stale and out-of-order appends,
  big terms, and concurrent writers. Unit tests run the Redis store against
  [miniredis](https://github.com/alicebob/miniredis), an in-process Redis with Lua support, so `make test` needs no
  external services. The integration tests run the same suite against a real Redis.
- **Service.** Uses fake stores that fail, hang or return corrupt data, to prove the cache can never break a response.
  It also covers concurrency and client cancellation.
- **HTTP.** Table-driven tests of every status code and the problem format. A fuzz test checks that no value of `n`
  produces anything but a valid sequence or a 400.
- **Program.** `run` takes a context instead of handling signals itself, so tests start the whole program in-process,
  serve real requests, and cancel the context to check that it shuts down cleanly.
- **Integration.** Builds the binary with the race detector, runs it on a random port and tests it over real HTTP:
  - every endpoint;
  - SIGTERM handling, including the shutdown delay;
  - two replicas sharing one Redis;
  - a Redis that is down.

## What I would do next

- **Metrics and tracing.** OpenTelemetry or Prometheus metrics:
  - request rate, latency and response size by status;
  - cache hits, misses and errors;
  - singleflight sharing.
  
  Then alerts on the error rate and on cache degradation.
- **Rate limiting.** Large `n` is cheap to serve once cached, but the responses are big.
  A per-client limit, at the ingress or in the service, would protect the bandwidth.
- **Packaging.** A Helm chart or Kustomize overlays per environment; a Redis deployment for shared caching;
  a PodDisruptionBudget; a HorizontalPodAutoscaler; image signing and an SBOM in CI.
- **Testing on Talos.** Run the manifests on a local Talos cluster (`talosctl cluster create`) in CI,
  as an end-to-end check of the deployment itself.
- **Compression.** Responses are mostly digits and compress about 2:1 with gzip.
  Supporting `Accept-Encoding` would halve the bandwidth for large `n`.
