# 24 Example Applications

Pick a running application to study. Each example has an entry point and tests in the examples module. The database, message transport and external services vary by example. Several use in-memory implementations or local stand-ins so you can follow a request without service credentials.

For a tested account directory you can reuse in an application, see the [SQLite SDK account walkthrough](/docs/sdks/identity-providers). Run its HTTP tests with `go test -race ./sdkaccounts` from `examples`.

---

## 1. Isolated `examples/go.mod` Setup

All 24 examples share `examples/go.mod`. Run commands from `examples` so Go picks up that module and its local replacement for Forest.

```go
module github.com/nuulabhq/goforest/examples

go 1.26.0

require (
	github.com/nuulabhq/goforest v0.1.0
	modernc.org/sqlite v1.64.0
)

replace github.com/nuulabhq/goforest => ..
```

The local `replace` points to the parent checkout. It overrides the placeholder version in `require`. From `examples/`, verify this with `go list -m github.com/nuulabhq/goforest` and look for `=> ..`.

Installing Forest in a new project leaves example-only dependencies such as `modernc.org/sqlite` in this separate module. The root Docker build excludes the examples. To explore the applications, return to the repository root before running the commands below.

---

## 2. Running, Testing & Benchmarking Examples

```bash
# Run any individual example app
(cd examples && go run ./trailshop)
(cd examples && go run ./starter)
(cd examples && go run ./timberdesk)
(cd examples && go run ./timberops)
(cd examples && go run ./01_ecommerce)

# Run the full test suite across all 24 apps with race detection
(cd examples && go test -race ./...)
# Or from repo root:
make test-examples

# Run a single example's E2E test verbosely
(cd examples && go test -v -race ./timberdesk/...)

# Run the flagship benchmarks (TimberDesk & TimberOps)
make bench

# Run the benchmarks provided by the example apps
(cd examples && go test -run=^$ -bench=. -benchmem ./...)
```

---

## Start with one route

Run [TrailShop](/examples/trailshop) twice. Compare a single handler with a catalog and an orders module that share one price list. Follow the [step-by-step walkthrough](/docs/architecture-di/first-module) to keep the product endpoint working while adding quotes.

| Directory | App Name | Domain | Key Forest Packages & Features |
| --- | --- | --- | --- |
| `examples/trailshop` | **TrailShop** | One product route grows into a shop with order quotes | Direct routing, optional modules, strict imports, test overrides |

## 3. Core & Flagship Reference Apps (3 Apps)

[Trace a TimberDesk ticket](/docs/examples/timberdesk) through two tenants and a cached read.

| Directory | App Name | Domain | Key Forest Packages & Features |
| --- | --- | --- | --- |
| `examples/starter` | **Forest Starter** | Minimal modular REST API | `auth`, `cache`, `events`, `metrics`, `queue`, `trace`, `workflow`, typed `Handle[Req, Res]`, OpenAPI 3.1 |
| `examples/timberdesk` | **TimberDesk** | Multi-Tenant SaaS Helpdesk & Billing Platform | `orm` (SQLite + `Preload`), `auth` (Passport + RBAC + JWT), `cqrs` (Commands/Queries/Sagas), `WSGateway` (`presence-*`), `storage`, `mail`, `notify`, `flags`, `i18n`, `webhook`, `graphql` + `UseDataLoader`, `cache`, `metrics`, `observe`, `e2e` |
| `examples/timberops` | **TimberOps** | Distributed AI Knowledge, Durable Workflow, Microservice & MCP Platform | `ai`, `core`, `rag`, `workflow` (multi-step durable), `microservice` (multiplexed TCP RPC + events), `mcp` (Server & Client), `queue`, `schedule`, `orm`, `metrics`, `trace`, `observe`, `e2e` |

---

## 4. 20 Production Domain Apps (`01` – `20`)

Follow [a refund approval](/docs/examples/refund-approval) or [a batch of 25 events](/docs/examples/etl-pipeline) through the application tests.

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
| 19 | `examples/19_social_oauth_hub` | **GroveAuth** | Social OAuth2 and identity. The password reset demo returns the link to the caller. Keep it local. | `auth` (OAuth2 PKCE S256, `RefreshTokenManager` rotation & reuse detection, CSRF, demo reset links), `mail`, `orm`, `trace`, `observe` |
| 20 | `examples/20_fleet_iot_telemetry` | **EvergreenIoT** | Fleet IoT Telemetry Platform | `cqrs` (command/event ingestion), `events`, `WSGateway` / SSE live alerts, `auth`, `orm`, `trace`, `observe`, `e2e.LoadTest` |

---

## 5. Exploring an Example Locally

Run TimberDesk from the repository root. The following addresses assume its default port and an unset `PORT`.

```bash
cd examples
go run ./timberdesk
```

With TimberDesk running, inspect these endpoints.
- Interactive API Explorer: `http://localhost:8080/docs`
- OpenAPI 3.1 Spec: `http://localhost:8080/openapi.json`
- Observe APM & App Graph UI: `http://localhost:8080/observe`
- GraphQL Playground (on GraphQL-enabled apps): `http://localhost:8080/graphql`
