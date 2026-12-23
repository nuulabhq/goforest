VERSION ?= v0.1.0
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/nuulabhq/goforest/version.Version=$(VERSION) -X github.com/nuulabhq/goforest/version.Commit=$(COMMIT)

.PHONY: build test test-examples bench cli docs-serve clean

build:
	go build ./...

test:
	go test -race ./...

test-examples:
	cd examples && go test -race ./...

bench:
	cd examples && go test -run=^$$ -bench=. -benchmem -benchtime=1s ./timberdesk/... ./timberops/...

cli:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/forest ./cmd/forest

docs-serve:
	@echo "Serving Forest Docs at http://localhost:4173/docs/"
	python3 -m http.server 4173

clean:
	rm -rf bin/ dist/
