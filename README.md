<p align="center">
  <img alt="Forest, a Go application framework" src="assets/hero.png" width="100%">
</p>

<p align="center">
  <strong>A full-stack Go framework for building small APIs and enterprise applications, with AI built in.</strong>
</p>

<p align="center">
  <a href="docs/content/01-getting-started.md">Documentation</a> ·
  <a href="#quick-start">Quick Start</a> ·
  <a href="#architecture">Architecture</a> ·
  <a href="#modules--packages">Modules &amp; Packages</a> ·
  <a href="#cli">CLI</a> ·
  <a href="CHANGELOG.md">Changelog (v0.9.0)</a> ·
  <a href="LICENSE">MIT License</a>
</p>

---

## Quick Start

You need Go 1.26.0 or later. [Start with one handler](#one-handler) or generate the five routes below. Both paths produce a standard `http.Handler` that works with `httptest`.

Using the optional fast engine on v0.8.0? [Upgrade to v0.9.0](docs/content/19-upgrading.md#v090-http-servers-and-request-handling) for the request framing fix. Keep the default `net/http` server until you can rebuild and redeploy.

### Generate an orders API

From an empty directory, create a tested application and preview the files the CLI would change.

```bash
go install github.com/nuulabhq/goforest/cmd/forest@v0.9.0
forest new shop --module example.org/shop --starter api --verify
cd shop
forest generate resource Order --pagination --validation --tests --dry-run
```

Check for two new files and `WOULD REGISTER main.go`. To accept the preview, run the following commands from `shop`.

```bash
forest generate resource Order --pagination --validation --tests
go test ./...
go run .
```

In a second terminal run `curl -fsS http://127.0.0.1:8080/api/orders`. Expect an empty `items` array and a total of zero. The API supports create, list, read, update and delete. Data is public and in memory. Add [tenant authorization](docs/content/cli-deployment/12-resource-generation.md) and persistent storage before deploying.

### One handler

Start in a separate directory for this single-file example.

```bash
mkdir hello-forest
cd hello-forest
go mod init example.com/hello-forest
go get github.com/nuulabhq/goforest@v0.9.0
```

Save as `main.go`. The package name is `forest`.

```go
package main

import (
	"log"

	"github.com/nuulabhq/goforest"
)

func main() {
	app := forest.New(nil)
	app.Router().GET("/hello", func(c *forest.Ctx) error {
		return c.OK("Hello, Forest!")
	})
	if err := app.Listen("127.0.0.1:8080"); err != nil {
		log.Fatal(err)
	}
}
```

Run `go run .` and open [the greeting](http://127.0.0.1:8080/hello). Expect HTTP 200 and the JSON string `"Hello, Forest!"`. Press Ctrl+C to stop.

Already have an HTTP server? A Forest app implements `http.Handler`. Register an existing handler with `app.Router().GET("/books", books)` and test it with `httptest`. [Move a route from Chi, Gin, Echo or Fiber](docs/content/getting-started/04-router-migration.md).

## Why Forest?

- [Typed HTTP handlers](docs/content/03-http-controllers.md) bind input, validate structs and describe your API with OpenAPI.
- [Optional modules](docs/content/architecture-di/00-first-module.md) keep each feature’s routes and services together. Start with `forest.New(nil)` and add modules when features need to share code or manage resources. They can all ship in one binary.
- [Database tools](docs/content/04-orm-data.md), [background jobs](docs/content/09-batteries-ecosystem.md) and [AI agents](docs/content/10-ai-workflows-mcp.md) work together in the same application.

### Create and test a project

Install the Forest CLI with Go 1.26.0 or later. The generated app uses the matching library version. Run these commands from the directory where you keep your projects.

```bash
go install github.com/nuulabhq/goforest/cmd/forest@v0.9.0
forest new timber-api --module example.com/timber-api --verify
cd timber-api
go run .
```

On Windows x64, use the [PowerShell instructions](docs/content/getting-started/01-install.md#windows-x64) or download [forest.exe for Windows](https://github.com/nuulabhq/goforest/releases/download/v0.9.0/forest_v0.9.0_windows_amd64.exe) and [the SHA-256 checksums](https://github.com/nuulabhq/goforest/releases/download/v0.9.0/checksums.txt).

For a smaller service, `forest new cedar --starter minimal --verify` creates one application file and an in-process test. Forest implements `http.Handler` and accepts existing `net/http` handlers directly. See [the router example](docs/content/getting-started/01-install.md).

For the modular starter, check `/ready` and `/api/greetings/Cedar` on port 8080. Run `forest new` without a name for the interactive wizard. To add Forest to an existing module, run `go get github.com/nuulabhq/goforest@v0.9.0`. See [the install guide](docs/content/01-getting-started.md) for existing projects.

### Connect a coding agent

Use [Codex, Claude Code or Cursor](docs/content/cli-deployment/14-editor-mcp.md) to inspect a project and look up APIs over MCP. Start with a read-only connection. Check the app's selected version before copying code from the checkout.

For a known file, edit it directly. For an unfamiliar feature, use `forest context --task "orders pagination"` or the equivalent MCP lookup once, then test the affected package. The [strict JSON example](cmd/forest/internal/apiexamples/shelves/main.go) and [tenant resource generator](docs/content/cli-deployment/12-resource-generation.md) work with v0.9.0.

From a project subdirectory, `forest discover --json` identifies the nearest Go module and suggests a starting point. `forest discover --resource Order --json` also previews the actual files and registration in a compatible Forest app. MCP clients can read `forest://discover` for root project guidance. See [selective lookups](docs/content/cli-deployment/13-task-context.md) and [the measured tradeoffs](docs/agent-benchmark.md).

### Build a Modular API in Go

Run [TrailShop](examples/trailshop/main.go) from this checkout. First serve a single product route. Stop it with Ctrl+C and run the second command to add order quotes.

```bash
(cd examples && go run ./trailshop)
(cd examples && go run ./trailshop -modules)
```

Both versions serve `GET /products/mug`. The second also serves `GET /orders/quote/mug?quantity=3` using the catalog's price list. The [walkthrough](docs/content/architecture-di/00-first-module.md) shows how the two modules share prices. Run `(cd examples && go test -race ./trailshop/...)` to check that both versions honor the same product contract.

### Documentation & Real-World Examples

Start with the [first response](docs/content/01-getting-started.md), [build a tested service](docs/content/17-learn.md), [diagnose errors](docs/content/18-troubleshooting.md), [upgrade](docs/content/19-upgrading.md) or check [driver compatibility](docs/content/20-compatibility.md).

To run the Nuxt site locally, install Go 1.26+, Node 24+ and the pnpm version in [docs/package.json](docs/package.json). Use a checkout with release tags to include the archives.

```bash
(cd docs && pnpm install --frozen-lockfile)
make docs-dev
```

Open the [guides](http://localhost:4500/docs), [Go API reference](http://localhost:4500/reference), [applications](http://localhost:4500/examples), [playgrounds](http://localhost:4500/playground) or [release archive](http://localhost:4500/versions). Your own service serves its OpenAPI explorer on its own port at `/docs`. For a production preview, stop the development server, then run `make docs-build` and `make docs-serve`. See [working on the docs](docs/README.md) for tests and deployment.

- **24 Example Applications** (isolated in [`examples/go.mod`](examples/go.mod) so they stay out of root builds & container images):
  - **[`examples/trailshop`](examples/trailshop/main.go)** — One route grows into a shop with two feature modules.
  - **[`examples/starter`](examples/starter/main.go)** — Minimal modular REST API starter.
  - **[`examples/timberdesk`](examples/timberdesk/app.go)** — Multi-Tenant SaaS Helpdesk & Billing Platform (SQLite ORM, Passport, CQRS/Sagas, WSGateway, Storage, Mail, Notify, Flags, i18n, Webhooks, GraphQL, Observe).
  - **[`examples/timberops`](examples/timberops/app.go)** — Distributed AI Knowledge, Durable Workflow, TCP Microservice & MCP Platform.
  - **[`examples/01_ecommerce` – `examples/20_fleet_iot_telemetry`](docs/content/14-examples.md)** — 20 domain apps covering FinTech Ledgers, CRM, Project Trackers, Bookings, URL Shorteners, Feature Flag Planes, Webhook Relays, Realtime Chat, TCP+gRPC API Gateways, SSR CMS, Encrypted S3/Local Vaults, Event Ticketing, LMS, Healthcare RLS Clinics, AI Support Agents, RAG/MCP Hubs, Streaming ETL, OAuth2 PKCE SSO, and IoT Telemetry.
  - Run all example suites with `cd examples && go test -race ./...`

---

## Architecture

Every HTTP request travels through Forest's layered pipeline:

```
HTTP Request
  └─ Middleware      (Recover, RequestID, CORS, SecurityHeaders, RateLimit, Logger)
       └─ Guards     (JWTGuard, APIKeyGuard, RolesGuard, custom authorization)
            └─ Interceptors  (Trace, Cache, Metrics, Response shaping — before & after)
                 └─ Pipes    (DTO binding & transformation + struct-tag validation)
                      └─ Controller Handler (typed Req -> Res)
                           └─ Exception Filters (structured JSON errors / RFC-style)
```

---

## Modules & Packages

### Core Web & Application Framework
| Package | Description |
| --- | --- |
| `forest` (root) | `App`, DI `Container` (Singleton, Request, Transient), `Module`, `Router`, `Ctx`, typed `Handle[Req, Res]`, `Validate` (`pattern=` + `TrimStringsPipe`), OpenAPI 3.1 + interactive vanilla `/docs` Try-It-Out + Security Schemes, Signed & Expiring URLs (`TemporarySignedURL`/`SignedURLGuard`), API Versioning (URI/Header/MediaType/Custom, multi-version, `VersionNeutral`), Signed Cookies & `ClearCookie`, Gzip & Deflate `Compress`, Multipart `File`/`Files`/`FileFields`/`AnyFiles`/`StreamFiles` (`SniffMIME`), `StreamableFile`/`StreamNDJSON`/`StreamChunks`/`SendFile`/`Download`/`Static`, `RawBody`, `html/template` `ViewEngine` (dev hot-reload + `RenderLayout`), `SerializeInterceptor`, pluggable `HealthChecks`, SSE (`SSEEvent`, `LastEventID`, `StreamChannel`), WebSocket Gateways & Realtime Private/Presence Channels (`WSGateway`), full `Helmet`, dynamic `CORS`, `CSRF`, and multi-tier `Throttle` |
| `fastengine` | [Optional buffered HTTP/1.1 server](docs/content/http-controllers/11-http-engines.md) for bounded APIs. The default listener uses `net/http`. |
| `storage` | Unified Laravel-style multi-disk File Storage (`Disk`, `Manager`, `storage.Module`) with `MemoryDisk`, `LocalDisk`, and zero-dependency pure-Go AWS SigV4 `S3Disk` (S3 / Cloudflare R2 / MinIO + Presigned GET/PUT URLs) |
| `mail` | [Transactional email](docs/content/sdks/08-email-providers.md) with `mail.FromEnv()`, 15 HTTP APIs including Resend, Mailgun, Postmark and SES, TLS SMTP, Gmail and Microsoft 365, templates, MIME attachments, queue integration and `FakeDriver` for tests |
| `notify` | Multi-channel Notifications (`Dispatcher`, `notify.Module`) fanning out concurrently across `MailChannel`, `DatabaseChannel` (`InboxStore` unread/read tracking), `WebhookChannel` (Slack/Discord), and `RealtimeChannel` (`WSGateway`) |
| `cqrs` | Pure-Go `@nestjs/cqrs`: type-safe generic `CommandBus` & `QueryBus` with middleware, `AggregateRoot` staged domain events, reactive `SagaBus` (`OnSaga`), and `cqrs.Module()` |
| `flags` | Scoped Feature Flags (Laravel Pennant equivalent) with `MemoryStore` & `RedisStore`, deterministic FNV-1a percentage rollouts, `AllowKeys`/`DenyKeys` overrides, dynamic resolvers, `flags.Guard`, and `flags.Module` |
| `i18n` | Localization & pluralization (`Bundle`, `LoadFS` JSON/YAML, `Accept-Language` q-value & `?lang=` middleware, `{var}`/`:var` interpolation, `TN` pluralization, `i18n.Module`) |
| `testing` | `foresttest.New`, NestJS-style `OverrideValue` / `OverrideProvider`, fluent HTTP assertions |
| `e2e` | Pure-Go live-TCP & agentic E2E testing framework: real HTTP server & `Remote()` mode, cookie jars, JWT/API-key personas, JSONPath & golden snapshots, HTML title checks, GraphQL client, RFC 6455 WebSocket & SSE clients, `Eventually` async polling, multi-step `Scenario` with JUnit XML/JSON reports, concurrent `LoadTest` (p50/p95/p99), **hybrid AI `agent.Act`/`agent.Assert`/`agent.Explore` with zero-LLM deterministic replay cache, strict-cache CI mode, self-healing, Go test exporter, and E2E MCP server** |
| `config` | YAML/JSON + `.env` + env var loading with `${VAR:-default}` expansion, typed validated structs, `RegisterAs` namespaced configs, `ConditionalModule`, and `config.Module[T]` |
| `schedule` | General-purpose `@nestjs/schedule` task scheduler: `Cron`, `Every` (`@Interval`), `After` (`@Timeout`), `WithoutOverlapping`, `Pause`/`Resume`, `RunNow`, tracing, and `schedule.Module` |
| `httpclient` | [Typed outbound HTTP client](docs/content/http-controllers/06-http-client.md) for forms, streaming, WebSockets and JSON (`Get[Res]`, `Post[Req, Res]`, `Put`, `Patch`, `Delete`) with exponential backoff retries, request/response interceptors, and automatic W3C `traceparent` tracing |
| `auth` | Pure-Go Passport alternative (`Passport`, `PassportModule`, `AuthGuard`/`OptionalAuthGuard` multi-strategy fallback, `LocalStrategy`, `JWTStrategy` with composable extractors, `APIKeyStrategy`, `SessionStrategy`, OAuth2 + PKCE S256 social login with Google/GitHub/Discord presets, `RefreshTokenManager` rotation & reuse detection), HS256 & asymmetric Ed25519 (EdDSA) JWT, OIDC/JWKS (`OIDCGuard`), encrypted `HttpOnly` Cookie Sessions (`SessionManager`), Basic & Optional JWT guards, PBKDF2-HMAC-SHA256 password hashing, AES-256-GCM `Cipher` with key rotation, HMAC, `RolesGuard`, `ScopesGuard`, CASL-style `Ability`/`PolicyGuard`, and `RedisRateLimitStore` |
| `events` | In-process typed EventEmitter / PubSub with wildcard topics and graceful async drain |
| `session` | [Typed browser sessions](docs/content/security-auth/05-sessions.md) with server-side state, cookie rotation and revocation |
| `cache/rediscache` | [Pipelined Redis reads](docs/content/batteries-ecosystem/02-cache.md#choose-one-or-two-pipelines) with one or two pipelines |
| `cache` | Bounded LRU `MemoryStore`, distributed `RedisStore`, L1+L2 `TieredStore`, singleflight stampede-protected `Remember[T]`, cache tags (`SetWithTags`/`InvalidateTag`), `WithNamespace`, `Stats()`, and configurable HTTP `CacheInterceptor` |
| `db` & `postgres` | PostgreSQL `pgxpool`, transaction-in-context (`WithTx`), advisory-locked SQL migrations, versioned state store |
| `orm` | Pure-Go Drizzle + Prisma 8 + TypeORM-class generic ORM: type-safe `Col[T]` expressions, real SQL Foreign Keys, `Omit`, numbered and count-free pagination, bidirectional multi-column cursors and page links, nested `Preload`/`PreloadWith` (`HasMany`, `HasOne`, `BelongsTo`, `ManyToMany`), Go 1.23+ `iter.Seq2` `Stream`/`StreamBatches`, reusable `Scope[T]`/`WithScopes`, Model `Factory[T]` (`Make`/`State`/`CreateMany`), runtime `BudgetMiddleware` & `LintMiddleware` guardrails, native `pgvector` (`orm.Vector`, cosine/L2/IP search, HNSW/IVFFlat DDL), SHA-256 `DataContract` (`contract.json`) & live DB `VerifyContract`, declarative PostgreSQL `RLSPolicy` & `WithRLS`, read/write replica splitting, multi-DB `ConnectionsModule` + `ForFeatureNamed`, `.Cache(ttl)`, optimistic locking (`orm:"version"`), multi-row `CreateBatch`, `Upsert`, atomic `Increment`/`Decrement`, soft deletes, JSON columns, hooks, SQL `SAVEPOINT` nested transactions, `QueryMiddleware`, `Ping`/`Seed`, schema diff + transactional `Migrator`, and `orm.Module` + `orm.ForFeature[T]()` DI |
| `graphql` | Full NestJS-parity pure-Go code-first GraphQL: generic `Query`, `Mutation`, real-time `Subscription` (`graphql-ws` WebSocket & `graphql-sse`), `FieldResolver`, Custom Scalars, Enums, Interfaces, Unions, Custom Directives, Field Middleware, Lifecycle Plugins (`TimingPlugin`), Apollo Federation v2 Subgraph (`_service`/`_entities`/`@key`), security guardrails, APQ/Trusted Docs, response caching + `ETag`, `UseDataLoader`, SDL, introspection, and Playground UI |
| `microservice` | Pure-Go `@nestjs/microservices` alternative: type-safe Request–Response RPC (`Handle`/`Send`) and Event-Based Pub/Sub (`OnEvent`/`Emit` with wildcards) over pluggable **In-Memory**, multiplexed **TCP**, **Redis Pub/Sub**, and zero-codegen HTTP/2 **gRPC** transports, hybrid app DI (`microservice.Module` + `ClientModule`), and cross-service W3C `traceparent` tracing |

### Execution & Observability
| Package | Description |
| --- | --- |
| `queue` & `queue/pgqueue` | In-memory, Redis/Dragonfly, sharded, and PostgreSQL (`SKIP LOCKED`) job queues with priorities, retries, delays, batch workers, locks, and DLQ |
| `workflow` | Durable multi-step workflows with branches, parallelism, retries, sagas, signals, hooks, persistence, and cron schedules |
| `workflowkit` | User-facing embeddable workflow engine with actions, tenant tokens, and versioned definitions |
| `webhook` | Inbound HMAC & Standard Webhooks verification (`VerifyGuard`/`VerifyInterceptor`, replay tolerance, delivery deduplication, secret rotation), outgoing `Dispatcher` with exponential backoff retries & delivery audit log, and job/workflow webhook triggers |
| `trace` | Context-propagated span trees, W3C `traceparent`, trace-correlated `slog` (`WrapSlogHandler`/`NewLogger`), secret redaction, JSONL persistence, OTLP export, `/api/traces` API & `trace.Interceptor()` |
| `metrics` | Zero-dependency Prometheus counters, gauges, histograms, HTTP `metrics.Interceptor()`, auto-refreshed Go runtime stats, and `/metrics` endpoint |
| `observe` | Framework-aware 3-zoom APM & Devtools (`Analytics` → `Operation` → `Execution` waterfalls), `app.Graph()` module/route topology, `ORMHealthCheck`/`RedisHealthCheck`, `/api/observe/*`, and embedded `/observe` dashboard UI |

### AI, Agents & MCP
| Package | Description |
| --- | --- |
| `core` | Unified `LLM`, `ToolLLM`, `Embedder`, `Transcriber`, `SpeechSynthesizer`, and `ImageGenerator` interfaces |
| `llm` | OpenAI, Anthropic, Gemini, Ollama, AWS Bedrock, Voyage embeddings, and OpenAI-compatible presets (Groq, DeepSeek, xAI, Mistral, Together, Perplexity, Cohere) |
| `gateway` | `provider/model` routing, latency/cost/uptime sorting, automatic failover, BYOK, and usage stats |
| `ai` & `ai/cassette` | `GenerateText`, `StreamText`, `GenerateObject`, embeddings, `ToolLoopAgent`, dynamic context/tools, compaction, guardrails, and record/replay cassette tests |
| `agent` | ReAct agents, hooks, memory, state machines, supervisor, hierarchy, consensus, and agent networks |
| `tools` | Typed Go tool registry and built-in toolkits (web, data, math, sandboxed filesystem, allow-listed shell) |
| `rag` | Pluggable `VectorStore` (`MemoryStore`, `PGVectorStore`, `QdrantStore`), loaders, chunkers, rerankers, and RRF |
| `memory` | Long-term memory engine with fact extraction, temporal history, hybrid search, and file/Postgres/Mem0 stores |
| `eval` | Dataset evaluations, trace IDs per case and [offline checks for tool order, model calls, tokens and cost](docs/content/ai-workflows-mcp/34-trajectory-checks.md) |
| `aitrace` | [Metadata-only AI traces](docs/content/ai-workflows-mcp/36-ai-tracing.md) for TrajectDB, Langfuse, Phoenix and OpenTelemetry |
| `trajectdb` | [TrajectDB integration](docs/content/ai-workflows-mcp/35-trajectdb.md) with project-scoped trace queries, versioned grades and read-only MCP tools |
| `mcp` | MCP Server & Client, gateway mode, `toolhub`, sandboxed JS `codemode`, `customtools`, `foresttools`, and MCP project scaffolding |
| `connect` & `workspace` | Managed OAuth/API-key/MCP connectors and filesystem-first durable agent workspaces |

---

## Client SDKs

[Choose a client and run your first query](docs/content/21-sdks.md). Use `forest generate sdk` to [generate TypeScript](docs/content/sdks/01-universal-sdk.md) or add `--all` for [Swift, Kotlin Multiplatform and Dart](docs/content/sdks/04-native-sdks.md). For the TypeScript runtime, install the [SDK preview archive](https://github.com/nuulabhq/goforest/releases/download/v0.9.0/forest-sdk-0.1.0-dev.1.tgz) or [build it locally](sdks/README.md).

Use [authentication and MFA](docs/content/sdks/05-identity-providers.md), [typed filters, relationships and cursors](docs/content/sdks/02-advanced-queries.md), [realtime and storage](docs/content/sdks/03-sdk-services.md). The [SQLite account example](examples/sdkaccounts/README.md) exercises verification, reset and session revocation without external email. For a multi-server deployment, [share sessions through Redis or SQL](docs/content/sdks/06-shared-sessions.md), [configure account recovery](docs/content/sdks/07-account-mail.md) and [connect an email provider](docs/content/sdks/08-email-providers.md).

## CLI

### Plugins

Forest v0.9.0 includes [plugin authoring](docs/content/batteries-ecosystem/09-plugins.md) and a [static plugin registry](docs/content/batteries-ecosystem/10-plugin-registry.md). Run `forest plugin search` and `forest plugin inspect forest/greeting --source`. The example shares one Go handler across REST, the TypeScript SDK, AI and MCP. The host chooses which tools to expose and when to run database migrations.

[Scan plugins and packages](docs/content/batteries-ecosystem/12-plugin-security.md) before installing new code. Use `forest plugin scan forest/collections --strict` for a release or `forest package scan ./incoming/client` for a local source tree. External code with review findings needs an operator pin. A source scan cannot guarantee runtime safety.

### Blueprint

[Plan a relational app](docs/content/cli-deployment/15-blueprints.md) from a description, a YAML or JSON file, Go model declarations, or [an existing database](docs/content/cli-deployment/18-schema-inspection.md). Use [REST and GraphQL policies](docs/content/cli-deployment/16-generated-apis.md) to choose the fields and operations callers can access. [Generate the app](docs/content/cli-deployment/17-generated-apps.md) locally or let [an MCP agent review the diff and build it](docs/content/cli-deployment/19-blueprint-agents.md). Start in a fresh directory with the v0.9.0 CLI on your path.

```sh
forest plan "Customers and orders" --rest --graphql --read Customer:admin:id,name
forest build --dry-run --all
forest build --all --verify
```

### Project wizard

Run `forest new` to try the [project wizard](docs/content/13-cli-deployment.md#start-with-the-project-wizard). Choose an HTTP API or MCP server, give it a new directory and Go module path, and confirm before writing files. For an API, choose a default port or accept 8080. Set `PORT` at runtime to override it.

The CLI adds project-specific `AGENTS.md` instructions to both starters. From an application root, run `forest context --json` to inspect the declared version and structure, then `forest g module permits --dry-run` to preview file and registration changes. Connect an agent with [local guides and read-only MCP tools](docs/content/cli-deployment/08-agent-cli.md).

Use [`forest doctor --json`](docs/content/cli-deployment/09-doctor.md) to find likely registration, provider and route problems before starting the app. Check [`forest api ai.GenerateText --json`](docs/content/cli-deployment/10-api-lookup.md) for a version-matched signature, implementation and test. [`forest g module`](docs/content/cli-deployment/01-generate-a-feature.md#reuse-an-existing-service) can reuse a compatible service.

Build the checkout CLI with `make cli`. Run [`forest benchmark list`](docs/content/cli-deployment/11-coding-benchmark.md) for eight Forest tasks and five shared tasks. Use [`forest benchmark matrix`](docs/agent-benchmark.md) to compare coding agents on Forest, Gin, Fiber, Echo and Chi.

Try an agent regression check without a model key or a network request. Run from the checkout after `make cli`.

```sh
work=$(mktemp -d)
./bin/forest traces demo --save "$work/trail.json"
echo '{"required_tools":["trail_status"],"max_tokens":21}' > "$work/policy.json"
./bin/forest traces grade --trace "$work/trail.json" --policy "$work/policy.json"
```

With the v0.9.0 CLI on your `PATH`, you can also script a [web starter](docs/content/cli-deployment/06-starter-options.md). Choose SQLite, PostgreSQL or MySQL, Forest ORM or `database/sql`, JWT or API key authentication, and HTML, Vue, React or Noxid. Each option is independent except for the query layer, which requires a database.

```bash
forest new camp --database sqlite --orm forest --frontend html --auth jwt --docker
cd camp
go mod tidy
forest migrate
forest seed
forest g module permits
forest g command report
forest commands report --name Timber
forest queue work --once
forest schedule run --once
go test ./...
go run .
```

The CLI registers new modules in the generated application automatically. Use `--no-register` to wire them yourself. Read the [database](docs/content/cli-deployment/05-database-commands.md) and [worker](docs/content/cli-deployment/04-application-commands.md) guides before using these commands with shared services.

The v0.9.0 CLI includes [a Noxid starter](docs/content/cli-deployment/06-starter-options.md#build-a-noxid-app). Run `forest new camp --frontend noxid --verify` with a compiler that supports `FOREST` resources. The generated `App.nox` reads from the Forest SDK directly. [Query a public collection](docs/content/sdks/01-universal-sdk.md#noxid) using the JSON schema from a blueprint.

[Connect a frontend](docs/content/http-controllers/07-frontends.md) using the starter greeting endpoint. See [more web clients](docs/content/http-controllers/08-web-clients.md) and [mobile and desktop apps](docs/content/http-controllers/09-mobile-desktop.md).

Forest also includes [CLI tools for MCP agents](docs/content/cli-deployment/08-agent-cli.md) and [deployments to Railway, Render and Better Stack Cloud](docs/content/cli-deployment/07-cloud-deployments.md). The following previews run offline. Add `--apply --wait` to deploy an actual pushed revision to a connected service.

```bash
forest deploy render --service srv-trails --revision 0123456789abcdef0123456789abcdef01234567
forest deploy init railway --service SERVICE_ID --environment ENVIRONMENT_ID --print
forest deploy init betterstack --service trails --namespace staging --container web --print
```

For a local agent, configure the command `forest mcp serve --root /absolute/path/to/apps`. Enable `--allow-run` only for trusted project code. Live deployment requires `--allow-deploy` with a specific target. A generated GitHub Actions workflow needs a reachable Forest CLI tag or commit that contains these commands.

For scripts and CI, pass a project name to skip the wizard.

```bash
forest new my-api --module example.org/my-api
forest dev                        # Pure-Go live reload watcher & auto-rebuild
forest routes                     # Find literal route paths in source, before prefixes
forest test --race                # Run unit & E2E tests (supports --e2e)
forest info                       # Display Forest, Go runtime, and module info
forest g module users             # Generate users_module.go, users_controller.go, users_service.go
forest g entity product           # Generate ORM entity + typed Col[T] handles + RepositoryModule
forest g resolver catalog         # Generate code-first GraphQL Resolver (Query + Mutation)
forest g microservice billing     # Generate Microservice RPC + EventPattern handler
forest g service orders           # Generate an injectable service provider
forest g controller orders        # Generate a controller that uses OrdersService
forest g guard tenant             # Generate a custom forest.Guard
forest g interceptor timing       # Generate a custom forest.Interceptor
forest g job send-email           # Generate a typed queue job & handler
forest g workflow onboarding      # Generate a durable workflow
forest mcp new ./my-mcp-server    # Scaffold a standalone typed MCP server
forest version                    # Print version & build metadata
```

---

## Testing

```bash
go test ./...
```

---

<p align="center">
  <img src="assets/lumberjack-gopher.png" alt="Forest Lumberjack Gopher Mascot" width="160"><br>
  <sub><strong>Forest</strong> — Chop through boilerplate. MIT License © 2026 Nuulab.</sub>
</p>
