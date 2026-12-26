# Working on Forest

The root Go module is `github.com/nuulabhq/goforest`. Use Go 1.26 or later. The CLI lives under `cmd/forest`, the example applications use a separate module in `examples`, and the Nuxt site lives in `docs`. The optional `reference` directory contains separate repositories.

## Find the relevant code

- Edit a known file directly. For an unfamiliar application use `forest discover --json` from the checkout CLI or read the MCP resource `forest://discover` at the project root. A version override needs verification before copying examples.
- For a new CRUD API, [preview the generator](docs/content/cli-deployment/12-resource-generation.md). It uses in-memory storage. For existing code, use one focused lookup via `forest context --task "<change>" --brief` or `forest_context` with `brief=true`. Test the affected package first.
- For an HTTP request, follow `app.go`, `pipeline.go`, `context.go` and the target controller. For providers and lifecycle hooks, start at `module.go`.
- For a model call, follow `ai`, `core` and `gateway`. Model and tool instrumentation feeds `trace`. The optional `aitrace` and `trajectdb` packages export metadata. Use `eval` for output and trajectory checks.
- Application MCP servers use `mcp`. The development server and its permission flags live in `cmd/forest/mcp_serve.go`. Keep protocol output on stdout and diagnostics on stderr.
- Read the relevant test files and local guides under `docs/content`. Check the current Go signatures with `go doc`. The checkout may contain APIs newer than the release in `version/version.go`.

## Test a change

- Format edited Go files with `gofmt`. Run focused tests first, then `go test -race ./...` from the root. For changes used by the example apps, also run `(cd examples && go test -race ./...)`.
- Build the local CLI with `make cli`. Use `./bin/forest context --json` to inspect a Go module. Run generators in a disposable application, starting with `--dry-run`.
- Run `./bin/forest doctor --json` for static checks. Compare `./bin/forest api forest.New --version checkout` with the application's declared version before recommending an API. See [the coding benchmark](docs/agent-benchmark.md) for repeatable agent tasks.
- For an AI regression use `ai.NewFakeModel`, a local tool and `trace.NewMemoryStore`. The working CLI example is `./bin/forest traces demo`. Only `--publish` sends the example to TrajectDB. Keep secrets, real prompts and tool results out of fixtures.
- For documentation or template changes follow [the docs checks](docs/README.md). Rebuild CLI playground fixtures when a starter changes. The project uses pnpm in `docs`.
- Report what was tested and identify any opt-in integrations that were unavailable. Use disposable instances for tests that write data.
