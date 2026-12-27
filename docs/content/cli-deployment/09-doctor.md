# Diagnose an app with Forest Doctor

Find missing modules, constructor dependencies and duplicate routes before starting the application. Each finding points to a source location and suggests a way to check the repair.

## Find a missing route

Use the [v0.8.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli). Run the following in a scratch directory. The last two commands deliberately leave the permits module disconnected and ask Doctor to find it.

```bash
forest new park --module example.org/park
cd park
go mod tidy
forest g module permits --no-register
forest doctor
```

Look for `WARNING [module.unregistered] modules/permits/permits_module.go:5`. The generator wrote a service and a controller. The application still has no path to their module. A source search can find the handler even though a request to `/api/permits` would return 404.

Open `main.go`. Add `"example.org/park/modules/permits"` to the import block and `permits.Module(),` immediately after `greeting.Module(),` in the slice passed to `forest.New`. Keep the existing modules. Run the checks again.

```bash
gofmt -w main.go
forest doctor --strict
go test ./...
```

The registration warning should be gone. In your request test, also check that `GET /api/permits` returns a successful response. Doctor does not bootstrap the app or send requests.

## Act on the evidence

| Code | What to check |
| --- | --- |
| `module.factory` | The referenced local constructor must exist under the imported feature path. |
| `module.unregistered` | Check the root module list and reachable `Imports` calls before adding another instance. |
| `module.duplicate` | Two root entries call the same constructor. Check whether separate instances are intentional. |
| `provider.missing` | Compare the constructor parameter with the return type of the provider in the active modules. A value and its pointer are different types. |
| `provider.signature` | Check that the constructor returns a value, optionally followed by an error. |
| `route.collision` | Compare the reported locations, including prefixes, method and version. Changing `:id` to `:name` still matches the same segment. |
| `dependencies.unresolved` | Review `go.mod`, then resolve dependencies in a trusted project. |
| `frontend.bundle` | Run `pnpm --dir web build` before compiling the generated website. For [Noxid](/docs/cli-deployment/starter-options#choose-a-compiler), check that the build can find the compiler. |

For example, if `NewPermitsController` takes `*PermitsService`, check that `permits.Module()` includes `Providers(forest.Provider(NewPermitsService))` and that the constructor returns a pointer. Registering a second controller cannot satisfy a missing service dependency.

## Use the report in CI or MCP

```bash
forest doctor --docs-version v0.8.0 --strict --json > doctor.json
```

The command writes the report to standard output even when a finding fails the check. A normal run fails on errors. With `--strict`, warnings also produce a nonzero exit status. Capture the exit status and keep the report for review. A failure to open the project or an invalid option can instead produce a command error.

Read `schema_version`, `ok`, `errors`, `warnings` and `truncated` before processing `diagnostics`. Group findings by `code`. Use `file` and `line` for editor links. Show `evidence` and `fix` to the reviewer. The `check` string is a suggestion for a trusted workspace. Doctor never executes it.

On a [read-only MCP connection](/docs/cli-deployment/agent-cli), send `{"project":"park","strict":true,"docs_version":"v0.8.0"}` to `forest_doctor`. Findings return as data, so a successful tool call can still have `ok: false`. If the guide differs from the dependency or a workspace overrides it, verify the [exact API](/docs/cli-deployment/api-lookup).

## Check local starter settings

```bash
forest doctor --check-env
```

Only this local CLI option checks generated credentials. It checks lengths and presence for JWT or API key settings, with process values taking precedence over `.env`. For generated MySQL and PostgreSQL applications, it checks the process variable `DATABASE_URL`. It never prints credential values or opens a database connection. The MCP tool omits this option.

## Know the limits

Doctor parses active non-test Go files at the module root and in direct `modules/*` and `internal/*` packages. It follows ordinary local module factories, literal route definitions and a direct helper that receives a `*forest.Router`. For example, it can spot duplicate registrations split between `main.go` and `mountFeature(router, service)`. Deeper helper chains, conditional routes, external providers, generated code, custom entry points and dynamic wiring can escape these checks. A `bootstrap.dynamic` or `bootstrap.ambiguous` finding calls for a bootstrap test.

The scan is bounded to 512 Go files, 256 KiB per file and 8 MiB of source, with at most 100 diagnostics. Treat `truncated: true` as incomplete coverage. Run the compiler, tests and relevant integration checks before shipping.
