# Changelog

All notable changes to **Forest** (`github.com/nuulabhq/goforest`) are documented in this file.

## [v0.9.0] — 2026-12-27

**Security fix for the optional HTTP engine.** In v0.8.0, after a request used the fallback parser, the fast engine could interpret part of a subsequent pipelined upload as another request. This release corrects the request framing when the body arrives in several reads. Use the standard Go server until you can rebuild and redeploy with v0.9.0. Applications using the default `net/http` engine are unaffected by this issue.

Install the CLI with `go install github.com/nuulabhq/goforest/cmd/forest@v0.9.0`. In an existing module run `go get github.com/nuulabhq/goforest@v0.9.0`. Both require Go 1.26.0 or later. Review the [migration guide](docs/content/19-upgrading.md#v090-http-servers-and-request-handling) before deploying.

### HTTP engines and compatibility

- Choose the [HTTP engine](docs/content/http-controllers/11-http-engines.md) at startup with `WithHTTPMode`. Mark bounded routes with `.Buffered()`, override the engine per listener or expose a buffered-only port alongside the standard server. Existing applications keep their engine choice.
- Set a process-wide [performance profile](docs/content/http-controllers/11-http-engines.md#choose-an-application-performance-profile) with `forest.WithPerformance` in any managed HTTP mode. Keep the `auto` default or choose `memory`, `balanced` or `throughput`. You can also set a soft memory limit.
- If a later write exceeds `MaxResponseBodySize`, the fast engine returns `ErrResponseTooLarge` to the writer and sends HTTP 500 in place of the partial response. It also releases idle request buffers and borrows response buffers on the first write.
- Manage multiple listeners, TLS, HTTP/2, optional h2c and Unix sockets. The standard managed idle timeout defaults to 120 seconds. `ClientIP()` now uses the immediate peer unless you [configure trusted proxies](docs/content/http-controllers/11-http-engines.md#configure-trusted-proxies-and-client-ip-resolution).
- [Static serving](docs/content/http-controllers/07-frontends.md#serve-a-built-frontend-from-forest) now accepts GET and HEAD, hides dotfiles and disables directory listings by default. Allow required paths such as `.well-known` explicitly.
- [WebSockets](docs/content/realtime-webhooks/01-websockets.md) require a version 13 GET upgrade and masked client frames. Set an origin policy and message limits for your application.

### Application development

- [Name routes and generate URLs](docs/content/http-controllers/01-routing.md), constrain parameters, select by media type or host and scope fallbacks to a group.
- Bind forms, multipart uploads and custom inputs to typed handlers. Use slices for repeated fields. Check [OpenAPI](docs/content/http-controllers/04-openapi.md) changes to embedded fields, named operations, media types and generic schema names.
- Add bounded request decompression, optional Brotli and Zstandard codecs and [server-side browser sessions](docs/content/security-auth/05-sessions.md). The [HTTP client](docs/content/http-controllers/06-http-client.md) supports form submissions, streaming transfers and WebSocket connections.
- Opt into pipelined [PostgreSQL](docs/content/databases-datalakes-nosql/05-postgres-pools.md) and [Redis](docs/content/batteries-ecosystem/02-cache.md#choose-one-or-two-pipelines) reads. `rediscache.Config.SinglePipeline` uses one pipeline for concurrent reads of small values. Two remain the default. Clearing a namespaced cache returns an error when a custom store lacks prefix clearing.
- Run [`make verify-fast-paths`](docs/content/observability-benchmarks/03-benchmarks.md#verify-optimized-behavior) to compare optimized routing, HTTP and JSON behavior with the reference implementations.

The release includes five CLI binaries, the TypeScript SDK preview archive (`0.1.0-dev.1`), an OCI archive and SHA-256 checksums. Run `docker run --rm ghcr.io/nuulabhq/goforest:v0.9.0 version` on Linux AMD64 or ARM64. The image contains the CLI. Compiling projects requires a Go toolchain.

## [v0.8.0] — 2026-12-26

Install with `go install github.com/nuulabhq/goforest/cmd/forest@v0.8.0` or update an existing module with `go get github.com/nuulabhq/goforest@v0.8.0`. Both require Go 1.26.0 or later.

- [Build and share plugins](docs/content/batteries-ecosystem/09-plugins.md) with versioned manifests, typed actions, generated clients, migrations and optional AI and MCP tools. Preview each installation and pin reviewed releases.
- [Scan plugins and packages](docs/content/batteries-ecosystem/12-plugin-security.md) from the CLI or MCP. Forest enforces source checks during installation, updates, tests and publication. Optional checks query OSV for exact dependency versions. Plugin tests support isolated execution in a local Docker image. Compiled plugins still share the host application's privileges.
- [Choose an HTTP engine](docs/content/http-controllers/11-http-engines.md) for bounded HTTP/1.1 APIs. Forest keeps `net/http` as the default and adds an optional `fastengine` package, faster dispatch and memory controls.
- [Start a Noxid frontend](docs/content/cli-deployment/06-starter-options.md#build-a-noxid-app) with `forest new camp --frontend noxid`. The [TypeScript SDK preview](docs/content/21-sdks.md) advances to `0.1.0-dev.1` with plugin clients.

The release includes five CLI binaries, the SDK archive, an OCI archive and SHA-256 checksums. Run `docker run --rm ghcr.io/nuulabhq/goforest:v0.8.0 version` on Linux AMD64 or ARM64. The image contains the CLI. Compiling projects requires a Go toolchain.

## [v0.7.0] — 2026-12-26

Install the CLI with `go install github.com/nuulabhq/goforest/cmd/forest@v0.7.0`. In an existing module run `go get github.com/nuulabhq/goforest@v0.7.0`. Both require Go 1.26.0 or later.

- Preview a [Blueprint](docs/content/cli-deployment/15-blueprints.md), inspect an existing database and generate migrations, REST and GraphQL APIs. Review the plan and its file changes before applying it.
- Use `forest discover --json` or the `forest://discover` MCP resource to inspect a project and find the next command. Agents can request smaller, task-specific results and preview generation.
- Build [client applications](docs/content/21-sdks.md) with the bundled TypeScript SDK preview or generate Swift, Kotlin and Dart clients. The SDK download keeps its own preview version, `0.1.0-dev.0`.
- Configure shared sessions, authentication and email delivery. See [the shop tutorial](docs/content/learn/03-shop.md) for the generated API and client working together.
- Includes fixes for concurrent provider resolution, database transaction isolation, streaming and workflow scheduling.

The five CLI downloads cover macOS and Linux on AMD64 and ARM64, plus Windows x64. The Linux image runs the same CLI binaries as a non-root user. Run `docker run --rm ghcr.io/nuulabhq/goforest:v0.7.0 version` or download the multi-platform OCI archive. The image contains the CLI only. Commands that compile Go projects require a Go toolchain.

## [v0.6.1] — 2026-12-25

- Windows x64 users can now build Forest applications and run the CLI. The disk health check queries the space available to the current Windows user, including disk quotas. The macOS and Linux checks continue to use the existing filesystem API.
- Download the Windows executable, both macOS builds or both Linux builds. The release workflow runs the packaged Windows executable on a native runner and verifies a generated starter before publication.
- Install the CLI with `go install github.com/nuulabhq/goforest/cmd/forest@v0.6.1`. For an existing application, run `go get github.com/nuulabhq/goforest@v0.6.1` in its module. Go 1.26.0 or later is required.

## [v0.6.0] — 2026-12-25

Install the CLI with `go install github.com/nuulabhq/goforest/cmd/forest@v0.6.0`. Update an existing Go module with `go get github.com/nuulabhq/goforest@v0.6.0`. Both require Go 1.26.0 or later.

- Run `forest new` for guided setup. Keep a project name in scripts for noninteractive setup. Preview deployments to Railway, Render and Better Stack Cloud before granting permission to deploy.
- Inspect routes and providers with `forest doctor`, look up versioned APIs and run coding benchmarks across five Go frameworks.
- Trace model and tool usage, grade trajectories and connect to TrajectDB. Configure AI budgets, approval storage and retrieval permissions.
- Use ORM pagination and migration locks. Explore versioned guides, searchable Go APIs, runnable examples and interactive playgrounds.

- Start with an ordinary HTTP handler or a small `forest new --starter minimal` app. Learn when to add optional modules with [TrailShop](docs/content/architecture-di/00-first-module.md).
- Validate strict JSON requests, mount selected resource operations, paginate slices and test HTTP sequences. Register tenant checks before decoding. See [resource handlers](docs/content/http-controllers/10-resource-handlers.md).
- Generate [public or tenant-scoped CRUD](docs/content/cli-deployment/12-resource-generation.md) with deterministic previews and regression tests. Generated stores are in memory. Tenant access requires a verified principal.
- Use [task context, recipes, compact verification and output budgets](docs/content/cli-deployment/13-task-context.md) in the CLI and MCP. Keep the server session open for incremental source inventories.
- Record final gateway usage before notifying streaming callers. Share token accounting between traces and provider statistics.
- Release binaries select the matching library version for starters. The development CLI supports an explicit checkout with `forest new shop --forest-dir /path/to/goforest`.

## [v0.5.0] — 2026-12-23

Interactive **Nuxt 4 Documentation Website** (`docs/`) featuring the **Forest National Park** theme, Lumberjack Gopher Three.js 3D experiences, custom Ranger Trail Badges, Day/Night celestial mode, BM25F fuzzy search, and 4 interactive browser playgrounds.

### Interactive Nuxt 4 Documentation Site (`docs/`)
- **Three.js 3D Experiences (`docs/app/lib/three/`)**:
  - **Hero 3D Forest Walk**: Procedural voxel Lumberjack Gopher trotting through a scrolling pine trail with drag-to-orbit, click-to-chop woodchip/leaf burst particles, speed presets (`Stroll / Trot / Turbo`), firefly toggle, and live Day Sun / Night Crescent Moon + starfield transitions.
  - **Interactive 3D National Park Island Explorer**: Raycast-clickable 3D landmarks mapping directly to Forest's architecture (**Trailhead Cabin** = Core/DI, **River & Data Waterfall** = ORM & 21 Dialects/Data Lakes, **Granite Mountain Gate** = Security/Passport, **Timber Dam & Bridge** = Reliability/E2E, **Canopy Zipline** = HTTP/GraphQL/RPC, **Fire-Lookout Watchtower** = Observability/AI/MCP) with a trotting mini Lumberjack Gopher and live Go code preview.
- **Custom National Park Ranger Badges (`LandmarkBadge.vue`)**: Custom embroidered shield SVG badges for all 6 architectural zones with adaptive Day/Night skies inside every patch.
- **Atmospheric Day / Night Switch (`useForestTheme.ts`)**: Seamless toggle between **Night · Firefly Forest** and **Day · Sunlit Forest**, updating UI tokens, Three.js sky/lighting/celestial bodies, Mermaid diagrams, and Ranger Badges simultaneously.
- **4 Campfire Playgrounds (`/playground`)**:
  - **21-Dialect ORM & Data Lake SQL Switcher** (live Go query → compiled SQL, Time Travel, External Parquet scans, and DDL across all 21 dialects).
  - **Resilience & Idempotency Simulator** (live Circuit Breaker `CLOSED → OPEN → HALF_OPEN`, retries, bulkhead concurrency, fallback, and `Idempotency-Key` replay).
  - **AI Token Pricing/Budget + HITL Approval Ledger + MCP OAuth 2.1 / RFC 9728 Metadata Inspector**.
  - **Forest CLI Scaffolder** (`forest new` flag builder with live interactive Go folder tree).
- **Custom BM25F Fuzzy Search (`⌘K`) & AI Context Endpoints**: Pure-TypeScript BM25F search with stemming, typo tolerance, and NestJS/Prisma/Laravel/Lakehouse synonyms, plus `/llms.txt` and `/llms-full.txt` routes and Shiki + Mermaid rendering across all 16 trails.
- **Zero Impact on Go Builds & Docker Images**: `docs/` remains completely decoupled from `go.mod` and excluded from production Docker images.

## [v0.4.0] — 2026-12-23

Universal **Database, Cloud Data Warehouse, Open Data Lakehouse & NoSQL** compatibility — 100% pure Go with zero CGo and zero heavy driver bloat.

### Universal SQL, Warehouse & Lakehouse Dialects (`orm/`)
- **21 Built-in Dialects + Auto-Resolution (`orm/dialects_extended.go`)**: Added `CockroachDBDialect`, `MariaDBDialect`, `TiDBDialect`, `TursoDialect`, `CloudflareD1Dialect`, `MSSQLDialect` (`@p1`, `[ident]`, `IDENTITY`, `OFFSET ... ROWS FETCH NEXT`), `OracleDialect` (`:1`, `GENERATED BY DEFAULT AS IDENTITY`, `VECTOR`), `SnowflakeDialect` (`VARIANT`, `AT(TIMESTAMP => ...)`), `BigQueryDialect` (`INT64`/`STRING`/`FOR SYSTEM_TIME AS OF`), `RedshiftDialect` (`SUPER`, `DISTKEY`/`SORTKEY`), `ClickHouseDialect` (`MergeTree`, `Array(Float32)`), `DuckDBDialect` (`FLOAT[N]`, `read_parquet`/`iceberg_scan`/`delta_scan`), `DorisDialect` (Apache Doris / StarRocks), `DatabricksDialect` (Delta Lake / Spark SQL), `IcebergDialect` (Apache Iceberg v2), `TrinoDialect` (Trino / Presto), `AthenaDialect`, and `HiveDialect` (Hive / Apache Hudi), plus `orm.DialectFor(name)`, `orm.SupportedDialects()`, and `orm.OpenSQL(driver, dsn)`.
- **Lakehouse Queries & DDL (`orm/lake_query.go`, `orm/query.go`)**: Added `AsOfVersion`, `AsOfTimestamp` time-travel queries, `FromParquet` / `FromCSV` / `FromJSON` / `FromDelta` / `FromIceberg` / `FromExternal` / `FromSource` external file scans, `GenerateLakeDDL(model, LakeTableOptions)`, and `PaginationDialect` (`OFFSET ... FETCH NEXT` for SQL Server & Oracle).

### Pure-Go Data Lake & Cloud Warehouse Executors (`datalake/`)
- **9 Zero-CGo Wire-Protocol Connectors (`datalake/rows.go`, `datalake/warehouses.go`, `datalake/federated.go`)**: `ClickHouseExecutor` (HTTP `JSONCompact`), `SnowflakeExecutor` (SQL REST API v2 + async polling), `DatabricksExecutor` (SQL Statement Execution API v2.0 + polling), `BigQueryExecutor` (REST API v2 `jobs.query`), `TrinoExecutor` (`/v1/statement` multi-page streaming), `AthenaExecutor` (pure-Go AWS SigV4 `StartQueryExecution`/`GetQueryResults`), `TursoExecutor` (libSQL Hrana v2 `/v2/pipeline`), `CloudflareD1Executor` (D1 REST API), and `IcebergRESTClient` (Apache Iceberg REST Catalog OpenAPI client).

### Unified NoSQL, Document, Search & Time-Series Stores (`nosql/`)
- **8 Pure-Go Backends (`nosql/nosql.go`, `nosql/adapters.go`)**: Generic `nosql.Collection[T]`, `nosql.Module(store)`, `nosql.ForCollection[T](name)`, `MemoryStore`, `RedisStore`, `DynamoDBStore` (pure-Go AWS SigV4), `ElasticsearchStore` (Elasticsearch & OpenSearch), `FirestoreStore` (Google Cloud Firestore REST v1), `CouchDBStore` (CouchDB & Cloudant + Mango `_find`), `MongoDataAPIStore` (MongoDB Data API), and `InfluxDBClient` (Line Protocol write + Flux query).

## [v0.3.0] — 2026-12-23

Complete NestJS **Reliability** suite (`@nestjs/resilience`, `@nestjs/idempotency`, `@nestjs/outbox`, `@nestjs/locks`, Terminus zero-downtime health checks), **Standalone Applications** (`CreateApplicationContext`, `ModuleRef`, `LazyModuleLoader`), and **Observe MCP** diagnostic tools.

### Standalone Applications, DI & Health Checks (`forest`)
- **Headless Standalone Contexts (`standalone.go`)**: `forest.CreateApplicationContext`, `forest.WithStandalone(true)`, `app.RunStandalone(ctx)`, and `app.RunStandaloneSignals()` for CLI tasks, CRON workers, and serverless handlers without HTTP listeners.
- **ModuleRef & Strict Module Selection**: `app.Select(moduleName)`, `forest.GetFrom[T](ref, strict)` (enforcing module-owned provider boundaries), `forest.ResolveScopedFrom[T]` (request/transient scoping outside HTTP), and `forest.CreateFrom[T]` (dynamic DI instantiation).
- **LazyModuleLoader**: Auto-registered `*forest.LazyModuleLoader` with `Load(ctx, func() *Module)` for on-demand module initialization after startup.
- **Full Shutdown Lifecycle & Readiness**: Added `OnAppShutdown(ctx, signal)` interface + `Module.OnAppShutdown`, `app.CloseWithSignal`, automatic `503 {"status":"shutting_down"}` readiness flip during graceful shutdown, and built-in `DBHealthCheck`, `PingHealthCheck`, and `DiskHealthCheck` indicators.
- **Context Isolation**: `Ctx.CloneWith(w, r)` for race-free timeout/retry/hedged HTTP execution.

### Reliability Packages (`resilience/`, `idempotency/`, `outbox/`, `lock/`, `observe/`)
- **`resilience/`**: Composable `Policy` & `Execute[T]` / `ExecuteWithFallback[T]` combining **Timeout**, **Retry** (exponential backoff + jitter), **CircuitBreaker** (Closed/Open/Half-Open with count & failure-ratio thresholds), **Bulkhead** (concurrency + bounded queue), **Fallback**, and speculative **Hedging**; named DI `Registry` (`resilience.Module`); race-free HTTP `Interceptor` & `PresetInterceptor` mapping Timeout → `504`, Open Circuit → `503` + `Retry-After`, and Bulkhead → `503`.
- **`idempotency/`**: IETF `Idempotency-Key` HTTP `Interceptor` & cross-transport `Once[T]` (for GraphQL mutations & message handlers) with atomic in-flight lock (`409 Conflict`), SHA-256 request payload fingerprinting (`422` on mismatch), `Idempotent-Replayed: true` replay, optional AES-256-GCM receipt encryption at rest, and `MemoryStore`, `RedisStore`, and `SQLStore`.
- **`outbox/`**: Transactional Outbox (`SQLStore.EnqueueTx` / `EnqueueExec` + PostgreSQL `FOR UPDATE SKIP LOCKED` & SQLite/Memory stores), background `Relay` worker with exponential backoff, Dead-Letter Queue (`ListDead` / `ReplayDead`), `outbox.Module`, and Idempotent Consumer `Inbox` (`MemoryInboxStore` / `SQLInboxStore`).
- **`lock/`**: Unified distributed lock `Manager` (`lock.Module`) with crypto-random owner tokens, monotonic **fencing tokens**, background **auto-renewal watchdog** with lease-loss context cancellation (`ErrLeaseLost`), `OnOneInstance` & `WithoutOverlapping` scheduled job wrappers, HTTP `lock.Interceptor`, and `MemoryStore`, `RedisStore` (Lua `SET NX PX` + `INCR`), `SQLStore`, and `PostgresAdvisoryStore` (`pg_try_advisory_lock`). Also upgraded `queue/lock.go` to crypto-random owner tokens.
- **`observe/mcp.go`**: `observe.RegisterMCPTools(srv, collector, app)` exposing `observe_analytics`, `observe_operation`, `observe_trace`, `observe_errors`, and `observe_graph` MCP tools for AI-assisted production debugging.

## [v0.2.0] — 2026-12-23

Full `@nestjs/mcp` and `@nestjs/ai` parity release — closing every MCP and AI SDK enterprise gap with zero extra dependencies.

### Model Context Protocol (`mcp/`)
- **OAuth 2.1 Resource Server & RFC 9728 Metadata (`mcp/oauth.go`)**: `mcp.OAuthConfig`, `mcp.ProtectedResourceMetadataHandler`, `mcp.OAuthMiddleware` (emitting RFC 9728 `401` + `WWW-Authenticate: Bearer resource_metadata="..."` challenges), `mcp.StaticTokensVerifier`, and automatic `/.well-known/oauth-protected-resource<path>` registration in `mcp.ModuleWithOptions`.
- **Streamable HTTP Security**: `mcp.OriginCheckMiddleware` guarding against DNS rebinding (`AllowedHosts`) and unauthorized cross-origin browser calls (`AllowedOrigins`) while allowing non-browser CLI/IDE MCP clients.
- **Pipeline Integration, Guards, Interceptors & Tracing (`mcp/context.go`)**: `mcp.ExecutionContext` (`mcp.FromContext`), `mcp.RequireAuthenticated`, `mcp.RequireScopes`, `mcp.FromForestGuard` (adapting any `forest.Guard` directly to MCP tools/resources/prompts), server-wide & per-item `UseGuards`/`UseInterceptors`, automatic `trace` span instrumentation, and `mcp.NewStdioLogger` (strictly writing to `stderr` so `stdout` JSON-RPC framing stays clean).
- **Progress, Resources, Templates & Prompts (`mcp/resources_prompts.go`)**: `mcp.AddToolWithContext` + `ec.ReportProgress` / `mcp.ReportProgress`, `mcp.Scopes`/`WithGuards`/`WithInterceptors`/`Idempotent`/`OpenWorld` tool options, `srv.AddResource`, `srv.AddResourceTemplate` (automatic RFC 6570 `{param}` extraction), and `srv.AddPrompt` with required argument validation.
- **In-Memory Testing Client (`mcp/testing.go`)**: `mcp.NewTestClient` over `NewInMemoryTransports()` with `WithTestTokenInfo`, `WithTestScopes`, `WithTestUser`, `WithTestHeaders`, `OnProgress`, `CallToolJSON`, `CallToolWithProgress`, `ReadResource`, and `GetPrompt`.

### AI SDK (`ai/`)
- **Named Model & Embedder Registry + Resilience (`ai/service.go`, `ai/forest_module.go`)**: `ai.ModuleWithConfig` and `*ai.Service` with named chat models, named embedding models, cascading `call → model → module` defaults (`Timeout`, `MaxOutputTokens`, `MaxSteps`, `Temperature`, `Guardrails`, `Budget`), automatic retries with backoff, per-call timeouts, named fallback chains with cycle detection, and live `svc.Stats()`.
- **Exact USD Pricing & Hard Budget Enforcement (`ai/pricing.go`)**: Per-million-token `ai.Pricing` (`InputPerMillion`, `OutputPerMillion`, `CachedInputPerMillion`, `CacheWritePerMillion`), per-step & total `CostUSD`, hard `ai.Budget` caps returning `ai.ErrBudgetExceeded` while preserving partial usage/cost, plus soft `ai.MaxCost` / `ai.MaxTokens` stop conditions.
- **Guarded Agent Functions & Dual MCP Export (`ai/agent_function.go`)**: Generic `ai.AgentFunction[In, Out]` with automatic JSON Schema inference, `Validate() error` enforcement, `ai.WithToolGuards` (running standard `forest.Guard`s with `ai.WithForestContext`/`ai.WithUser`), `ai.WithToolScopes`, `ai.WithToolInterceptors`, and one-line dual registration onto both `*tools.Registry` and `*mcp.Server`.
- **HTTP UI Message Stream Adapter (`ai/ui_stream.go`)**: `ai.WriteUIStream` and `ai.PipeUIStream` streaming reasoning deltas, text deltas, tool calls/results, approval requests, step finishes, and USD cost over SSE (`X-Vercel-AI-UI-Message-Stream: v1`).
- **Scriptable Testing Doubles (`ai/fake_model.go`)**: Exported `ai.NewFakeModel()` (script text, tool calls, structured JSON, streaming/reasoning chunks, errors, `.Calls()` assertions) and deterministic unit-normalized `ai.NewFakeEmbedder(dims)`.
- **Durable Human-in-the-Loop Action Ledger (`ai/approval_ledger.go`)**: `ai.ApprovalLedger` backed by `ai.MemoryApprovalStore` or atomic disk-persisted `ai.FileApprovalStore` (`RunOrPropose`, `Decide`, `DecideMany`, `Pending`, TTL expiration) so paused tool approvals survive server restarts.
- **Core (`forest`)**: Exported `forest.NewCtx` for synthetic/non-HTTP guard execution and testing.

## [v0.1.0] — 2026-12-23

Initial public release of **Forest**, a modular, 100% pure-Go application & AI framework combining NestJS architecture, Fastify-style typed handler speed, and Laravel batteries-included DX.

### Core Framework (`forest`)
- **Modules & DI Container**: `NewModule`, `Imports`, `Providers`, `Controllers`, `Exports`, `Global`, `Prefix`, `SkipGlobalPrefix`; Singleton, Request-Scoped (`ScopedProvider`/`ScopedFactory`), and Transient (`TransientProvider`/`TransientFactory`) lifetimes; interface binding (`Bind`), struct injection (`Populate`), cycle detection, and topological lifecycle hooks (`OnModuleInit`, `OnAppBootstrap`, `BeforeShutdown`, `OnModuleDestroy`).
- **Layered Request Pipeline**: `Middleware → Guards → Interceptors → Pipes → Typed Handler → Exception Filters` with RFC-style `HTTPError` responses.
- **Typed Handlers & OpenAPI 3.1**: Generic `Handle[Req, Res]` / `HandleNoBody` / `HandleVoid`, struct-tag binding (`path`, `query`, `header`, `json`), validation (`TrimStringsPipe`, `pattern=`), OpenAPI 3.1 JSON + Security Schemes + zero-framework vanilla HTML/CSS/JS interactive `/docs` Try-It-Out explorer.
- **HTTP Capabilities**: API Versioning (`VersionURI`, `VersionHeader`, `VersionMediaType`, `VersionCustom`, multi-version, `VersionNeutral`), Signed & Expiring URLs (`TemporarySignedURL`, `SignedURLGuard`), Signed Cookies (`SetSignedCookie`, `SignedCookie`, `ClearCookie`), Gzip & Deflate `Compress` with q-negotiation & `Filter`, Multipart Uploads (`File`, `Files`, `FileFields`, `AnyFiles`, `StreamFiles`, `SniffMIME`), Streaming (`StreamableFile`, `StreamNDJSON`, `StreamChunks`, `SendFile`, `Download`, `Static`), `RawBody`, MVC `ViewEngine` (`NewViewsDir` hot-reload + `RenderLayout`), `SerializeInterceptor` (`serialize:"-"` & `groups` with embedded-struct flattening and map recursion).
- **Security**: Full `Helmet` headers, dynamic `CORS`, `CSRF`, and multi-tier `Throttle` (`RedisRateLimitStore`).
- **Realtime**: Pure-Go RFC 6455 `WSConn`, `WSHub`, and `WSGateway` (`On`, `OnTyped`, `WSGuard`, rooms, `private-*` / `presence-*` channel auth, `WSAdapter`) + Server-Sent Events (`SSEEvent`, `LastEventID`, `StreamChannel`).

### Data, GraphQL, Auth & Microservices
- **`orm/`**: Drizzle + Prisma 8 + TypeORM-class pure-Go ORM for PostgreSQL, SQLite, and MySQL — typed `Col[T]` expressions, real SQL Foreign Keys, nested `Preload`/`PreloadWith` (`HasMany`, `HasOne`, `BelongsTo`, `ManyToMany`), offset & cursor pagination, `Omit`, Go 1.23+ `iter.Seq2` `Stream`/`StreamBatches`, reusable `Scope[T]`/`WithScopes`, `Factory[T]`, `BudgetMiddleware` & `LintMiddleware`, native `pgvector` (`orm.Vector`, `VectorColumn`, HNSW/IVFFlat DDL), SHA-256 `DataContract` (`contract.json`) & live DB `VerifyContract`, declarative PostgreSQL `RLSPolicy` & `WithRLS`, read replicas, multi-DB `ConnectionsModule`, optimistic locking (`orm:"version"`), soft deletes, `SAVEPOINT` nested transactions, and transactional `Migrator`.
- **`cache/`**: Bounded LRU `MemoryStore`, `RedisStore`, L1+L2 `TieredStore`, singleflight `Remember[T]`, cache tags (`SetWithTags`/`InvalidateTag`), `WithNamespace`, `Stats()`, and `CacheInterceptor`.
- **`graphql/`**: Code-first `Query`, `Mutation`, `Subscription` (`graphql-ws` & `graphql-sse`), concurrent list `FieldResolver` + `UseDataLoader` (200µs default batch window), Custom Scalars, Enums, Interfaces, Unions, Directives, Field Middleware, Plugins (`TimingPlugin`), Apollo Federation v2 Subgraph, APQ & Trusted Docs, caching + ETag, security guardrails, and zero-framework Playground UI.
- **`auth/`**: Pure-Go Passport alternative (`Passport`, `PassportModule`, multi-strategy `AuthGuard`/`OptionalAuthGuard`, `LocalStrategy`, `JWTStrategy`, `APIKeyStrategy`, `SessionStrategy`, `OAuth2Strategy` with PKCE S256 & Google/GitHub/Discord presets, `RefreshTokenManager` rotation & reuse detection), HS256 & Ed25519 `EdDSAJWT`, `OIDCGuard`, `SessionManager`, `BasicAuthGuard`, PBKDF2 password hashing, AES-256-GCM `Cipher` with key rotation, `RolesGuard`, `ScopesGuard`, and CASL `Ability`/`PolicyGuard`.
- **`microservice/`**: Type-safe Request-Response RPC (`Handle`/`Send`) and wildcard Event Pub/Sub (`OnEvent`/`Emit`) over In-Memory, multiplexed TCP, Redis Pub/Sub, and zero-codegen HTTP/2 gRPC transports, with hybrid DI `Module`, `RPCError` ↔ `HTTPError`, and W3C `traceparent`.

### Ecosystem Batteries, AI, Testing & Observability
- **Batteries**: `storage/` (Local, Memory, pure-Go AWS SigV4 S3/R2/MinIO), `mail/` (SMTP, Resend, templates, queued, Fake), `notify/` (Mail, DB Inbox, Webhook, Realtime), `cqrs/` (CommandBus, QueryBus, AggregateRoot, Sagas), `flags/` (Memory/Redis, FNV-1a rollouts, overrides, resolvers, Guard), `i18n/` (JSON/YAML bundles, `Accept-Language`, pluralization), `config/`, `schedule/`, `httpclient/`, `events/`, and `webhook/` (Standard Webhooks & HMAC `VerifyGuard`/`VerifyInterceptor` + outbound `Dispatcher`).
- **AI, Queues, Workflows & MCP**: `core/`, `llm/`, `gateway/`, `ai/` (+ `ai/cassette`), `rag/`, `agent/`, `memory/`, `tools/`, `eval/`, `queue/` (+ `queue/pgqueue`), durable `workflow/` & `workflowkit/`, `mcp/` Server & Client, `connect/`, `workspace/`.
- **Testing & E2E**: `testing/` (`foresttest`) and `e2e/` (live-TCP HTTP/GraphQL/WS/SSE clients, `Eventually`, `Scenario` + JUnit XML, `LoadTest`, hybrid AI `Agent` with deterministic `.forest/e2e-cache` replay & `ExportGoTest`).
- **Observability**: `trace/` (W3C `traceparent`, `WrapSlogHandler`/`NewLogger`, OTLP), `metrics/` (Prometheus + HTTP `metrics.Interceptor` + runtime gauges), `observe/` (3-zoom APM, `app.Graph()`, health indicators, embedded vanilla `/observe` dashboard).
- **CLI & Packaging**: `cmd/forest` (`new`, `dev`, `routes`, `test`, `info`, `g`, `mcp new`, `version`), isolated `examples/go.mod` housing 23 real-world example applications (excluded from root builds & Docker images), multi-stage `Dockerfile`, `Makefile`, CI/Release workflows, and full `docs/` documentation suite.
