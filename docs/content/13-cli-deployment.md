# CLI & Deployment

Use [the project wizard](#start-with-the-project-wizard) or [script the same setup](#scaffolding-amp-live-reload). Then [generate a feature](/docs/cli-deployment/generate-a-feature), [run application commands](/docs/cli-deployment/application-commands) or [deploy your service](/docs/cli-deployment/deploy-a-service).

[Connect Codex, Claude Code or Cursor](/docs/cli-deployment/editor-mcp) and [choose the CLI permissions for your coding assistant](/docs/cli-deployment/agent-cli). For releases, [deploy to Railway, Render or Better Stack Cloud](/docs/cli-deployment/cloud-deployments) from the terminal or after a push to GitHub.

With the v0.9.0 CLI, [find the code for one change](/docs/cli-deployment/task-context), [diagnose an app before starting it](/docs/cli-deployment/doctor), [look up a signature and working example for the installed version](/docs/cli-deployment/api-lookup) or [measure an agent on eight Forest tasks and five cross-framework tasks](/docs/cli-deployment/coding-benchmark).

## Build an application from a schema

Forest v0.7.0 introduced Blueprint. [Draft a plan](/docs/cli-deployment/blueprints) or [inspect an existing database](/docs/cli-deployment/schema-inspection). Choose which fields and roles can use [REST and GraphQL](/docs/cli-deployment/generated-apis), then [run the generated app and customize its hooks](/docs/cli-deployment/generated-apps). To let an editor agent reuse the same plan and verify changes, [connect the Blueprint MCP tools](/docs/cli-deployment/blueprint-agents).

Continue to [Client SDKs](/docs/sdks) to generate a web or native client, sign in a user and load related records. For a deployment with multiple servers, [share sessions through Redis or SQL](/docs/sdks/shared-sessions).

---

## 1. Installing the `forest` CLI

Install the release that matches your target application. Forest v0.9.0 includes the wizard, automatic module registration and the application console.

```bash
go install github.com/nuulabhq/goforest/cmd/forest@v0.9.0
command -v forest
forest new --help
```

Look for `new [name]` and the `--database` flag. Run `forest version` to confirm the installed release. If the binary is missing from your `PATH`, check [the installation steps](/docs/getting-started#installation).

The v0.9.0 CLI pins Forest v0.9.0 in new projects. Installing the CLI leaves existing applications unchanged. If your project came from the v0.5.0 generator, check for its old v0.1.0 dependency and [review the upgrade steps](/docs/upgrading) before changing it.

### Start with the project wizard

Run `forest new` from the parent directory for your project. To try the wizard without replacing an installed CLI, start in the Forest checkout and run these commands in a POSIX shell. The `PATH` change lasts for that shell session.

```bash
make cli
export PATH="$PWD/bin:$PATH"
cd ..
forest new
```

Press **Enter** to accept a default in brackets. These answers create a local SQLite API and a paginated list of trails. See [starter options](/docs/cli-deployment/starter-options) for the files and setup steps for other combinations.

| Question | Answer for this project | Equivalent flag or argument |
| --- | --- | --- |
| Which starter? | `1` or `api` for HTTP. Choose `2` or `mcp` for a tool server. | `--starter api` |
| Project name? | `timber-api` in a new directory | `timber-api` as the positional name |
| Go module path? | `example.com/timber-api`. Defaults to the project name. | `--module example.com/timber-api` |
| Default HTTP port? | `9090`. Defaults to `8080`, with `PORT` overriding it at runtime. | `--port 9090` |
| Database? | `sqlite`. Other choices are `none` (default), `postgres` or `mysql`. | `--database sqlite` |
| Query layer? | `forest` (default) or `sql` for `database/sql`. Appears only with a database. | `--orm forest` |
| Authentication? | `none` (default). Choose `jwt` or `api-key` to protect `/api/me`. | `--auth none` |
| Frontend? | `none` (default), `html`, `vue`, `react` or [`noxid`](/docs/cli-deployment/starter-options#build-a-noxid-app). | `--frontend none` |
| Include Docker and Compose? | `n` (default) | Add `--docker` for yes. |
| Create this project? | Review the summary and press **Enter** for yes or answer `n` to cancel. | A positional name skips all prompts. |

You can answer some questions in advance. For example, `forest new --starter api --database sqlite` still asks for the project name and remaining choices. The wizard requires a new directory and writes nothing before confirmation.

From the parent directory, run the following for the SQLite answers above. Keep the database in this project so the sample seeder touches only your local data.

```bash
cd timber-api
go mod tidy
export DATABASE_URL="$PWD/forest.db"
forest migrate status
forest migrate
forest seed
go test ./...
go run .
```

In a second terminal, request the second page. If you set `PORT`, use its value in the URL.

```bash
curl -fsS 'http://localhost:9090/api/trails?page=2&per_page=2'
```

Expect the third trail, `Pine Ridge`, and a total of three records. Open the [API explorer](http://localhost:9090/docs) or [inspect the migration and the response fields](/docs/cli-deployment/database-commands).

For a [standalone MCP server](/docs/ai-workflows-mcp/mcp-server), choose `mcp`. The wizard skips the HTTP questions. The scripted equivalent is `forest new weather-mcp --starter mcp --module example.org/weather-mcp`. Enter the new directory, run `go mod tidy` and `go test ./...`, then run `go run .` to serve the example tools over standard input and output.

### What the API starter includes

With the default choices the HTTP application starts without a database. It includes a greeting route, OpenAPI, health checks, events, cache, tracing, metrics, queues and workflows. The [project layout](/docs/getting-started/project-layout) shows where to change the handler, tests and console.

| Next task | Where to start |
| --- | --- |
| Add a feature | Run `forest g module permits` and [check the registration](/docs/cli-deployment/generate-a-feature) in `main.go`. |
| Add a terminal command | Run `forest g command report`, then `forest commands report --name Cedar`. [Customize the command](/docs/cli-deployment/application-commands) in `command_report_cmd.go`. |
| Return a page of records | Start with a database and compare [numbered pages and cursors](/docs/orm-data/pagination). |
| Protect a route | Choose authentication during setup. The greeting remains public. Use the private `.env` credentials to [test the protected endpoint](/docs/cli-deployment/starter-options). |
| Add a web interface | Choose `html` for an embedded page or use `--verify` to build a [Vue, React or Noxid frontend](/docs/cli-deployment/starter-options#select-the-frontend) before starting Go. |

---

## 2. CLI Command Reference

These commands describe Forest v0.9.0. Use `forest help` to see which commands your installed binary supports.

| Command | What it does | Key options |
| --- | --- | --- |
| `forest new` | [Choose a starter interactively](#start-with-the-project-wizard). Supplied flags skip their questions. | `--starter`, `--module` |
| `forest new <name>` | Generate an HTTP API or MCP server without prompts. Use a new or empty directory. | `--starter`, `--module` and [HTTP options](/docs/cli-deployment/starter-options) |
| `forest g <kind> <name>` | Generate source files. Alias for `forest generate`. | `-d, --dir modules`, `--no-register` for modules |
| [`forest discover`](/docs/cli-deployment/task-context) | Identify the nearest Go module or preview a resource. | `--resource Order`, `--json` |
| [`forest context`](/docs/cli-deployment/task-context) | Find relevant code and tests. | `--task`, `--brief`, `--scope` |
| [`forest plan`](/docs/cli-deployment/blueprints) | Draft a relational application from a description or model declarations. | `--orm-context`, `--dry-run`, `--dialect` |
| [`forest schema`](/docs/cli-deployment/schema-inspection) | Inspect a database catalog or check a saved plan. | `pull`, `diff`, `lint`, `visualize` |
| [`forest build`](/docs/cli-deployment/generated-apps) | Generate a Go application and SQL migrations from a reviewed blueprint. | `--dry-run`, `--include`, `--verify` |
| [`forest generate sdk`](/docs/sdks) | Generate TypeScript, Swift, Kotlin or Dart clients. | `--target`, `--all`, `--dry-run` |
| [`forest sdk`](/docs/sdks/universal-sdk#inspect-and-synchronize-clients) | Inspect the public contract and check generated clients for drift. | `inspect`, `diff`, `validate`, `sync` |
| [`forest plugin`](/docs/batteries-ecosystem/plugins) | Create, scan, test, publish and manage versioned Forest plugins. | `new`, `scan`, `test`, `publish`, `add`, `update`, `remove`, `doctor` |
| [`forest package scan [dir]`](/docs/batteries-ecosystem/plugin-security) | Inspect local Go or JavaScript package source without running it. | `--strict`, `--sha256`, `--advisories`, `--json` |
| `forest dev` | Rebuild and restart a Go application on file changes. | `--target .`, `--watch .`, `--interval 400ms`, `--ext .go,.html,.yaml,.yml,.json,.env` |
| `forest routes` | Scan literal Go route declarations and display method, path and source line. | `-d, --dir .` |
| `forest test [pkgs...]` | Run `go test` with race detection by default. | `--race=false`, `-v`, `--e2e` for `-run E2E` |
| `forest mcp new <dir>` | Create a standalone typed MCP tool server. | `--name weather-mcp` |
| [`forest mcp serve`](/docs/cli-deployment/agent-cli) | Expose project tools over stdio. | `--root`, `--profile`, `--read-only`, `--allow-run`, `--allow-database`, `--allow-deploy` |
| [`forest deploy <provider>`](/docs/cli-deployment/cloud-deployments) | Preview or submit a pushed commit or published image. | `--service`, `--revision`, `--apply`, `--wait`, `--json` |
| [`forest deploy status <provider>`](/docs/cli-deployment/cloud-deployments#follow-a-deployment-without-resubmitting) | Track an existing rollout. | `--id`, `--wait`, `--timeout` |
| [`forest deploy init <provider>`](/docs/cli-deployment/cloud-deployments#deploy-automatically-on-push) | Create a GitHub Actions workflow for a branch. | `--branch`, `--print` |
| `forest info` | Show the Forest version, Go runtime, local module and working directory. | — |
| `forest version` | Print the build version, release and Go version. | — |
| `forest completion <shell>` | Print a shell completion script. | `bash`, `zsh`, `fish`, `powershell` |

**Project commands** run your own application. Start in the root of an HTTP project generated by the current CLI and run `go mod tidy` first. Forest builds a temporary executable and forwards the arguments to it. For example, `forest commands greet --name Cedar` and `go run . commands greet --name Cedar` both print `Hello, Cedar!`.

| Command | What to expect |
| --- | --- |
| `forest commands` | List registered [application commands](/docs/cli-deployment/application-commands). Use `forest commands <name> --help` for one command's flags. |
| `forest queue work --once` | Process a sample job in memory when `FOREST_REDIS_ADDR` is unset. For `forest queue push --name Cedar` and continuous `forest queue work`, set the same Redis address in both terminals. |
| `forest schedule run --once` | Run `greet` immediately. Use `forest schedule run --command greet --every 1m -- --name Cedar` to repeat it with arguments. |
| `forest migrate status` | Inspect a [database starter](/docs/cli-deployment/database-commands). Run `forest migrate dry-run` to see pending SQL, then `forest migrate` to apply it. |
| `forest seed` | Insert or update the three sample trails in a development database. |
| `forest rollback 1` | Undo the last migration. Rolling back the initial migration drops the trails table and its data. |

### Scaffolding & Live Reload

For scripts and CI, supply the project name to skip the prompts. Choose a new directory. The service uses port 8080 by default.

```bash
forest new ranger-api --module github.com/acme/ranger-api
cd ranger-api
go mod tidy
forest routes
forest test -v
forest dev
```

In a second terminal, run `curl http://localhost:8080/api/greetings/Cedar`. Edit the greeting in `modules/greeting/greeting.go`, save and repeat the request. The watcher stops the previous process, rebuilds and starts the new binary. [Debug routes, reloads and test selection](/docs/cli-deployment/development) explains what the scanner and watcher can miss.

To reproduce the SQLite wizard example in a script, start from a fresh parent directory.

```bash
forest new timber-api --module example.com/timber-api \
  --port 9090 --database sqlite --orm forest
```

Follow the [migration and seed steps](#start-with-the-project-wizard) before calling `/api/trails`.

<span id="all-10-code-generators-forest-g-ltkindgt-ltnamegt" class="legacy-anchor"></span>

<span id="all-11-code-generators-forest-g-ltkindgt-ltnamegt" class="legacy-anchor"></span>

### All 12 Code Generators (`forest g <kind> <name>`)

The current CLI refuses to replace existing resource files. Most generators write under `modules/<pkg>/` by default. The command generator writes in the application root. The module and resource generators also edit `main.go` when they can identify one inline module list. Use `--no-register` to leave the bootstrap code unchanged.

| Kind | Aliases | Generated files |
| --- | --- | --- |
| `module` | `mod` | [Reuse a compatible service](/docs/cli-deployment/generate-a-feature#reuse-an-existing-service) or create `<pkg>_service.go`, generate `<pkg>_controller.go` and `<pkg>_module.go`, then register in `main.go` |
| [`resource`](/docs/cli-deployment/resource-generation) | — | `<pkg>_resource.go` with CRUD routes and an in-memory store. Add `--tenant --pagination --validation --tests` to protect the collection and generate HTTP tests. Requires Forest v0.6.0 or later. |
| `command` | — | `command_<name>_cmd.go` registers a [console command](/docs/cli-deployment/application-commands) at startup. |
| `controller` | `co` | Creates `<pkg>_controller.go` and adds `<pkg>_service.go` if the matching service is missing. Use `module` to include registration. |
| `service` | `s` | `<pkg>_service.go` (injectable constructor) |
| `entity` | `model` | `<pkg>_entity.go` (`orm.SoftDeleteModel`, Drizzle-style `Col[T]` handles, `orm.ForFeature[T]()`) |
| `resolver` | `gql` | `<pkg>_resolver.go` (code-first `graphql.Query` + `graphql.Mutation`) |
| `microservice` | `ms`, `rpc` | `<pkg>_microservice.go` (`microservice.Handle` RPC + `microservice.OnEvent` wildcard listener) |
| `guard` | `gu` | `<pkg>_guard.go` (`CanActivate(*forest.Ctx) (bool, error)`) |
| `interceptor` | `in` | `<pkg>_interceptor.go` (`Intercept(*forest.Ctx, forest.HandlerFunc) error`) |
| `job` | — | `<pkg>_job.go` (typed payload, `queue.NewJob`, handler) |
| `workflow` | `wf` | `<pkg>_workflow.go` (durable `workflow.New(...).Step(...).Then().Build()`) |

The v0.5.0 workflow template used an older step signature. For an existing generated file, change the step to return `(any, error)`, return `nil, nil` on success and call `.Then()` before `.Build()`.

```bash
forest g module users
forest g command report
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

The repository image runs the Forest CLI. For an application image, choose [`--docker` during setup](/docs/cli-deployment/starter-options) to generate a dedicated Dockerfile and Compose file or [build and deploy your service binary](/docs/cli-deployment/deploy-a-service).

The v0.9.0 CLI image supports Linux on AMD64 and ARM64. Run a version check without installing Go on the host.

```bash
docker run --rm ghcr.io/nuulabhq/goforest:v0.9.0 version
```

Expect `Forest v0.9.0` in the output. If the registry requires authentication, sign in with a GitHub account that has package access or download the [multi-platform OCI archive](https://github.com/nuulabhq/goforest/releases/download/v0.9.0/goforest_v0.9.0_linux.oci.tar) from the [release](https://github.com/nuulabhq/goforest/releases/tag/v0.9.0). Use an OCI-compatible importer for the archive. The image contains the CLI and its runtime files. For commands that run Go builds or tests, install the CLI in an environment with Go.

### Root `Dockerfile`

To build the CLI yourself, start at the root of the [v0.9.0 source](https://github.com/nuulabhq/goforest/tree/v0.9.0). The [Dockerfile](https://github.com/nuulabhq/goforest/blob/v0.9.0/Dockerfile) compiles a static binary and copies it into a non-root runtime image.

```bash
docker build \
  --build-arg VERSION=v0.9.0 \
  --build-arg COMMIT=$(git rev-parse --short HEAD) \
  -t forest-cli:v0.9.0 .
docker run --rm forest-cli:v0.9.0 version
```

### `.dockerignore`

The [repository exclusions](https://github.com/nuulabhq/goforest/blob/v0.9.0/.dockerignore) keep documentation, example projects and local build output out of the CLI build context. Review the exclusions for your own project before sending a build context to a remote builder. Keep credentials, local databases and environment files out of the image.

---

## 5. `Makefile` Targets & Release Versioning

The repository `Makefile` standardizes common build, test, benchmark, CLI, and documentation workflows:

| Target | Command | Purpose |
| --- | --- | --- |
| `make build` | `go build ./...` | Compile all core framework packages (excludes `examples/`) |
| `make test` | `go test -race ./...` | Run full framework test suite with race detector |
| `make test-examples` | `cd examples && go test -race ./...` | Run all example tests with the race detector |
| `make bench` | `cd examples && go test -run=^$ -bench=. -benchmem -benchtime=1s ./timberdesk/... ./timberops/...` | Run flagship performance benchmarks |
| `make cli` | `CGO_ENABLED=0 go build -trimpath -ldflags "..." -o bin/forest ./cmd/forest` | Build stripped static `forest` binary |
| `make docs-dev` | `cd docs && pnpm dev` | Start the Nuxt development server at `http://localhost:4500/docs/` |
| `make docs-build` | `cd docs && NUXT_TELEMETRY_DISABLED=1 pnpm build` | Build the docs and prerender the guides |
| `make docs-serve` | `cd docs && pnpm preview` | Preview the build at `http://localhost:4500/docs/` after stopping the development server |
| `make clean` | `rm -rf bin/ dist/` | Remove local build artifacts |

### Release Versioning (`version/`)

The `version` package declares the source version in `version.Release` (currently `"0.9.0"`). Use `version.String()` for display or `version.Get()` for build metadata, including the version and commit injected by the Makefile.

Check which release your service uses before upgrading.

```bash
go list -m github.com/nuulabhq/goforest
```

Choose the matching [reference version](/versions) or follow the [upgrade guide](/docs/upgrading).
