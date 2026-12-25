# Debug routes, reloads and test selection

Find a handler from the command line, check which files trigger a rebuild and verify that your test command actually ran the intended case.

## Check the directory and program first

Run `forest info` and `go env GOMOD GOWORK` in the directory where you start the service. Compare the reported module and working directory with the files open in the editor. A parent workspace can select a different checkout from the one you edited.

Start with [the generated permits application](/docs/cli-deployment/generate-a-feature). Run the following commands before starting a second process.

```bash
forest routes --dir modules
forest routes --dir modules/permits
```

The second command should show a GET for `/` with a source location in `permits_controller.go`. The running service receives `GET /api/permits`. The scanner finds the literal first argument in a call such as `r.GET("/", handler)`. It has no running router from which to discover composed prefixes. Registering the module, applying global options and constructing the controller happen later.

For a machine-readable list, run `forest routes --json` at the application root. Each declaration has a method, path, relative file and line. When a handler can be identified, the `handler` field keeps simple wrappers such as `wrap(s.GetTicket)`. Follow the file and line to see the registration and use the method name to find its implementation.

## Know what route discovery can miss

A computed expression such as `r.GET(path, handler)` has no string literal at that call site. The scanner also excludes test files and skips files it cannot parse. A matching method name on another type can appear in the list. Use the source position to jump to a candidate, then confirm the route with a test request or the application's generated OpenAPI document.

If you see an operation in a source scan and receive 404, check the running process and the [route prefix and version](/docs/troubleshooting/http-failures). If the response is 422, focus on the fields in the validation response. The request has progressed beyond path selection.

## Narrow the development watcher

For a service with a root `main.go` and all editable feature code under `modules`, run the following from the application root.

```bash
PORT=8081 forest dev --target . --watch modules --interval 500ms --ext .go,.html
```

Change `FindAll` in the permits service, save and wait for the next build and startup messages. Request `/api/permits` again. Now edit only root `main.go`. The configured watch directory excludes that file. Use `--watch .` while editing application wiring.

The watcher stops the previous child before building the next binary. A compile error can leave the port without a listener until the next successful build. Read the compiler output before looking for a networking problem. The watcher passes its environment to the child. Watching a configuration file for changes alone cannot teach an application to load that file.

## Understand the test wrapper

From the Forest checkout try these commands with the CLI installed.

```bash
forest test --race=false -v ./cmd/forest
cd examples
forest test --e2e -v ./16_ai_support_agent
```

Look for `TestScaffoldAndGenerators` in the first run and `TestLumberBotAISupportAndRefundApprovalE2E` in the second. The wrapper enables the race detector by default. Its `--e2e` switch adds `-run E2E`. A test called `TestStarterEndToEnd` will not match that substring. Use `go test -count=1 -v ./starter` in the examples module to run it directly. A successful exit with no matching tests cannot establish that your endpoint still works.

Run `forest test --cover` from an application's module root to include statement coverage. The wrapper instruments packages matching `./...` so an HTTP test in the root package can exercise code in `internal/shop`. Look for the final `total: (statements)` line after the package results. The CLI deletes its temporary profile when the command returns. Check that your new tests actually assert the response, database state and error cases that matter to the feature.
