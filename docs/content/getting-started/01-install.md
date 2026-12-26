# Install and verify Forest

Start with a clean Go module, confirm which Forest release it uses and check the built-in health and readiness endpoints.

## Use an existing HTTP handler

Forest implements `http.Handler`. You can mount an existing handler without a controller or dependency injection. In a module with Forest installed, this is a complete router.

```go
package service

import (
    "net/http"

    "github.com/nuulabhq/goforest"
)

func NewRouter(books http.Handler) http.Handler {
    app := forest.New(nil)
    app.Router().GET("/books", books)
    return app
}
```

Test the result with `httptest.NewRecorder` or pass it to your existing server.

## Run a starter without installing the CLI

For a new service, run the published CLI from an empty directory with Go 1.26.0 or later. The minimal starter creates a standard Go handler and verifies it with an in-process test.

```bash
go run github.com/nuulabhq/goforest/cmd/forest@v0.7.0 new cedar --module example.org/cedar --starter minimal --verify
cd cedar
go run .
```

From another terminal run `curl -fsS http://127.0.0.1:8080/hello`. Expect `Hello, Forest!`. Stop the server with Ctrl+C. Look in `cedar/main.go` for the route and `cedar/main_test.go` for the test.

Need create, read, update, delete and list operations? Use the [API starter and orders preview](/#starters) in a separate directory. The v0.7.0 generator can register modules automatically in both the API and minimal starters. Check the preview for `WOULD REGISTER main.go`. See [tenant isolation](/docs/cli-deployment/resource-generation) before using real customer data.

## Choose where the dependency belongs

For a new application, open a terminal in the directory that will contain your project. For an existing Go service, switch to the directory containing its `go.mod` and skip the directory creation and module initialization commands. A Forest service uses ordinary Go modules. You can install the CLI separately when you need generators or live reload.

```bash
go version
go env GOMOD GOWORK GOTOOLCHAIN
```

These guides use Go 1.26.0 or later and Forest v0.7.0. `GOMOD` identifies the module Go will edit. `GOWORK` tells you whether a workspace can supply local versions of its dependencies. If either points to a parent project you didn't intend to change, move to a directory outside that tree before starting.

```bash
mkdir trail-check
cd trail-check
go mod init example.com/trail-check
go get github.com/nuulabhq/goforest@v0.7.0
go list -m github.com/nuulabhq/goforest
```

Look for `github.com/nuulabhq/goforest v0.7.0`. The package declares its Go name as `forest`, so the import ends in `goforest` and the call in your code starts with `forest.New`. Check in both `go.mod` and `go.sum` alongside the code that imports Forest.

## Run the probes locally

In the new module, save this as `main.go`. For an existing service you can skip to the isolated check below.

```go
package main

import (
	"log"

	"github.com/nuulabhq/goforest"
)

func main() {
	app := forest.New(nil,
		forest.WithName("trail-check"),
		forest.WithVersion("dev"),
		forest.WithGlobalPrefix("/api"),
	)
	if err := app.Listen("127.0.0.1:8080"); err != nil {
		log.Fatal(err)
	}
}
```

Run `go mod tidy` and `go run .`. From another terminal, check each URL.

```bash
curl -i http://127.0.0.1:8080/health
curl -i http://127.0.0.1:8080/ready
curl -i http://127.0.0.1:8080/api/health
```

Expect two 200 responses followed by a 404. The prefix applies to your API routes. Point a supervisor at the root probes even if all your controllers live under `/api`. Stop the process with **Ctrl+C**.

## Verify the application lifecycle

Save the following as `install_test.go` in the new module. In an existing module, place it in an otherwise empty subdirectory and run the test commands from there. This keeps the example's test package separate from your application packages.

```go
package main

import (
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
)

func TestInstallation(t *testing.T) {
	app := forest.New(nil,
		forest.WithName("trail-check"),
		forest.WithVersion("dev"),
		forest.WithGlobalPrefix("/api"),
	)
	api := e2e.Start(t, app)
	api.Get("/health").Do().ExpectOK().
		ExpectJSONPath("$.app", "trail-check").
		ExpectJSONPath("$.version", "dev").
		ExpectJSONPath("$.status", "ok")
	api.Get("/ready").Do().ExpectOK().ExpectJSONPath("$.status", "ready")
	api.Get("/api/health").Do().ExpectStatus(404)
}
```

```bash
go mod tidy
go test -mod=readonly -count=1 -v -run '^TestInstallation$' .
```

The output should include `--- PASS: TestInstallation`. The first run may spend time downloading dependencies and compiling them. `-count=1` forces a fresh run on subsequent checks. `-mod=readonly` makes a needed change to `go.mod` visible as a failure.

[Start](/reference/e2e#Start) bootstraps the app and opens a listener on an available loopback port. The test owns the listener and the application, and the suite registers cleanup for both. This also works while a development server is already using port 8080.

Liveness reports the application name and the version you configured. The `dev` value describes your service. Use `go list -m` for the Forest release. Readiness returns `ready` on this application because it has no dependency checks. Both probes stay at the root when you add a global API prefix. The last assertion protects that expectation.

If the test runner reports `no tests to run`, check the filename and the test function name. Go discovers tests in files ending with `_test.go`. The `-run` expression matches only `TestInstallation`. Remove that flag while diagnosing a renamed test.

## Add the project generator

Run the CLI directly for a one-off command, or install it if you intend to use it frequently.

```bash
go run github.com/nuulabhq/goforest/cmd/forest@v0.7.0 version
go install github.com/nuulabhq/goforest/cmd/forest@v0.7.0
command -v forest
forest version
```

Look for `release 0.7.0`. If the first command works and the shell cannot find `forest`, print `go env GOBIN`. When it is empty the binary normally lives under `$(go env GOPATH)/bin`. Add the appropriate directory to your shell's `PATH`. Check `command -v forest` again to detect an older executable earlier on the path.

## Windows x64

Install Go 1.26.0 or later. From a directory where you keep your projects, use PowerShell to install the CLI, confirm its version and test a new project.

```powershell
go install github.com/nuulabhq/goforest/cmd/forest@v0.7.0
$bin = go env GOBIN
if (-not $bin) { $bin = Join-Path (go env GOPATH) 'bin' }
$forest = Join-Path $bin 'forest.exe'
& $forest version
& $forest new cedar --module example.org/cedar --starter minimal --verify
Set-Location cedar
go run .
```

Expect `Forest v0.7.0` and a passing test before the server starts. Stop it with Ctrl+C. Choose another project name if `cedar` exists.

You can also download [the Windows x64 executable](https://github.com/nuulabhq/goforest/releases/download/v0.7.0/forest_v0.7.0_windows_amd64.exe) and [the checksums](https://github.com/nuulabhq/goforest/releases/download/v0.7.0/checksums.txt). Compare the output of `Get-FileHash .\forest_v0.7.0_windows_amd64.exe -Algorithm SHA256` with its entry in `checksums.txt` before running it. For an existing application, [upgrade the Forest dependency too](/docs/upgrading#v070-blueprint-and-sdks).

## Test against a checkout

If you're changing Forest itself, you can point the example module at a local checkout. Run these commands from the directory containing the example's `go.mod`. Replace the path with the directory containing Forest's own `go.mod`.

```bash
go mod edit -replace=github.com/nuulabhq/goforest=/absolute/path/to/goforest
go mod tidy
go list -m github.com/nuulabhq/goforest
go test -count=1 ./...
```

The module listing should now include an arrow and the local directory. Before sharing the example, remove the machine-specific path and confirm the released dependency works independently.

```bash
go mod edit -dropreplace=github.com/nuulabhq/goforest
GOWORK=off go mod tidy
GOWORK=off go test -mod=readonly -count=1 ./...
```

If that last run fails while the workspace succeeds, compare the versions and exported API in both builds. A locally added function may be unavailable in the pinned release. See [upgrading](/docs/upgrading) for how to evaluate a change and [project layout](/docs/getting-started/project-layout) to start a feature module.
