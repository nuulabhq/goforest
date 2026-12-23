# 23 Real-World Example Apps

Forest ships **23 complete, runnable, E2E-tested example applications** under `examples/`, covering everything from a minimal starter API and two flagship multi-module platforms (`TimberDesk` and `TimberOps`) to 20 production domain blueprints (`01_ecommerce` through `20_fleet_iot_telemetry`).

---

## 1. Isolated `examples/go.mod` Setup

All 23 examples live in their own Go module (`examples/go.mod`) rather than the root `go.mod`:

```go
module github.com/nuulabhq/goforest/examples

go 1.26.0

require (
	github.com/nuulabhq/goforest v0.1.0
	modernc.org/sqlite v1.64.0
)

replace github.com/nuulabhq/goforest => ..
```

Why this matters:
- **Zero dependency bloat for consumers**: Importing `github.com/nuulabhq/goforest` in your app never pulls in example-only drivers such as `modernc.org/sqlite`.
- **Lean production images**: `.dockerignore` excludes `examples/`, keeping root builds and container images small and fast.
- **Self-contained, zero-infra local runs**: Because the examples use pure-Go SQLite (`modernc.org/sqlite`) and Forest's in-memory defaults, every single app boots and passes live-TCP E2E tests without Docker Compose or external databases.

---

## 2. Running, Testing & Benchmarking Examples

```bash
# Run any individual example app
cd examples && go run ./starter
cd examples && go run ./timberdesk
cd examples && go run ./timberops
cd examples && go run ./01_ecommerce

# Run the full E2E test suite across all 23 apps with race detection
cd examples && go test -race ./...
# Or from repo root:
make test-examples

# Run a single example's E2E test verbosely
cd examples && go test -v -race ./timberdesk/...

# Run the flagship benchmarks (TimberDesk & TimberOps)
make bench

# Run benchmarks across all 23 example apps
cd examples && go test -run=^$ -bench=. -benchmem ./...
```

---

## 3. Core & Flagship Reference Apps (3 Apps)

| Directory | App Name | Domain | Key Forest Packages & Features |
| --- | --- | --- | --- |
| `examples/starter` | **Forest Starter** | Minimal modular REST API | `auth`, `cache`, `events`, `metrics`, `queue`, `trace`, `workflow`, typed `Handle[Req, Res]`, OpenAPI 3.1 |
| `examples/timberdesk` | **TimberDesk** | Multi-Tenant SaaS Helpdesk & Billing Platform | `orm` (SQLite + `Preload`), `auth` (Passport + RBAC + JWT), `cqrs` (Commands/Queries/Sagas), `WSGateway` (`presence-*`), `storage`, `mail`, `notify`, `flags`, `i18n`, `webhook`, `graphql` + `UseDataLoader`, `cache`, `metrics`, `observe`, `e2e` |
| `examples/timberops` | **TimberOps** | Distributed AI Knowledge, Durable Workflow, Microservice & MCP Platform | `ai`, `core`, `rag`, `workflow` (multi-step durable), `microservice` (multiplexed TCP RPC + events), `mcp` (Server & Client), `queue`, `schedule`, `orm`, `metrics`, `trace`, `observe`, `e2e` |

---

## 4. 20 Production Domain Apps (`01` – `20`)

| # | Directory | App Name | Domain | Key Forest Packages & Capabilities |
| --- | --- | --- | --- | --- |
| 01 | `examples/01_ecommerce` | **TimberCart** | Multi-Vendor E-Commerce | `orm`, `cache`, `cqrs`, `mail`, `webhook` (signed payment callbacks), `observe` |
| 02 | `examples/02_fintech_ledger` | **OakLedger** | Double-Entry Banking & Transfers | `orm` (transactional ledger & optimistic locking), `auth` (Ed25519 EdDSA JWT), `observe` |
| 03 | `examples/03_crm_pipeline` | **PineCRM** | B2B Sales Pipeline | `orm`, `graphql` + `UseDataLoader`, `auth`, CSV export streaming, `observe` |
| 04 | `examples/04_project_tracker` | **BirchBoard** | Issue & Sprint Tracker | `orm` (`ManyToMany` + `Preload`), `notify` (multi-channel), `mail`, `i18n`, `observe` |
| 05 | `examples/05_booking_platform` | **CedarStay** | Property & Appointment Booking | `orm` (overlap checks), `flags`, `schedule`, `storage`, `observe` |
| 06 | `examples/06_url_shortener` | **TwigLink** | High-Throughput URL Shortener | `cache` (hot redirect caching), `queue` (async click analytics), `orm`, `metrics`, `trace`, `observe` |
| 07 | `examples/07_feature_flag_service` | **CanopyFlags** | Feature Flag Control Plane | `flags` (FNV-1a rollouts, overrides, guards), `auth`, `webhook` (change notifications), `orm`, `metrics`, `trace`, `observe` |
| 08 | `examples/08_webhook_relay` | **BarkHook** | Signed Webhook Relay & Fan-Out | `webhook` (`VerifyInterceptor`, `MemoryDedupeStore`, outbound `Dispatcher` retries & audit log), `orm`, `metrics`, `trace`, `observe` |
| 09 | `examples/09_realtime_chat` | **HollowChat** | Realtime Team Chat | `WSGateway` (rooms, `private-*`/`presence-*` auth), `orm` (cursor pagination), `storage` (attachments), `metrics`, `trace`, `observe` |
| 10 | `examples/10_api_gateway` | **ForestEdge** | Multi-Protocol API Gateway | `microservice` (TCP + gRPC backends), `httpclient` (retried HTTP upstreams + `traceparent`), `metrics`, `trace`, `observe` |
| 11 | `examples/11_cms_blog` | **MossCMS** | Headless & SSR Blog CMS | `forest.ViewEngine` (SSR HTML templates), `graphql`, `cache`, `orm` |
| 12 | `examples/12_doc_vault` | **RedwoodVault** | Encrypted Document Vault | `auth` (AES-256-GCM `Cipher` encryption at rest), `storage` (`LocalDisk` + signed download URLs), `orm` |
| 13 | `examples/13_event_ticketing` | **SpruceTix** | Live Event Ticketing & Reservations | `orm` (optimistic locking seat inventory), `mail` (ticket confirmation), signed URLs |
| 14 | `examples/14_lms_courses` | **AlderLearn** | Learning Management System | `orm` (nested `Preload` courses/lessons/quizzes), `auth`, `SerializeInterceptor` (`serialize:"-"`) |
| 15 | `examples/15_healthcare_clinic` | **WillowCare** | Multi-Tenant Healthcare Clinic | `orm` (PostgreSQL RLS policy contract + clinic isolation), `auth` (encrypted clinical notes), `i18n` |
| 16 | `examples/16_ai_support_agent` | **LumberBot** | AI Support & Refund Approval Agent | `ai` (guardrails + streaming SSE), `rag`, `workflow` (`AwaitApproval` human-in-the-loop refunds), `orm`, `trace`, `observe` |
| 17 | `examples/17_doc_intelligence` | **SequoiaRAG** | Enterprise Document Intelligence & MCP Hub | `rag` (chunking + semantic search), `mcp` (typed tool server + client), `orm`, `trace`, `observe` |
| 18 | `examples/18_data_etl_pipeline` | **TimberETL** | Streaming Data ETL Pipeline | `orm` (`StreamBatches` Go `iter.Seq2` NDJSON export), `queue`, `workflow`, `schedule`, `metrics`, `trace`, `observe` |
| 19 | `examples/19_social_oauth_hub` | **GroveAuth** | Social OAuth2 & Identity Hub | `auth` (OAuth2 PKCE S256, `RefreshTokenManager` rotation & reuse detection, CSRF, password reset), `mail`, `orm`, `trace`, `observe` |
| 20 | `examples/20_fleet_iot_telemetry` | **EvergreenIoT** | Fleet IoT Telemetry Platform | `cqrs` (command/event ingestion), `events`, `WSGateway` / SSE live alerts, `auth`, `orm`, `trace`, `observe`, `e2e.LoadTest` |

---

## 5. Exploring an Example Locally

Every app registers OpenAPI 3.1 documentation (`/docs`, `/openapi.json`), health checks (`/health`, `/ready`), and (where mounted) the live Observe dashboard (`/observe`):

```bash
cd examples
go run ./timberdesk
```

Then open:
- Interactive API Explorer: `http://localhost:8080/docs`
- OpenAPI 3.1 Spec: `http://localhost:8080/openapi.json`
- Observe APM & App Graph UI: `http://localhost:8080/observe`
- GraphQL Playground (on GraphQL-enabled apps): `http://localhost:8080/graphql`

---

**Previous**: [CLI & Deployment](13-cli-deployment.md) · **Start Over**: [Getting Started](01-getting-started.md)
