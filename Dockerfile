# syntax=docker/dockerfile:1

# Build on the host's native platform and cross-compile for the target one,
# which is much faster than emulating the target when building multi-arch images.
FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine AS build

WORKDIR /src

# Download modules in their own layer, so code changes don't invalidate it.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev

# A static, reproducible binary: no cgo (so it runs on scratch), no local paths
# embedded (-trimpath), no debug info (-s -w).
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/fibonacci ./cmd/fibonacci

# The final image contains the binary and nothing else: no shell, no package
# manager, nothing to patch and very little to exploit. The service makes no
# outbound TLS connections, so it does not need CA certificates.
FROM scratch

COPY --from=build /out/fibonacci /fibonacci

# 65532 is the conventional "nonroot" user (as in distroless images).
USER 65532:65532

EXPOSE 8080

ENTRYPOINT ["/fibonacci"]
