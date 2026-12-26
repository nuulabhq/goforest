# Generate and register a feature

Add a permits module to a fresh Forest application. Follow the generated service, controller and module through to a real HTTP response.

## Start from a clean directory

Use the [v0.6.1 CLI](/docs/cli-deployment#1-installing-the-forest-cli). Check `forest generate --help` for `--no-register`. The following commands create a new API and add a permits feature to its module list.

```bash
forest new ranger-api --module example.org/ranger-api
cd ranger-api
go mod tidy
go list -m github.com/nuulabhq/goforest
forest g module permits --dry-run
forest g module permits
```

```text
  CREATE modules/permits/permits_service.go
  CREATE modules/permits/permits_controller.go
  CREATE modules/permits/permits_module.go
  REGISTER main.go
```

The preview prints `WOULD CREATE` for each path and `WOULD REGISTER main.go` for an automatic edit. The output above comes from the second command, which applies the change. The v0.6.1 CLI checks all three output paths before creating files. A second write with the same name fails and preserves your edits. For custom bootstrap code, add `--no-register` to both commands to leave `main.go` untouched.

If you still use the v0.5.0 CLI, upgrade before generating files. That version can replace files and leaves registration to you. To develop against local framework source, see [using a checkout](/docs/upgrading#test-a-local-checkout).

## Read the three generated files

| File under `modules/permits` | Responsibility | First edit to try |
| --- | --- | --- |
| `permits_service.go` | `FindAll` returns an empty string slice. | Return a known permit such as `"day-pass"`. |
| `permits_controller.go` | `Prefix` returns `/permits` and `Routes` registers a GET at `/`. | Change the operation summary shown in OpenAPI. |
| `permits_module.go` | `Module` registers the service provider and controller constructor. | Add another provider when the service starts using a repository. |

Read `main.go` next. With `REGISTER main.go`, the generator has already added the import `"example.org/ranger-api/modules/permits"` and an entry for `permits.Module()`. The import path comes from `go.mod` and the generated directory. Use `--dir internal/features` when generating a different feature to place its files under that directory.

If the CLI prints `Register permits.Module() manually`, it kept the new files but couldn't safely update the module list. This can happen if `main.go` builds the slice in a helper function or has multiple application roots. Follow the [manual registration steps](/docs/getting-started/project-layout#connect-the-feature) with `permits` in place of `users` and the import above. The same steps apply to `--no-register` and the older CLI.

If you only need a controller, `forest g controller access` also creates `AccessService` when it is missing. It leaves an existing service in place. The generated controller expects the service to expose `FindAll`. Register the controller and service in the module that owns them.

Run `go test ./...`. The default tests cover the starter greeting and console. Exercise the new route separately to verify that the running server includes it.

## Prove the module is reachable

From the application directory, start the service on an unused port.

```bash
PORT=8081 go run .
```

In a second terminal, request the route and exported schema.

```bash
curl -i http://localhost:8081/api/permits
curl -fsS http://localhost:8081/openapi.json
```

With the unchanged service you should get HTTP 200 and `{"items":[]}`. If you edited `FindAll`, expect your new value in the array. Check that the OpenAPI paths include the permits route. The global `/api` prefix and controller prefix both contribute to the final address.

## Reuse an existing service

Suppose the cabins team has already written its service and now needs an HTTP endpoint. To try this in the same app, stop the running server and run `forest g service cabins`. In `modules/cabins/cabins_service.go`, change the body of `FindAll` to `return []string{"Cedar Lodge"}`. If your project already has the service, skip that setup.

```bash
forest g module cabins --dry-run
```

```text
  WOULD REUSE modules/cabins/cabins_service.go
  WOULD CREATE modules/cabins/cabins_controller.go
  WOULD CREATE modules/cabins/cabins_module.go
  WOULD REGISTER main.go
```

The v0.6.1 CLI looks for declarations anywhere in the feature package. A custom filename or a constructor in a separate file works. Under [MCP](/docs/cli-deployment/agent-cli), `forest_generate_plan` reports the file declaring the type in `reused_service`. Its `files` array contains only new paths.

```bash
forest g module cabins
forest doctor
go test ./...
PORT=8081 go run .
```

Run `curl -fsS http://localhost:8081/api/cabins` in a second terminal. Expect `{"items":["Cedar Lodge"]}`. The service implementation stays byte-for-byte unchanged.

The generated module expects a concrete, non-generic `CabinsService` type, a `NewCabinsService` function returning `*CabinsService` or `(*CabinsService, error)`, and a `FindAll()` method with one result. Use a non-generic constructor with a fixed set of injected dependencies. Register providers for them before bootstrapping the app.

If a declaration is missing or incompatible, a controller already exists, or declarations conflict across build configurations, generation stops before writing. For a custom signature such as `FindAll(ctx context.Context) ([]Cabin, error)`, keep the service and write a controller that supplies the request context and handles the error. Follow the [manual registration steps](/docs/getting-started/project-layout#connect-the-feature).

## Follow a failed request

- If Go cannot find the package, compare `go list -m` with the import in `main.go` and verify the generated directory name.
- If the process starts but the route returns 404, inspect `main.go` for the module registration. An unused source file can still appear in [the route scanner](/docs/cli-deployment/development).
- If construction fails after adding a repository parameter, read [the missing provider diagnostic](/docs/troubleshooting/provider-failures).

For a task that runs from the terminal, [generate an application command](/docs/cli-deployment/application-commands). To add a database at project creation, see [starter options](/docs/cli-deployment/starter-options) and [database commands](/docs/cli-deployment/database-commands).

Keep this scaffold as a fixture when upgrading your CLI. The checkout's `go test -v ./cmd/forest -run TestScaffoldAndGenerators` covers the files produced by the built-in generators.
