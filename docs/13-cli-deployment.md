# CLI & Deployment

Forest ships a single pure-Go CLI (`cmd/forest`) for scaffolding applications, live reloading during development, inspecting routes, running tests, and generating NestJS-style feature resources, alongside a lean multi-stage Docker build and graceful shutdown lifecycle.

---

## 1. Installing the `forest` CLI

```bash
# Install directly from source
go install github.com/nuulabhq/goforest/cmd/forest@latest

# Or build locally from the repo via Make (stamps version & commit into bin/forest)
make cli
./bin/forest version
```

---

## 2. CLI Command Reference

| Command | Description | Key Flags |
| --- | --- | --- |
| `forest new <name>` | Scaffold a complete modular Forest app (`go.mod`, `.env.example`, `main.go`, `modules/greeting/`) | `--module <path>` |
| `forest dev` | Pure-Go live reload watcher & auto-rebuild server (zero Node/Air dependencies) | `--target .`, `--watch .`, `--interval 400ms`, `--ext .go,.html,.yaml,.yml,.json,.env` |
| `forest routes` | AST-scan Go controllers and print a formatted HTTP route table (`METHOD`, `PATH`, `SOURCE:LINE`) | `-d, --dir .` |
| `forest test [pkgs...]` | Run unit and E2E test suites (wraps `go test`) | `--race` (default `true`), `-v, --verbose`, `--e2e` (filters `-run E2E`) |
| `forest info` | Print Forest version, Go runtime (`GOOS`/`GOARCH`), `go.mod` module path, and working dir | — |
| `forest g <kind> <name>` | Generate typed NestJS/Laravel-style resources (alias for `forest generate`) | `-d, --dir modules` |
| `forest mcp new <dir>` | Scaffold a standalone typed MCP server project | `--name <module>` |
| `forest version` | Print Forest semantic version, release, and Go version | — |

### Scaffolding & Live Reload

```bash
forest new timber-api --module github.com/acme/timber-api
cd timber-api
go mod tidy

# Run with pure-Go live reload (rebuilds and gracefully restarts on file edits)
forest dev

# Inspect all discovered controller routes
forest routes

# Run only E2E tests with race detector enabled
forest test --e2e -v
```

`forest dev` computes a SHA-256 tree fingerprint over watched extensions, sends `SIGINT` to the previous child process (waiting up to 2s before force-kill), rebuilds a temporary binary, and restarts automatically.

### All 10 Code Generators (`forest g <kind> <name>`)

| Kind | Aliases | Generated File(s) under `modules/<pkg>/` |
| --- | --- | --- |
| `module` | `mod` | `<pkg>_service.go`, `<pkg>_controller.go`, `<pkg>_module.go` |
| `controller` | `co` | `<pkg>_controller.go` (typed `forest.HandleNoBody` + `Prefix()`) |
| `service` | `s` | `<pkg>_service.go` (injectable constructor) |
| `entity` | `model` | `<pkg>_entity.go` (`orm.SoftDeleteModel`, Drizzle-style `Col[T]` handles, `orm.ForFeature[T]()`) |
| `resolver` | `gql` | `<pkg>_resolver.go` (code-first `graphql.Query` + `graphql.Mutation`) |
| `microservice` | `ms`, `rpc` | `<pkg>_microservice.go` (`microservice.Handle` RPC + `microservice.OnEvent` wildcard listener) |
| `guard` | `gu` | `<pkg>_guard.go` (`CanActivate(*forest.Ctx) (bool, error)`) |
| `interceptor` | `in` | `<pkg>_interceptor.go` (`Intercept(*forest.Ctx, forest.HandlerFunc) error`) |
| `job` | — | `<pkg>_job.go` (typed payload, `queue.NewJob`, handler) |
| `workflow` | `wf` | `<pkg>_workflow.go` (durable `workflow.New(...).Step(...).Build()`) |

```bash
forest g module users
forest g entity product
forest g resolver catalog
forest g microservice billing
forest g guard tenant
forest g interceptor timing
forest g job send-email
forest g workflow onboarding
```

---

## 3. Graceful Shutdown (`Listen` & `Close`)

`app.Listen(addr)` initializes DI providers, runs `OnModuleInit` and `OnAppBootstrap` hooks in topological dependency order, starts serving HTTP, and blocks until `SIGINT` or `SIGTERM` arrives. On shutdown signal, it automatically invokes `app.Close(ctx)`:

1. Runs `BeforeShutdown` hooks across modules.
2. Gracefully drains in-flight HTTP requests up to `WithShutdownTimeout(...)`.
3. Invokes `OnModuleDestroy` hooks in **reverse** dependency order (flushing async events, stopping schedulers/queues, closing DB pools).

```go
app := forest.New(modules,
	forest.WithName("timber-api"),
	forest.WithReadTimeout(10*time.Second),
	forest.WithShutdownTimeout(15*time.Second),
)

if err := app.Listen(":8080"); err != nil {
	log.Fatal(err)
}
```

When embedding Forest inside a custom server or test harness, call `app.Bootstrap(ctx)` before serving and `defer app.Close(ctx)` on exit.

---

## 4. Multi-Stage Docker Build & `.dockerignore`

Forest builds static `CGO_ENABLED=0` binaries onto `gcr.io/distroless/static-debian12:nonroot`. Crucially, the root `go.mod` stays completely free of example-only dependencies (like SQLite), and `.dockerignore` keeps `examples/`, `docs/`, `reference/`, and `*_test.go` out of the Docker build context and final image.

### Root `Dockerfile`

```dockerfile
# syntax=docker/dockerfile:1
FROM golang:1.26-alpine AS builder

ARG VERSION=v0.1.0
ARG COMMIT=unknown

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w -X github.com/nuulabhq/goforest/version.Version=${VERSION} -X github.com/nuulabhq/goforest/version.Commit=${COMMIT}" \
    -o /out/forest ./cmd/forest

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/forest /usr/local/bin/forest
ENTRYPOINT ["/usr/local/bin/forest"]
```

### `.dockerignore`

```text
.git/
.github/
.forest/
examples/
reference/
docs/
assets/
bin/
dist/
*_test.go
*.md
*.log
.env
.env.*
.DS_Store
```

Build a production image with version metadata stamped at compile time:

```bash
docker build \
  --build-arg VERSION=v0.1.0 \
  --build-arg COMMIT=$(git rev-parse --short HEAD) \
  -t forest-app:v0.1.0 .
```

---

## 5. `Makefile` Targets & Release Versioning (`v0.1.0`)

The repository `Makefile` standardizes common build, test, benchmark, CLI, and documentation workflows:

| Target | Command | Purpose |
| --- | --- | --- |
| `make build` | `go build ./...` | Compile all core framework packages (excludes `examples/`) |
| `make test` | `go test -race ./...` | Run full framework test suite with race detector |
| `make test-examples` | `cd examples && go test -race ./...` | Run all 23 example E2E suites with race detector |
| `make bench` | `cd examples && go test -run=^$ -bench=. -benchmem -benchtime=1s ./timberdesk/... ./timberops/...` | Run flagship performance benchmarks |
| `make cli` | `CGO_ENABLED=0 go build -trimpath -ldflags "..." -o bin/forest ./cmd/forest` | Build stripped static `forest` binary |
| `make docs-serve` | `python3 -m http.server 4173` | Serve the zero-framework docs viewer at `http://localhost:4173/docs/` |
| `make clean` | `rm -rf bin/ dist/` | Remove local build artifacts |

### Release Versioning (`version/`)

Package `github.com/nuulabhq/goforest/version` defines `const Release = "0.1.0"` and exposes `version.String()` and `version.Get()` (which reads `-ldflags` overrides `version.Version` / `version.Commit` as well as Go `runtime/debug.ReadBuildInfo()` VCS stamps).

Tagging a release:

```bash
git tag -a v0.1.0 -m "Forest v0.1.0"
git push origin v0.1.0
```

---

**Previous**: [Observability & Benchmarks](12-observability-benchmarks.md) · **Next**: [23 Real-World Example Apps](14-examples.md)
