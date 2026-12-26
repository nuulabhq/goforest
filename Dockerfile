# syntax=docker/dockerfile:1

# Multi-stage, pure-Go (CGO_ENABLED=0) build for the Forest CLI binary.
# examples/, docs/, reference/, and *_test.go are excluded via .dockerignore.
FROM golang:1.26-alpine AS builder

ARG VERSION=v0.7.0-dev
ARG COMMIT=unknown

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w -X github.com/nuulabhq/goforest/version.Version=${VERSION} -X github.com/nuulabhq/goforest/version.Commit=${COMMIT}" \
    -o /out/forest ./cmd/forest

FROM gcr.io/distroless/static-debian12:nonroot AS runtime
ENTRYPOINT ["/usr/local/bin/forest"]

# Release builds use the checksummed CLI downloads as their build context.
FROM runtime AS packaged
ARG TARGETARCH
COPY --chmod=0555 forest_linux_${TARGETARCH} /usr/local/bin/forest

# A normal docker build still compiles the CLI from the local checkout.
FROM runtime AS source
COPY --from=builder /out/forest /usr/local/bin/forest
