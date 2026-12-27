VERSION ?= v0.8.0-dev
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/nuulabhq/goforest/version.Version=$(VERSION) -X github.com/nuulabhq/goforest/version.Commit=$(COMMIT)

.PHONY: build test test-examples bench cli release-preview docs-dev docs-build docs-serve clean

build:
	go build ./...

test:
	go list -mod=readonly -m all > /dev/null
	go test -race ./...

test-examples:
	cd examples && go test -race ./...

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
