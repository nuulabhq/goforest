# Add a feature to a generated project

Follow a request from the generated application into a service, add a users endpoint and prove which routes the application actually exposes.

## Generate the starting project

Use the [v0.6.1 CLI](/docs/cli-deployment#1-installing-the-forest-cli) for the layout below. Start in a directory where `timber-api` doesn't exist. If you already have the service from [Getting Started](/docs/getting-started#scaffold-a-new-application), continue in its root directory with the next section. Leave any existing `modules/users` files in place.

```bash
forest new timber-api --module example.com/timber-api
cd timber-api
go mod tidy
go test ./...
go run .
```

The service reads `PORT` from the process environment and defaults to 8080. The older v0.5.0 CLI generates a smaller application without the console or tests. When using that version, run `go get github.com/nuulabhq/goforest@v0.5.0` inside the project before `go mod tidy` to correct its older dependency.

In another terminal, request `curl -i http://127.0.0.1:8080/api/greetings/Timber`. Expect a greeting with status 200. Change the name to `T` and expect 422. The controller validates a minimum name length before passing it to the service. Stop the server with **Ctrl+C** before changing the project.

## Find the right file for each change

The greeting package keeps a controller, service and module in one Go file. To see those responsibilities split across files, generate a second feature from the project root. Run the first line only if the feature is new. The current CLI refuses to replace existing resource files.

```bash
forest g module users
forest routes --dir modules/users
```

```text
timber-api/
├── .env.example
├── .gitignore
├── README.md
├── api_test.go
├── console.go
├── console_test.go
├── go.mod
├── go.sum
├── jobs.go
├── main.go
├── modules/
│   ├── greeting/
│   │   └── greeting.go
│   └── users/
│       ├── users_controller.go
│       ├── users_module.go
│       └── users_service.go
└── scheduler.go
```

The default starter shares one executable between HTTP and the [application console](/docs/cli-deployment/application-commands). With no arguments, `main.go` starts the web server. With `go run . commands greet --name Cedar`, it runs a command in `console.go`, prints `Hello, Cedar!` and exits. Queue workers use `jobs.go` and scheduled commands use `scheduler.go`.

[Starter options](/docs/cli-deployment/starter-options) add files only when needed. A database adds `database.go` and `migrations.go` for the [trails endpoint and migrations](/docs/cli-deployment/database-commands). Authentication adds `auth.go`, tests and private local credentials in `.env`. A frontend adds `website.go` and `web/`. Docker adds `Dockerfile`, `compose.yaml` and `.dockerignore`.

Read the generated files in the order a request will need them.

1. `users_module.go` registers `NewUsersService` as a provider and `NewUsersController` as a controller constructor. Its `Module` function is the entry point for the application.
2. `users_controller.go` declares the `/users` prefix, registers `GET /` and builds the JSON object containing `items`.
3. `users_service.go` returns an empty slice from `FindAll`. This is where you can add a repository dependency later. Keep the JSON envelope in the controller so a command or background job can reuse the service.

`forest routes` scans Go declarations. The entry for `GET /` identifies where the handler is defined. The running application also needs a registered module and the correct prefixes.

## Connect the feature

Look for `REGISTER main.go` in the generator output. The CLI reads the import prefix from `go.mod` and updates `main.go` when it finds one `forest.New` call with an inline `[]*forest.Module{...}` list. Check for the users import and `users.Module()`. If both are present, run the service as it stands.

**Manual registration.** Use this path with the older v0.5.0 CLI, after `forest g module users --no-register`, or if the generator asks you to register the module yourself. Keep the generated files. Add any missing import and module entry to the existing application.

1. Import `"example.com/timber-api/modules/users"` in `main.go`. Substitute your own module path if it differs.
2. Add `users.Module(),` next to `greeting.Module(),` in the module list passed to [forest.New](/reference/forest#New). Keep the other modules and options.
3. Run `gofmt -w main.go` after editing.

Start the server with `go run .`. In another terminal run `curl -i http://127.0.0.1:8080/api/users`. The global `/api`, controller prefix `/users` and local root route combine to give that URL. Expect `200 OK` and `{"items":[]}`. Visit `/docs` to see the registered operations.

## Return a real user

Edit `modules/users/users_service.go`. Keep the generated constructor and replace `FindAll` with an implementation that returns one user. First inspect the method signature in your generated project.

```bash
go doc ./modules/users UsersService.FindAll
```

Here is the entire replacement file for the generated `[]string` service.

```go
package users

type UsersService struct{}

func NewUsersService() *UsersService {
	return &UsersService{}
}

func (s *UsersService) FindAll() []string {
	return []string{"Ada"}
}
```

After restarting, `curl -sS http://127.0.0.1:8080/api/users` returns `{"items":["Ada"]}`. The controller still owns the `items` key. Change the return value back to `[]string{}` for the empty-list check below.

## Protect the public shape

Use a small test to decide how a caller will see an empty result. This standalone version reproduces the controller contract without importing your local generator output. Save it as `layout_test.go` in an empty subdirectory of your module. From that directory run `go mod tidy`, then `go test -v layout_test.go`.

```go
package example_test

import (
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
)

type UsersController struct{}

func (UsersController) Prefix() string { return "/users" }

func (UsersController) Routes(r *forest.Router) {
	r.GET("/", func(c *forest.Ctx) error {
		return c.OK(map[string]any{"items": []string{}})
	})
}

func TestUsersContract(t *testing.T) {
	users := forest.NewModule("users").Controllers(UsersController{})
	app := forest.New([]*forest.Module{users}, forest.WithGlobalPrefix("/api"))
	api := e2e.Start(t, app)
	api.Get("/api/users").Do().ExpectOK().ExpectJSONLen("$.items", 0)
	api.Get("/users").Do().ExpectStatus(404)
	api.Get("/health").Do().ExpectOK()
}
```

For a permanent test in the generated project, move the file to `modules/users/layout_test.go`. Change the package to `users_test`, import `"example.com/timber-api/modules/users"`, delete the sample controller and replace the local `users := ...` assignment with `feature := users.Module()`. Pass `[]*forest.Module{feature}` into `forest.New`. The E2E package brings in additional test dependencies. From the project root, refresh the module files and then exercise the generated provider and controller together.

```bash
go mod tidy
go test -mod=readonly ./...
```

Try returning a nil slice in `FindAll`. Go encodes it as `null`, so the array length expectation should fail. Restore the empty slice and rerun the test. That simple check prevents a change in the service from quietly breaking clients that iterate over `items`.

The feature test wires its own module list. Keep a separate smoke test against the running binary to detect a missing `users.Module()` in `main.go`.

## Grow the feature

When two consumers need the same repository, give it one owner and import that module into both features. [Modules](/docs/architecture-di/modules) shows how to check ownership, and [HTTP tests](/docs/testing-e2e/http-tests) shows how to replace an external dependency during a test.
