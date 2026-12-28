VERSION ?= v0.9.0-dev
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/nuulabhq/goforest/version.Version=$(VERSION) -X github.com/nuulabhq/goforest/version.Commit=$(COMMIT)

.PHONY: build test test-examples verify-fast-paths bench cli release-preview docs-dev docs-build docs-serve clean

build:
	go build ./...

test:
	go list -mod=readonly -m all > /dev/null
	go test -race ./...

test-examples:
	cd examples && go test -race ./...

# Compare optimized implementations to their reference behavior. The normal
# test suite also replays all seeds, including previously minimized failures.
FUZZTIME ?= 10s
verify-fast-paths:
	go test -run '^$$' -fuzz '^FuzzCompressedRouteParity$$' -fuzztime=$(FUZZTIME) .
	go test -run '^$$' -fuzz '^FuzzParse$$' -fuzztime=$(FUZZTIME) ./fastengine
	go test -run '^$$' -fuzz '^FuzzResponsePartitions$$' -fuzztime=$(FUZZTIME) ./fastengine
	go test -run '^$$' -fuzz '^FuzzDecode$$' -fuzztime=$(FUZZTIME) ./internal/fastjson

bench:
	cd examples && go test -run=^$$ -bench=. -benchmem -benchtime=1s ./timberdesk/... ./timberops/...

cli:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/forest ./cmd/forest

release-preview:
	bash .github/release-preview.sh

docs-dev:
	cd docs && pnpm dev

docs-build:
	cd docs && NUXT_TELEMETRY_DISABLED=1 pnpm build

docs-serve:
	cd docs && pnpm preview

clean:
	rm -rf bin/ dist/
