# Getting Started with Forest

**Forest** is a modular, pure-Go application and AI framework designed to bring **NestJS architecture**, **Fastify schema-driven speed**, and **Laravel developer experience** to Go — without code generation, reflection bloat at runtime, or external runtime dependencies.

> **Why Forest?** Go excels at single static binaries, low latency, and concurrency, yet most Go web toolkits stop at routing. Forest provides a complete modular architecture: dependency injection, a predictable request pipeline, typed DTO binding and validation, auto-generated OpenAPI 3.1 docs, a generic ORM, code-first GraphQL, pure-Go Passport auth, microservices, durable workflows, and native AI/MCP tooling.

---

## Core Design Pillars

| Pillar | Inspired By | What You Get in Forest |
| --- | --- | --- |
| **Modular Architecture & DI** | NestJS | `Module`s with `Providers`, `Controllers`, `Imports`, `Exports`, constructor auto-wiring, interface bindings, scopes, and lifecycle hooks |
| **Typed Handlers & OpenAPI** | Fastify | Generic `Handle[Req, Res]`, automatic `path`/`query`/`header`/`json` binding, `422` validation errors, `/openapi.json`, and interactive `/docs` |
| **Batteries-Included DX** | Laravel | Pure-Go CLI (`forest new`, `forest dev`, `forest g`), ORM with factories/scopes/migrations, Storage, Mail, Notifications, Signed URLs, and fluent testing |
| **100% Pure Go** | Go stdlib | Compiles into a single static binary with zero CGO requirements and standard `net/http` compatibility |

---

## Prerequisites

- **Go 1.24+** (Forest targets modern Go generics and `iter.Seq2` iterators; `go.mod` uses Go 1.26)
- Git and a terminal

---

## Installation

Add Forest to an existing Go project:

```bash
go get github.com/nuulabhq/goforest
```

Install the `forest` CLI globally to scaffold apps, run live reload, inspect routes, and generate feature modules:

```bash
go install github.com/nuulabhq/goforest/cmd/forest@latest
```

Verify the installation:

```bash
forest version
```

---

## Scaffold a New Application

Use `forest new` to create a ready-to-run modular Forest project:

```bash
forest new timber-api
cd timber-api
go mod tidy
```

To customize the Go module path in `go.mod`:

```bash
forest new timber-api --module github.com/acme/timber-api
```

### Start the Dev Server with Live Reload

Run `forest dev` for pure-Go automatic rebuilds whenever `.go`, `.html`, `.yaml`, `.yml`, `.json`, or `.env` files change:

```bash
forest dev
```

You can customize the target package, watch directory, polling interval, or watched extensions:

```bash
forest dev --target ./cmd/api --watch . --interval 300ms --ext .go,.html,.env
```

Once running, Forest automatically exposes:

- **Interactive API Docs**: `http://localhost:8080/docs`
- **OpenAPI 3.1 Spec**: `http://localhost:8080/openapi.json`
- **Liveness Probe**: `http://localhost:8080/health`
- **Readiness Probe**: `http://localhost:8080/ready`

---

## Minimal App Walkthrough

Here is a complete, idiomatic Forest application demonstrating a **Service**, a **Prefixed Controller** with typed DTO binding and validation, a **Module**, and the **App** kernel:

```go
package main

import (
	"log"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/events"
	"github.com/nuulabhq/goforest/metrics"
	"github.com/nuulabhq/goforest/trace"
)

// 1. Define typed Request & Response DTOs with binding and validation tags.
type GreetReq struct {
	Name   string `path:"name" validate:"required,min=2"`
	Format string `query:"format" default:"short" validate:"oneof=short loud"`
}

type GreetRes struct {
	Message string `json:"message"`
}

// 2. Write a plain Go service — no framework coupling required.
type GreeterService struct{}

func NewGreeterService() *GreeterService { return &GreeterService{} }

func (s *GreeterService) Greet(name, format string) string {
	if format == "loud" {
		return "TIMBER, " + name + "!"
	}
	return "Timber, " + name + "!"
}

// 3. Build a Controller whose dependencies are auto-wired from DI.
type GreeterController struct {
	svc *GreeterService
}

func NewGreeterController(svc *GreeterService) *GreeterController {
	return &GreeterController{svc: svc}
}

// Prefix mounts all routes in this controller under /greetings.
func (c *GreeterController) Prefix() string { return "/greetings" }

func (c *GreeterController) Routes(r *forest.Router) {
	r.GET("/:name", forest.Handle(func(_ *forest.Ctx, req GreetReq) (GreetRes, error) {
		return GreetRes{Message: c.svc.Greet(req.Name, req.Format)}, nil
	})).
		Summary("Greet a user by name").
		Description("Returns a greeting in short or loud format.")
}

// 4. Group providers and controllers into a feature Module.
func GreeterModule() *forest.Module {
	return forest.NewModule("greeter").
		Providers(forest.Provider(NewGreeterService)).
		Controllers(NewGreeterController)
}

func main() {
	app := forest.New([]*forest.Module{
		events.Module(),
		cache.Module(nil),
		trace.Module(),
		metrics.Module(nil),
		GreeterModule(),
	},
		forest.WithName("timber-api"),
		forest.WithVersion("0.1.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "Timber API",
			Description: "Modular pure-Go API powered by Forest.",
		}),
	)

	// Attach global middleware and interceptors.
	app.Use(
		forest.Recover(app.Logger()),
		forest.RequestID(),
		forest.Helmet(),
		forest.CORS(forest.DefaultCORSConfig()),
		forest.Logger(app.Logger()),
	)
	app.UsePipes(forest.TrimStringsPipe())
	app.UseInterceptors(trace.Interceptor())

	// Starts HTTP server and handles SIGINT / SIGTERM graceful shutdown.
	log.Fatal(app.Listen(":8080"))
}
```

Test it with `curl`:

```bash
curl "http://localhost:8080/api/greetings/Gopher?format=loud"
# {"message":"TIMBER, Gopher!"}

curl "http://localhost:8080/api/greetings/A"
# HTTP 422 Unprocessable Entity
# {"code":"validation_error","details":[{"field":"name","message":"name must be at least 2 characters","rule":"min"}],...}
```

---

## Recommended Project Layout

`forest new` and `forest g` follow a clean feature-module directory structure:

```text
timber-api/
├── go.mod
├── .env.example
├── main.go                    # App wiring, global middleware, Listen()
├── modules/
│   ├── greeting/
│   │   └── greeting.go        # Module, Controller, Service, DTOs
│   └── users/
│       ├── users_module.go    # forest.NewModule("users")
│       ├── users_controller.go
│       ├── users_service.go
│       └── user_entity.go     # ORM model & Col[T] handles
└── test/
    └── e2e_test.go            # Live-TCP E2E or foresttest integration tests
```

### Scaffolding Feature Resources

Generate boilerplate for new features in seconds with `forest g` (alias for `forest generate`):

```bash
forest g module users         # users_module.go, users_controller.go, users_service.go
forest g entity product       # ORM entity + typed Col[T] handles + repository module
forest g resolver catalog     # Code-first GraphQL Resolver (Query + Mutation)
forest g microservice billing # Microservice RPC + EventPattern handler
forest g guard tenant         # Custom forest.Guard
forest g interceptor timing   # Custom forest.Interceptor
forest g job send-email       # Typed queue job payload & handler
forest g workflow onboarding  # Durable multi-step workflow
```

Inspect every HTTP route across your project at any time:

```bash
forest routes
```

---

## Best Practices

1. **Keep services framework-agnostic**: Pass plain Go structs and interfaces into service constructors; let controllers handle HTTP DTOs and `*forest.Ctx`.
2. **Use `forest.New` options consistently**: Enable `WithGlobalPrefix("/api")` and `WithOpenAPI(...)` early so documentation stays in sync with your code.
3. **Register `forest.Recover` first**: Placing `forest.Recover(app.Logger())` at the front of `app.Use(...)` guarantees panics become clean JSON `500` responses handled by your exception filters.
4. **Rely on `app.Listen` for graceful shutdown**: `app.Listen` listens for `SIGINT`/`SIGTERM`, runs `BeforeShutdown`, drains active HTTP requests, and runs `OnModuleDestroy` hooks in reverse dependency order.

---

## Next Steps

- [Architecture & Dependency Injection](02-architecture-di.md) — Modules, DI scopes, lifecycle hooks, request pipeline, and exception filters.
- [HTTP, Controllers & Versioning](03-http-controllers.md) — Routing, typed handlers, validation, versioning, signed URLs, uploads, streaming, views, and OpenAPI.
- [ORM, Migrations & Caching](04-orm-data.md) — Models, Drizzle-style expressions, relations, streaming, pgvector, RLS, migrations, and tiered caching.
- [GraphQL & DataLoader](05-graphql.md) — Code-first GraphQL, subscriptions, concurrent DataLoaders, federation, and security.
- [Security, Auth & Passport](06-security-auth.md) — Pure-Go Passport strategies, OAuth2 PKCE, refresh token rotation, RBAC/CASL, encryption, and throttling.
- [Microservices](07-microservices.md) — Request–Response RPC and wildcard Pub/Sub over Memory, TCP, Redis, and HTTP/2 gRPC.
