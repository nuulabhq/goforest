# Getting Started with Forest

Forest is a full-stack Go application framework with built-in AI tools. Start with a single HTTP route in one file. You can add a database, background jobs or AI agents as your service grows.

This example uses the published Go package directly. You can leave the CLI and feature modules for later. Already have a server? [Move one route from Chi, Gin, Echo or Fiber](/docs/getting-started/router-migration).

## Your first HTTP response

Build a greeting endpoint with two inputs. The path supplies a name and an optional query parameter changes the greeting. You need Go 1.26.0 or later and a terminal. Start outside any existing Go project.

```bash
mkdir greeting
cd greeting
go mod init example.com/greeting
go get github.com/nuulabhq/goforest@v0.8.0
```

Save this as `main.go`. The import path ends in `goforest`, and the package declares its name as `forest`.

```go
package main

import (
	"log"

	"github.com/nuulabhq/goforest"
)

type GreetReq struct {
	Name   string `path:"name" validate:"required,min=2"`
	Format string `query:"format" default:"short" validate:"oneof=short loud"`
}

type GreetRes struct {
	Message string `json:"message"`
}

func greet(_ *forest.Ctx, req GreetReq) (GreetRes, error) {
	word := "Timber"
	if req.Format == "loud" {
		word = "TIMBER"
	}
	return GreetRes{Message: word + ", " + req.Name + "!"}, nil
}

func main() {
	app := forest.New(nil, forest.WithOpenAPI(forest.OpenAPIConfig{Title: "Timber API"}))
	app.Router().GET("/api/greetings/:name", forest.Handle(greet))
	if err := app.Listen("127.0.0.1:8080"); err != nil {
		log.Fatal(err)
	}
}
```

```bash
go mod tidy
go run .
```

Leave the server running. Open a second terminal and send the first request.

```bash
curl -sS http://127.0.0.1:8080/api/greetings/Gopher
```

```json
{"message":"Timber, Gopher!"}
```

### Choose how to serve the app

Keep `app.Listen` for this tutorial. Its Go HTTP server supports streaming, server-sent events and WebSocket upgrades. To keep control of an existing Go server, use the Forest app as its `http.Handler` and manage startup and shutdown explicitly.

The [HTTP engine guide](/docs/http-controllers/http-engines) explains TLS, HTTP/2 and running multiple listeners from one app in the current checkout. The optional fast engine buffers complete HTTP/1.1 requests and responses. Test it on bounded JSON routes with realistic body sizes. On v0.8.0 keep the default server because the optional engine's request framing fix is still unreleased.

### Follow one request

```mermaid
flowchart TD
    A["GET /api/greetings/Gopher"] --> B["Bind name and format"]
    B --> C{"Valid input?"}
    C -->|Yes| D["Call greet"]
    C -->|No| E["422 with field and rule"]
    D --> F["200 with JSON"]
```

1. The router matches `GET /api/greetings/Gopher` to the pattern ending in `:name`.
2. [Handle](/reference/forest#Handle) reads `Gopher` into `Name`, sets the missing `Format` to `short` and validates both fields.
3. `greet` returns a Go value. Forest writes a JSON response using the key from `json:"message"`.

Change one input at a time. The second request below should stop **before** the call to `greet`.

```bash
curl -sS 'http://127.0.0.1:8080/api/greetings/Gopher?format=loud'
# {"message":"TIMBER, Gopher!"}

curl -i http://127.0.0.1:8080/api/greetings/A
# HTTP/1.1 422 Unprocessable Entity
```

Look in `details[0]` for `field: "name"` and `rule: "min"`. Now use a valid name with `?format=quiet`. The status stays at 422 and the failed rule changes to `oneof` on `format`. Inspect the parameters in the [local API explorer](http://127.0.0.1:8080/docs) or [OpenAPI document](http://127.0.0.1:8080/openapi.json).

Press **Ctrl+C** to stop the service. You can [build a complete trail log](/docs/learn), [split this handler into a module](#minimal-app-walkthrough) or [generate a second project](#scaffold-a-new-application).

## Prerequisites

Check the active toolchain with `go version`. These examples use **Forest v0.8.0** and require **Go 1.26.0 or later**. The commands use a POSIX shell and `curl`. You can also visit the GET endpoints in your browser.

## Installation

For a version and environment check, [install Forest and verify the selected module](/docs/getting-started/install).

If you have an existing Go project, run this in the folder with your `go.mod`.

```bash
go get github.com/nuulabhq/goforest@v0.8.0
```

Already using `net/http`? [Mount Forest on your existing mux](/docs/learn#use-an-existing-go-server) to add just the routes you want. You can continue to run and test the project with the Go toolchain.

Install the v0.8.0 CLI to use the interactive project wizard. It creates a project with the matching Forest dependency.

```bash
go install github.com/nuulabhq/goforest/cmd/forest@v0.8.0
command -v forest
forest new --help
```

Look for `new [name]` and `--database`. If your shell cannot find `forest`, add the directory printed by `go env GOBIN` to your `PATH`. If it prints nothing, Go normally installs binaries in `$(go env GOPATH)/bin`. You can also [build a local binary without installing it](/docs/cli-deployment#start-with-the-project-wizard).

If you see a required name in `forest new --help`, run `command -v forest` and `forest version` to check whether an older CLI is first on your path.

## Scaffold a New Application

Start in a directory where `timber-api` doesn't already exist. Choose one way to create your greeting service.

**Create and test with one command.** Run `forest new timber-api --module example.com/timber-api --verify`. This creates the project, resolves its dependencies and runs its tests with workspace overrides disabled. For Vue, React or [Noxid](/docs/cli-deployment/starter-options#build-a-noxid-app), it also installs and builds the frontend using pnpm. If a check fails, the files remain in place. After success, run `cd timber-api` and `go run .`. Continue with [one service from prototype to production](/docs/getting-started/small-to-enterprise).

**Guided setup.** Run [`forest new`](/docs/cli-deployment#start-with-the-project-wizard). Select the HTTP API, enter `timber-api` as the name and `example.com/timber-api` as the module. Accept port `8080`, choose `none` for the database, authentication and frontend, and decline Docker. Review the summary and press **Enter** to create the project. See [starter options](/docs/cli-deployment/starter-options) to customize those choices.

**Scripted setup.** Supply the name and Forest generates the project without prompts.

```bash
forest new timber-api --module example.com/timber-api
```

For a one-off run without installing the CLI, use `go run github.com/nuulabhq/goforest/cmd/forest@v0.8.0 new timber-api --module example.com/timber-api` in place of the scripted command.

**Run an unverified starter.** The wizard and scripted command without `--verify` leave dependency installation to you.

```bash
cd timber-api
go mod tidy
go test ./...
go run .
```

Use a second terminal to exercise the generated route. The server defaults to port 8080. If you have set `PORT`, use that value.

```bash
curl -sS http://127.0.0.1:8080/api/greetings/Gopher
```

```json
{"message":"Timber, Gopher! Welcome to Forest."}
```

Change `Gopher` to `A` and use `curl -i` to inspect the status. You should see `422` because the controller requires at least two characters.

### Start the Dev Server with Live Reload

Stop `go run .` with **Ctrl+C**. From `timber-api`, use the [installed CLI](#installation) to rebuild when a source file changes.

```bash
forest dev
```

Change the greeting in `modules/greeting/greeting.go` and repeat the request. The watcher rebuilds on changes to `.go`, `.html`, `.yaml`, `.yml`, `.json` and `.env` files. To watch only selected extensions, run `forest dev --target . --watch . --interval 300ms --ext .go,.html,.env`.

## Recommended Project Layout

Follow [the project layout walkthrough](/docs/getting-started/project-layout) to see how these packages work together.

Here is the default HTTP API from the v0.8.0 CLI after `go mod tidy`. Go adds `go.sum` when it resolves dependencies.

```text
timber-api/
├── .env.example
├── .gitignore
├── AGENTS.md
├── README.md
├── api_test.go
├── console.go
├── console_test.go
├── go.mod
├── go.sum
├── jobs.go
├── main.go
├── modules/
│   └── greeting/
│       └── greeting.go
└── scheduler.go
```

| File | Where to start |
| --- | --- |
| `README.md`, `.env.example` | Read the setup steps for your starter. Set `PORT` in the process environment to override the HTTP port. |
| `go.mod` | Check the module path used by imports and the selected Forest version. |
| `main.go` | Follow `greeting.Module()`, the global `/api` prefix and OpenAPI configuration. |
| `modules/greeting/greeting.go` | Find the service constructor, controller and `GET /:name` route under `/greetings`. |
| `api_test.go`, `console_test.go` | Run `go test ./...` to check the greeting route and console behavior. |
| `console.go`, `jobs.go`, `scheduler.go` | Try `forest commands greet --name Cedar` and explore [commands, queues and schedules](/docs/cli-deployment/application-commands). |

If you chose a database, follow the [migration and seed walkthrough](/docs/cli-deployment/database-commands) before requesting `/api/trails`.

The final address combines the application prefix, the controller prefix and the route pattern into `/api/greetings/:name`. The built-in [API explorer](http://127.0.0.1:8080/docs), [OpenAPI JSON](http://127.0.0.1:8080/openapi.json), [liveness](http://127.0.0.1:8080/health) and [readiness](http://127.0.0.1:8080/ready) routes stay at the root.

### Scaffolding Feature Resources

Stop the dev server and run the generator once from the project root. Skip generation if you already created `modules/users`.

```bash
forest g module users
forest routes --dir modules/users
```

The CLI creates a service, controller and module, then prints `REGISTER main.go` when it connects the feature. Check for `users.Module()` in `main.go`. If you chose `--no-register` or saw a manual registration message, [connect the feature](/docs/getting-started/project-layout#connect-the-feature) before continuing.

The scanner reports the local route `GET /`. To check the full address, restart the service with `go run .` and run `curl -sS http://127.0.0.1:8080/api/users` in a second terminal. Expect `{"items":[]}`. Explore [all 12 generators](/docs/cli-deployment#all-12-code-generators-forest-g-ltkindgt-ltnamegt) or [preview the starter files](/playground?tab=cli).

## Minimal App Walkthrough

The `nil` in `forest.New(nil, ...)` means you registered no Forest modules. You can ship that application as it stands. A **Forest module** groups the routes, services and startup code for one feature. You can put many features in the same Go module and deliver them as one executable. [See the same shop before and after adding modules](/docs/architecture-di/first-module).

The first example puts formatting in the HTTP handler. Suppose a scheduled job needs the same greeting. Move the decision into a service that takes two strings. Let the controller translate HTTP inputs into that call.

In the original `greeting` directory, create `greeter/greeter.go`.

```go
package greeter

import "github.com/nuulabhq/goforest"

type GreetReq struct {
	Name   string `path:"name" validate:"required,min=2"`
	Format string `query:"format" default:"short" validate:"oneof=short loud"`
}

type GreetRes struct {
	Message string `json:"message"`
}

type GreeterService struct{}

func NewGreeterService() *GreeterService { return &GreeterService{} }

func (s *GreeterService) Greet(name, format string) string {
	if format == "loud" {
		return "TIMBER, " + name + "!"
	}
	return "Timber, " + name + "!"
}

type GreeterController struct {
	svc *GreeterService
}

func NewGreeterController(svc *GreeterService) *GreeterController {
	return &GreeterController{svc: svc}
}

func (c *GreeterController) Prefix() string { return "/greetings" }

func (c *GreeterController) Routes(r *forest.Router) {
	r.GET("/:name", forest.Handle(func(_ *forest.Ctx, req GreetReq) (GreetRes, error) {
		return GreetRes{Message: c.svc.Greet(req.Name, req.Format)}, nil
	})).Summary("Greet a user by name").Response(422, "Invalid name or format")
}

func GreeterModule() *forest.Module {
	return forest.NewModule("greeter").
		Providers(forest.Provider(NewGreeterService)).
		Controllers(NewGreeterController)
}
```

In `main.go` import `"example.com/greeting/greeter"`. Keep `Listen` and replace the two lines that create the app and register the route with these lines.

```go
app := forest.New([]*forest.Module{greeter.GreeterModule()},
	forest.WithGlobalPrefix("/api"),
	forest.WithOpenAPI(forest.OpenAPIConfig{Title: "Timber API"}),
)
app.Use(forest.Recover(app.Logger()), forest.RequestID())
```

Remove the old `greet` function and its request and response types. Restart with `go run .` and repeat the three requests from [the first example](#your-first-http-response). The URL is still `/api/greetings/:name`. The app owns `/api`, the controller supplies `/greetings` and `Routes` binds `/:name`.

During startup [NewModule](/reference/forest#NewModule) gives Forest the constructors. Forest resolves the `*GreeterService` parameter when constructing the controller. A job can use `greeter.NewGreeterService().Greet("Gopher", "short")` without a router. See [module ownership](/docs/architecture-di/modules) before sharing that service across features.

## Core Design Pillars

| Need | Feature | Where to try it |
| --- | --- | --- |
| Keep related routes and dependencies together | Modules and constructor injection | [Architecture and DI](/docs/architecture-di) |
| Check input and document the request format | Typed handlers, validation tags and OpenAPI | [HTTP controllers](/docs/http-controllers) |
| Introduce a database | Query builders, migrations and document stores | [ORM and data](/docs/orm-data) |
| Keep an existing Go server | Standard `http.Handler` support | [Mount one route family](/docs/learn#use-an-existing-go-server) |

## Best Practices

- Define request types at the HTTP boundary. Give services ordinary Go values so they can also run from jobs or tests.
- Register recovery early in your middleware chain. Test the status and error fields that a client depends on.
- Use [App.Listen](/reference/forest#App.Listen) for a standalone process. It handles startup and graceful shutdown on interrupt or termination.
- Check the generated API document after changing a prefix. Verify the public path with an HTTP request.

## Next Steps

- [Learn by building the trail log](/learn) to combine storage, validation, OpenAPI and an automated test.
- [Explore the starter application](/examples/starter) to see how a service grows into multiple files and tests.
- [Troubleshoot a failure](/docs/troubleshooting) if a command fails or a route returns an unexpected status.
