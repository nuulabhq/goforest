<p align="center">
  <img alt="Forest: Modular Pure-Go Framework" src="assets/hero.png" width="100%">
</p>

<p align="center">
  <strong>A modular, pure-Go application &amp; AI framework — NestJS architecture, Fastify speed, Laravel DX.</strong>
</p>

<p align="center">
  <a href="docs/index.html">Documentation</a> ·
  <a href="#quick-start">Quick Start</a> ·
  <a href="#architecture">Architecture</a> ·
  <a href="#modules--packages">Modules &amp; Packages</a> ·
  <a href="#cli">CLI</a> ·
  <a href="CHANGELOG.md">Changelog (v0.1.0)</a> ·
  <a href="LICENSE">MIT License</a>
</p>

---

## Why Forest?

Go gives you blazing speed, single static binaries, and effortless concurrency — but most Go web libraries stop at micro-routing. **Forest** brings the cohesive structure of **NestJS**, the schema-driven speed of **Fastify**, and the batteries-included joy of **Laravel** to 100% pure Go:

- **NestJS-style Modules & DI Container**: Organize features into composable `Module`s with `Providers`, `Controllers`, `Imports`, `Exports`, constructor auto-wiring, interface bindings (`forest.Bind[Iface, Impl]()`), request-scoped providers, cycle detection, and topological lifecycle hooks (`OnModuleInit`, `OnAppBootstrap`, `BeforeShutdown`, `OnModuleDestroy`).
- **Predictable Request Pipeline**:
  `Middleware → Guards → Interceptors → Pipes → Typed Handler → Exception Filters`
- **Fastify-style Typed Handlers & Auto OpenAPI 3.1**: Write `func(ctx *forest.Ctx, req CreateTaskDTO) (Task, error)` with `path`, `query`, `header`, `json`, and `validate` struct tags — Forest handles binding, validation (`422` field errors), JSON responses, `/openapi.json`, and interactive `/docs` automatically.
- **Production Batteries Built In**: Auth (JWT + PBKDF2 + RBAC Guards), Config (`.env` + typed env structs), Events (typed sync/async PubSub), Cache (`Remember` + HTTP `CacheInterceptor`), PostgreSQL (`pgxpool` + tx-in-context + advisory-locked migrations), Job Queues (Memory, Redis/Dragonfly, Sharded, DLQ, Delayed, Postgres `SKIP LOCKED`), Durable Workflows & Cron, HMAC Webhooks, OpenTelemetry-compatible Tracing + OTLP Export, Prometheus Metrics, SSE, and pure-Go WebSocket Hubs.
- **AI & MCP Native**: First-class AI SDK (`GenerateText`, `StreamText`, `GenerateObject`, guardrails, cassette testing), Multi-Provider Model Gateway (OpenAI, Anthropic, Gemini, Ollama, Bedrock, presets, failover, BYOK), ReAct Agents, Tools, RAG (`pgvector`, Qdrant, chunkers, rerankers), Long-Term Memory, Evals, Workflow Kit, and a Streamable HTTP / stdio MCP Server.
- **Fluent Testing Harness (`forest/testing`)**: NestJS-style `OverrideValue` / `OverrideProvider` mocking paired with Laravel-style fluent HTTP assertions.

---

## Quick Start

### Install

```bash
go get github.com/nuulabhq/goforest
go install github.com/nuulabhq/goforest/cmd/forest@latest
```

### Scaffold a New App

```bash
forest new timber-api
cd timber-api
go mod tidy
go run .
```

### Build a Modular API in Go

```go
package main

import (
	"log"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/events"
	"github.com/nuulabhq/goforest/metrics"
	"github.com/nuulabhq/goforest/queue"
	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/workflow"
)

type GreetReq struct {
	Name string `path:"name" validate:"required,min=2"`
}

type GreetRes struct {
	Message string `json:"message"`
}

type GreeterService struct{}

func NewGreeterService() *GreeterService { return &GreeterService{} }
func (s *GreeterService) Greet(name string) string {
	return "Timber, " + name + "!"
}

type GreeterController struct{ svc *GreeterService }

func NewGreeterController(svc *GreeterService) *GreeterController {
	return &GreeterController{svc: svc}
}

func (c *GreeterController) Prefix() string { return "/greetings" }

func (c *GreeterController) Routes(r *forest.Router) {
	r.GET("/:name", forest.Handle(func(_ *forest.Ctx, req GreetReq) (GreetRes, error) {
		return GreetRes{Message: c.svc.Greet(req.Name)}, nil
	})).Summary("Greet someone")
}

func main() {
	greeterModule := forest.NewModule("greeter").
		Providers(forest.Provider(NewGreeterService)).
		Controllers(NewGreeterController)

	app := forest.New([]*forest.Module{
		events.Module(),
		cache.Module(nil),
		trace.Module(),
		metrics.Module(nil),
		queue.Module(nil),
		workflow.Module(nil),
		greeterModule,
	},
		forest.WithName("my-forest-app"),
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{Title: "My Forest API"}),
	)

	app.Use(
		forest.Recover(app.Logger()),
		forest.RequestID(),
		forest.SecurityHeaders(),
		forest.CORS(forest.DefaultCORSConfig()),
		forest.Logger(app.Logger()),
	)
	app.UseInterceptors(trace.Interceptor())

	log.Fatal(app.Listen(":8080"))
}
```

### Documentation & Real-World Examples

- **Full Documentation**: Browse all 14 Markdown guides in [`docs/`](docs/01-getting-started.md) or launch the zero-framework interactive docs viewer with `make docs-serve` (`http://localhost:4173/docs/`).
- **23 Real-World Example Apps** (isolated in [`examples/go.mod`](examples/go.mod) so they stay out of root builds & container images):
  - **[`examples/starter`](examples/starter/main.go)** — Minimal modular REST API starter.
  - **[`examples/timberdesk`](examples/timberdesk/app.go)** — Multi-Tenant SaaS Helpdesk & Billing Platform (SQLite ORM, Passport, CQRS/Sagas, WSGateway, Storage, Mail, Notify, Flags, i18n, Webhooks, GraphQL, Observe).
  - **[`examples/timberops`](examples/timberops/app.go)** — Distributed AI Knowledge, Durable Workflow, TCP Microservice & MCP Platform.
  - **[`examples/01_ecommerce` – `examples/20_fleet_iot_telemetry`](docs/14-examples.md)** — 20 domain apps covering FinTech Ledgers, CRM, Project Trackers, Bookings, URL Shorteners, Feature Flag Planes, Webhook Relays, Realtime Chat, TCP+gRPC API Gateways, SSR CMS, Encrypted S3/Local Vaults, Event Ticketing, LMS, Healthcare RLS Clinics, AI Support Agents, RAG/MCP Hubs, Streaming ETL, OAuth2 PKCE SSO, and IoT Telemetry.
  - Run all 23 example suites with: `cd examples && go test -race ./...`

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
| `storage` | Unified Laravel-style multi-disk File Storage (`Disk`, `Manager`, `storage.Module`) with `MemoryDisk`, `LocalDisk`, and zero-dependency pure-Go AWS SigV4 `S3Disk` (S3 / Cloudflare R2 / MinIO + Presigned GET/PUT URLs) |
| `mail` | Transactional Mail (`Mailer`, `mail.Module`) with pure-Go `SMTPDriver` (TLS/STARTTLS + MIME attachments), `ResendDriver`, `html/template` `SendTemplate`, async `SendQueued`/`QueueHandler`, and `FakeDriver` for test assertions |
| `notify` | Multi-channel Notifications (`Dispatcher`, `notify.Module`) fanning out concurrently across `MailChannel`, `DatabaseChannel` (`InboxStore` unread/read tracking), `WebhookChannel` (Slack/Discord), and `RealtimeChannel` (`WSGateway`) |
| `cqrs` | Pure-Go `@nestjs/cqrs`: type-safe generic `CommandBus` & `QueryBus` with middleware, `AggregateRoot` staged domain events, reactive `SagaBus` (`OnSaga`), and `cqrs.Module()` |
| `flags` | Scoped Feature Flags (Laravel Pennant equivalent) with `MemoryStore` & `RedisStore`, deterministic FNV-1a percentage rollouts, `AllowKeys`/`DenyKeys` overrides, dynamic resolvers, `flags.Guard`, and `flags.Module` |
| `i18n` | Localization & pluralization (`Bundle`, `LoadFS` JSON/YAML, `Accept-Language` q-value & `?lang=` middleware, `{var}`/`:var` interpolation, `TN` pluralization, `i18n.Module`) |
| `testing` | `foresttest.New`, NestJS-style `OverrideValue` / `OverrideProvider`, fluent HTTP assertions |
| `e2e` | Pure-Go live-TCP & agentic E2E testing framework: real HTTP server & `Remote()` mode, cookie jars, JWT/API-key personas, JSONPath & golden snapshots, HTML title checks, GraphQL client, RFC 6455 WebSocket & SSE clients, `Eventually` async polling, multi-step `Scenario` with JUnit XML/JSON reports, concurrent `LoadTest` (p50/p95/p99), **hybrid AI `agent.Act`/`agent.Assert`/`agent.Explore` with zero-LLM deterministic replay cache, strict-cache CI mode, self-healing, Go test exporter, and E2E MCP server** |
| `config` | YAML/JSON + `.env` + env var loading with `${VAR:-default}` expansion, typed validated structs, `RegisterAs` namespaced configs, `ConditionalModule`, and `config.Module[T]` |
| `schedule` | General-purpose `@nestjs/schedule` task scheduler: `Cron`, `Every` (`@Interval`), `After` (`@Timeout`), `WithoutOverlapping`, `Pause`/`Resume`, `RunNow`, tracing, and `schedule.Module` |
| `httpclient` | Injectable typed outbound HTTP client (`Get[Res]`, `Post[Req, Res]`, `Put`, `Patch`, `Delete`) with exponential backoff retries, request/response interceptors, and automatic W3C `traceparent` tracing |
| `auth` | Pure-Go Passport alternative (`Passport`, `PassportModule`, `AuthGuard`/`OptionalAuthGuard` multi-strategy fallback, `LocalStrategy`, `JWTStrategy` with composable extractors, `APIKeyStrategy`, `SessionStrategy`, OAuth2 + PKCE S256 social login with Google/GitHub/Discord presets, `RefreshTokenManager` rotation & reuse detection), HS256 & asymmetric Ed25519 (EdDSA) JWT, OIDC/JWKS (`OIDCGuard`), encrypted `HttpOnly` Cookie Sessions (`SessionManager`), Basic & Optional JWT guards, PBKDF2-HMAC-SHA256 password hashing, AES-256-GCM `Cipher` with key rotation, HMAC, `RolesGuard`, `ScopesGuard`, CASL-style `Ability`/`PolicyGuard`, and `RedisRateLimitStore` |
| `events` | In-process typed EventEmitter / PubSub with wildcard topics and graceful async drain |
| `cache` | Bounded LRU `MemoryStore`, distributed `RedisStore`, L1+L2 `TieredStore`, singleflight stampede-protected `Remember[T]`, cache tags (`SetWithTags`/`InvalidateTag`), `WithNamespace`, `Stats()`, and configurable HTTP `CacheInterceptor` |
| `db` & `postgres` | PostgreSQL `pgxpool`, transaction-in-context (`WithTx`), advisory-locked SQL migrations, versioned state store |
| `orm` | Pure-Go Drizzle + Prisma 8 + TypeORM-class generic ORM: type-safe `Col[T]` expressions, real SQL Foreign Keys, `Omit`, offset & cursor pagination, nested `Preload`/`PreloadWith` (`HasMany`, `HasOne`, `BelongsTo`, `ManyToMany`), Go 1.23+ `iter.Seq2` `Stream`/`StreamBatches`, reusable `Scope[T]`/`WithScopes`, Model `Factory[T]` (`Make`/`State`/`CreateMany`), runtime `BudgetMiddleware` & `LintMiddleware` guardrails, native `pgvector` (`orm.Vector`, cosine/L2/IP search, HNSW/IVFFlat DDL), SHA-256 `DataContract` (`contract.json`) & live DB `VerifyContract`, declarative PostgreSQL `RLSPolicy` & `WithRLS`, read/write replica splitting, multi-DB `ConnectionsModule` + `ForFeatureNamed`, `.Cache(ttl)`, optimistic locking (`orm:"version"`), multi-row `CreateBatch`, `Upsert`, atomic `Increment`/`Decrement`, soft deletes, JSON columns, hooks, SQL `SAVEPOINT` nested transactions, `QueryMiddleware`, `Ping`/`Seed`, schema diff + transactional `Migrator`, and `orm.Module` + `orm.ForFeature[T]()` DI |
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
| `eval` | Dataset evaluations, exact & LLM-judge graders, and regression gates |
| `mcp` | MCP Server & Client, gateway mode, `toolhub`, sandboxed JS `codemode`, `customtools`, `foresttools`, and MCP project scaffolding |
| `connect` & `workspace` | Managed OAuth/API-key/MCP connectors and filesystem-first durable agent workspaces |

---

## CLI

The `forest` CLI scaffolds apps and NestJS-style feature resources:

```bash
forest new my-api                 # Scaffold a complete modular Forest app
forest dev                        # Pure-Go live reload watcher & auto-rebuild
forest routes                     # List all HTTP routes across controllers (route:list)
forest test --race                # Run unit & E2E tests (supports --e2e)
forest info                       # Display Forest, Go runtime, and module info
forest g module users             # Generate users_module.go, users_controller.go, users_service.go
forest g entity product           # Generate ORM entity + typed Col[T] handles + RepositoryModule
forest g resolver catalog         # Generate code-first GraphQL Resolver (Query + Mutation)
forest g microservice billing     # Generate Microservice RPC + EventPattern handler
forest g controller orders        # Generate a typed HTTP controller
forest g service billing          # Generate an injectable service provider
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
