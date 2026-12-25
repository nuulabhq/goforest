# Graceful shutdown

Stop admitting work, drain requests, release shared resources and check the same lifecycle from a standalone worker.

## Split shutdown into stages

A park service has an HTTP endpoint for new permits and a background worker that sends confirmations. When the process is stopping, the worker should stop claiming jobs, a permit request already being handled may still need the database, and the final activity log should include the reason for stopping. Assign each action to a lifecycle hook according to the last point at which another component still needs that resource.

[App.CloseWithSignal](/reference/forest#App.CloseWithSignal) marks the app as shutting down before invoking any hook. The built-in readiness endpoint uses this state. Outside the process, configure the component directing traffic to check readiness and allow time for requests already admitted to finish.

## Drain a consumer and an HTTP server together

Suppose your worker exposes three operations. `Start` launches processing and returns when the consumer is ready. `StopClaims` stops intake without closing any shared resources. `Wait` waits for in-flight confirmations and respects the shutdown context. Make the application own both the worker and its database.

```go
package example

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"github.com/nuulabhq/goforest"
)

type Consumer interface {
	Start(context.Context) error
	StopClaims(context.Context) error
	Wait(context.Context) error
}

func Park(db *sql.DB, worker Consumer, routes forest.Controller) *forest.App {
	storage := forest.NewModule("storage").
		Providers(forest.Value(db)).
		OnDestroy(func(context.Context, *forest.Container) error { return db.Close() })
	permits := forest.NewModule("permits").Imports(storage).Controllers(routes).
		OnBootstrap(func(ctx context.Context, _ *forest.Container) error { return worker.Start(ctx) }).
		OnShutdown(func(ctx context.Context, _ *forest.Container) error { return worker.StopClaims(ctx) }).
		OnDestroy(func(ctx context.Context, _ *forest.Container) error { return worker.Wait(ctx) }).
		OnAppShutdown(func(_ context.Context, _ *forest.Container, signal string) error {
			slog.Info("permit service stopped", "signal", signal)
			return nil
		})
	return forest.New([]*forest.Module{permits}, forest.WithShutdownTimeout(25*time.Second))
}
```

Use `Park(db, consumer, controller).Listen(":8080")` from a server command. Handle its return value. If your service manager already supplies cancellation, pass its context to `ListenContext` instead. Do not use the cancellation of that context alone as evidence that all active work has finished.

For a server managed outside Forest, the caller owns the HTTP listener. In a shutdown function, give both components a bounded cleanup context.

```go
cleanup, cancel := context.WithTimeout(context.Background(), 25*time.Second)
defer cancel()
httpErr := server.Shutdown(cleanup)
appErr := app.CloseWithSignal(cleanup, "service shutdown")
return errors.Join(httpErr, appErr)
```

This ordering drains the external server before Forest runs its shutdown hooks. Mark the instance unavailable and stop independent sources of new work first if they must stop during that HTTP drain. A single deadline is shared across both calls, so a slow drain may consume most of it.

## Pick the appropriate hook

| Module callback | Provider method | Suitable work |
| --- | --- | --- |
| [OnShutdown](/reference/forest#Module.OnShutdown) | `BeforeShutdown` | Stop claiming new jobs, notify local producers and begin draining. |
| [OnDestroy](/reference/forest#Module.OnDestroy) | `OnModuleDestroy` | Wait for work using shared resources, then release connections and files. |
| [OnAppShutdown](/reference/forest#Module.OnAppShutdown) | `OnAppShutdown` | Emit a final summary or record the shutdown reason. |

The HTTP server drains between the first two rows. Within each stage, module callbacks run in reverse module order, followed by provider hooks in reverse instance order. Keep cleanup with its owner. If a provider’s shutdown depends on another resource, check the ordering across modules and providers as well as among providers.

Forest records the first error and continues the remaining stages. This means a timed-out HTTP drain can be followed by destruction callbacks. Use the supplied context, make cleanup safe with partially completed work and log failures at the point of origin. Calling `Close` again does not reattempt failed cleanup.

## Use a fresh shutdown context

A request context or a worker’s run context may already be canceled. Give `CloseWithSignal` a separate bounded context as in the test. Calling [App.Close](/reference/forest#App.Close) supplies an empty signal. When the close context is nil, Forest creates one with the app’s configured shutdown timeout, which defaults to 15 seconds. Passing an existing context makes its lifetime your responsibility. A callback that ignores cancellation can exceed the budget.

## Run the worker on its own

For a one-shot task, [CreateApplicationContext](/reference/forest#CreateApplicationContext) bootstraps the providers in standalone mode. Resolve the task, execute it and close the app before returning. For a long-running consumer, construct the app with `forest.WithStandalone(true)`, then call [RunStandalone](/reference/forest#App.RunStandalone) with the worker’s run context. It waits for cancellation and supplies a fresh shutdown context. Its final signal string is `context.Canceled`. Use [RunStandaloneSignals](/reference/forest#App.RunStandaloneSignals) when the process owns interrupt and termination handling.

Run the repository’s standalone and readiness checks, then check that any [asynchronous listeners](/docs/batteries-ecosystem/events) drain before their dependencies close.

```bash
go test -count=1 -v . -run '^Test(StandaloneApplicationContextSelectStrictAndLazyModule|RunStandaloneAndReadinessShuttingDownAndHealthChecks)$'
```

## Verify the sequence without opening a port

Save the following in `shutdown_test.go` and run `go test -run '^TestParkShutdown$' -v`. It sends requests directly to the app through Go’s test recorder. The second close checks that cleanup runs once. The example uses module callbacks so the order is visible in one function.

```go
package example_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
)

func TestParkShutdown(t *testing.T) {
	var order []string
	worker := forest.NewModule("permits").
		OnShutdown(func(context.Context, *forest.Container) error {
			order = append(order, "stop claiming")
			return nil
		}).
		OnDestroy(func(context.Context, *forest.Container) error {
			order = append(order, "release")
			return nil
		}).
		OnAppShutdown(func(_ context.Context, _ *forest.Container, signal string) error {
			order = append(order, "finished "+signal)
			return nil
		})
	app := forest.New([]*forest.Module{worker})
	if err := app.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	ready := func(status int, state string) {
		t.Helper()
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
		if rec.Code != status || !strings.Contains(rec.Body.String(), state) {
			t.Fatalf("got %d %s", rec.Code, rec.Body.String())
		}
	}
	ready(http.StatusOK, "ready")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := app.CloseWithSignal(ctx, "SIGTERM"); err != nil {
		t.Fatal(err)
	}
	ready(http.StatusServiceUnavailable, "shutting_down")
	if err := app.Close(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"stop claiming", "release", "finished SIGTERM"}
	if !app.IsShuttingDown() || !slices.Equal(order, want) {
		t.Fatalf("unexpected shutdown %v", order)
	}
}
```

The application returns 200 before shutdown. The second direct call reaches the readiness handler and returns 503 with `shutting_down`. A real HTTP listener may already have stopped accepting connections by then. Test a live deployment separately to confirm when the load balancer actually stops routing new requests.
