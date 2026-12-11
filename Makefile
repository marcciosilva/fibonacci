# The Makefile is the single entrypoint for development, CI and releases.
# Run `make help` for the list of targets.

# bash with pipefail, so a failing command piped into another still fails the target.
SHELL := bash
.SHELLFLAGS := -o pipefail -c

IMAGE ?= fibonacci
TAG ?= dev
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

GOLANGCI_LINT_VERSION ?= v2.15.0
REDIS_IMAGE ?= redis:8-alpine
REDIS_CONTAINER ?= fibonacci-redis
REDIS_PORT ?= 6379
TEST_REDIS_CONTAINER ?= fibonacci-test-redis
TEST_REDIS_PORT ?= 16379

# Every package with code must keep at least this statement coverage.
COVERAGE_MIN ?= 80

ARTIFACTS := _out
GO_FLAGS := -trimpath -ldflags "-s -w -X main.version=$(VERSION)"

# The linter version is pinned here and run with `go run`, so everyone (and CI)
# uses the same version, built with the project's Go toolchain, without
# installing anything globally or adding it to go.mod.
#
# `go run pkg@version` ignores go.mod, so with an older Go installed it would
# build the linter with the oldest toolchain the linter accepts, which then
# refuses to load this module. If the installed Go (GOTOOLCHAIN=local, since in
# this directory `go` would report the toolchain it switches to) is older than
# the project's toolchain, GOTOOLCHAIN pins the project's toolchain:
# go.mod's toolchain line if it has one, else its go line (a "go 1.N" line
# means release 1.N.0).
# It is read from go.mod rather than from `go env`, which can fail or print a
# devel version string, and it is evaluated only when a lint target runs.
GO_TOOLCHAIN = $(shell awk '$$1 == "toolchain" { t = $$2 } $$1 == "go" { g = "go" $$2 (split($$2, v, ".") == 2 ? ".0" : "") } END { print (t ? t : g) }' go.mod)
GO_LOCAL = $(firstword $(filter go1.%,$(shell GOTOOLCHAIN=local go env GOVERSION)))
GO_OLDEST = $(shell printf '%s\n' $(GO_TOOLCHAIN) $(GO_LOCAL) | sort -V | head -n 1)
GOLANGCI_LINT = $(if $(filter $(GO_TOOLCHAIN),$(GO_OLDEST)),,GOTOOLCHAIN=$(GO_TOOLCHAIN)+auto) go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

.DEFAULT_GOAL := help

.PHONY: help
help: ## Show this help.
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

##@ Development

.PHONY: build
build: ## Build the binary into _out/.
	CGO_ENABLED=0 go build $(GO_FLAGS) -o $(ARTIFACTS)/fibonacci ./cmd/fibonacci

.PHONY: run
run: ## Run locally with the in-memory cache (Ctrl-C to stop).
	go run ./cmd/fibonacci -log-format text

.PHONY: run-redis
run-redis: ## Run locally with a Redis cache started in Docker.
	@docker start $(REDIS_CONTAINER) >/dev/null 2>&1 || \
		docker run -d --name $(REDIS_CONTAINER) -p $(REDIS_PORT):6379 $(REDIS_IMAGE) >/dev/null
	go run ./cmd/fibonacci -log-format text -store redis -redis-addr localhost:$(REDIS_PORT)

.PHONY: redis-stop
redis-stop: ## Stop and remove the Redis container started by run-redis.
	-docker rm -f $(REDIS_CONTAINER)

##@ Testing

.PHONY: test
test: ## Run unit tests with the race detector; fail if any package is under COVERAGE_MIN% coverage.
	@mkdir -p $(ARTIFACTS)
	go test -race -shuffle=on -coverprofile=$(ARTIFACTS)/coverage.out ./... | tee $(ARTIFACTS)/test.out
	@awk -v min=$(COVERAGE_MIN) ' \
		match($$0, /coverage: [0-9.]+%/) { \
			pct = substr($$0, RSTART + 10, RLENGTH - 11) + 0; \
			pkg = ($$1 == "ok") ? $$2 : $$1; \
			if (pct < min) { printf "coverage of %s is %.1f%%, below the %d%% minimum\n", pkg, pct, min; low = 1 } \
		} \
		END { exit low }' $(ARTIFACTS)/test.out

.PHONY: test-integration
test-integration: ## Run integration tests against the real binary and a Redis container.
	@docker rm -f $(TEST_REDIS_CONTAINER) >/dev/null 2>&1 || true
	docker run -d --rm --name $(TEST_REDIS_CONTAINER) -p $(TEST_REDIS_PORT):6379 $(REDIS_IMAGE) >/dev/null
	FIB_TEST_REDIS_ADDR=localhost:$(TEST_REDIS_PORT) go test -tags integration -race -count=1 \
		./test/... ./internal/store/redis/...; \
		status=$$?; docker rm -f $(TEST_REDIS_CONTAINER) >/dev/null; exit $$status

.PHONY: fuzz
fuzz: ## Fuzz the HTTP endpoint for FUZZTIME (default 30s).
	go test ./internal/server -run '^$$' -fuzz FuzzFibonacci -fuzztime $(or $(FUZZTIME),30s)

.PHONY: bench
bench: ## Run benchmarks.
	go test -run '^$$' -bench . -benchmem ./...

##@ Code quality

.PHONY: lint
lint: ## Run golangci-lint.
	$(GOLANGCI_LINT) run

.PHONY: fmt
fmt: ## Format code (gofumpt, gci) and tidy go.mod.
	go mod tidy
	$(GOLANGCI_LINT) fmt

##@ Packaging and deployment

.PHONY: docker-build
docker-build: ## Build the container image.
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):$(TAG) .

.PHONY: docker-run
docker-run: docker-build ## Run the container image on port 8080.
	docker run --rm -p 8080:8080 $(IMAGE):$(TAG)

.PHONY: k8s-deploy
k8s-deploy: ## Apply the Kubernetes manifests to the current kubectl context.
	kubectl apply -f deploy/kubernetes/

.PHONY: clean
clean: ## Remove build artifacts.
	rm -rf $(ARTIFACTS)
