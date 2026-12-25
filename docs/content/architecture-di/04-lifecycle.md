# Start and stop an application

Check a database during startup, launch a consumer when its dependencies are ready, and shut the worker down before closing its pool.

## Separate construction from startup

A report worker receives a repository during construction. Its constructor can check required configuration immediately. It should wait to start processing jobs until the rest of the application is ready. Otherwise a later initialization error could leave a partially configured worker consuming jobs.

[App.Init](/reference/forest#App.Init) builds the module graph, resolves singleton providers, mounts controllers for HTTP applications, compiles the request pipelines and invokes initialization hooks. [App.Bootstrap](/reference/forest#App.Bootstrap) calls `Init` as needed and then runs bootstrap hooks. `Listen` calls bootstrap before opening the socket.

If you serve Forest through an existing `http.Server`, call `Bootstrap` before accepting requests when background components rely on bootstrap hooks. Otherwise, the first `ServeHTTP` call initializes the app on demand. Simultaneous requests wait until initialization finishes. Disconnecting the first client leaves startup running, and each handler still sees its own request context.

Call `Init` or `Bootstrap` explicitly with a deadline when startup needs a time limit. Each phase runs once per app. Concurrent callers share the first attempt's result, including failures. After an error, close the app and construct a new instance. A hook must not call back into a startup phase that is waiting for that hook to finish.

## Connect a managed consumer

Expose two operations on the worker. `Start` should return once the worker has initialized its own processing loop. `Stop` should stop intake and wait for outstanding work within the supplied shutdown budget. Preserve the database until both worker shutdown and HTTP drain have been attempted.

```go
package example

import (
	"context"
	"database/sql"

	"github.com/nuulabhq/goforest"
)

type Consumer interface {
	Start(context.Context) error
	Stop(context.Context) error
}

func Reports(db *sql.DB, worker Consumer) *forest.Module {
	database := forest.NewModule("report-db").
		Providers(forest.Value(db)).
		OnInit(func(ctx context.Context, _ *forest.Container) error {
			return db.PingContext(ctx)
		}).
		OnDestroy(func(context.Context, *forest.Container) error { return db.Close() })

	return forest.NewModule("reports").Imports(database).
		OnBootstrap(func(ctx context.Context, _ *forest.Container) error {
			return worker.Start(ctx)
		}).
		OnShutdown(func(ctx context.Context, _ *forest.Container) error {
			return worker.Stop(ctx)
		})
}
```

This module takes ownership of the pool. If the caller shares the pool with another component, move the final close to that owner. The startup context is for connectivity and initialization. A long-running worker should keep its own cancellation function and finish in `Stop`, even when startup only partially succeeds.

Use the module in your existing service. In a function returning an error with imports for `time` and `context`, configure the process as follows.

```go
app := forest.New([]*forest.Module{Reports(pool, worker)},
	forest.WithShutdownTimeout(25*time.Second),
)
defer func() { _ = app.Close(nil) }()
return app.ListenContext(ctx, ":8080")
```

The deferred close covers startup failures too. A second close is harmless. Log cleanup errors on the failure path in a service that owns several resources. A healthy startup checks the database before starting the worker, so a failed ping never admits new jobs.

## Map callbacks to resources

| Phase | Provider interface | Module callback | Example |
| --- | --- | --- | --- |
| Resources wired | `OnModuleInit` | `OnInit` | Validate a required table or prepare a cache |
| Application ready to start | `OnAppBootstrap` | `OnBootstrap` | Launch a queue consumer and retain its cancellation function |
| Shutdown requested | `BeforeShutdown` | `OnShutdown` | Stop accepting new jobs |
| HTTP drain attempted | `OnModuleDestroy` | `OnDestroy` | Join workers before closing their backing resources |
| Final notification | `OnAppShutdown` | `OnAppShutdown` | Report the termination signal |

Provider hooks run before module callbacks during initialization and bootstrap. Shutdown visits modules in reverse dependency order, then provider instances in reverse creation order for each phase. The managed HTTP server drains between the first shutdown phase and destruction. If your application owns the HTTP server, it owns that drain too.

Avoid ordering assumptions between unrelated providers. If a repository needs a client, make the client a constructor parameter. If one resource must be closed before another, pair both with a consistent ownership scheme and prove the order in a test.

## Budget for failure

A bootstrap callback should return after starting its worker. A blocking consumer loop inside the callback prevents the remaining hooks and listener from starting. A startup error should stop traffic. Release resources already acquired and build a fresh application for a new attempt.

The managed server uses a 15-second shutdown timeout by default. Change it with `WithShutdownTimeout`. When calling [CloseWithSignal](/reference/forest#App.CloseWithSignal) directly, pass a fresh context with enough time for all phases. An already canceled request context leaves no drain budget. Forest continues calling subsequent shutdown hooks after an error and returns the first error encountered. Log failures at the resource boundary if you need to diagnose multiple failures.

## Test the operational signal

During shutdown, the built-in `/ready` endpoint reports `503` with status `shutting_down` while the app can still answer requests. Liveness and readiness serve different purposes. Use readiness to withdraw traffic and monitor worker backlog separately.

Run `go test . -run TestRunStandaloneAndReadinessShuttingDownAndHealthChecks`. See [scheduled tasks](/docs/ai-workflows-mcp/scheduling) for a real component with initialization, bootstrap and drain hooks.

## Verify dependency order

Save as `lifecycle_test.go` and run `go test -v lifecycle_test.go`. The worker imports the database module. Both record their initialization and destruction. The worker also records when it stops taking work.

```go
package example_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
)

func TestLifecycleOrder(t *testing.T) {
	var events []string
	record := func(label string) func(context.Context, *forest.Container) error {
		return func(context.Context, *forest.Container) error {
			events = append(events, label)
			return nil
		}
	}

	db := forest.NewModule("database").
		OnInit(record("open database")).
		OnDestroy(record("close database"))
	worker := forest.NewModule("reports").
		Imports(db).
		OnInit(record("configure")).
		OnBootstrap(record("start worker")).
		OnShutdown(record("stop intake")).
		OnDestroy(record("join worker")).
		OnAppShutdown(func(_ context.Context, _ *forest.Container, signal string) error {
			events = append(events, "finished "+signal)
			return nil
		})

	app := forest.New([]*forest.Module{worker})
	if err := app.Bootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := app.CloseWithSignal(ctx, "SIGTERM"); err != nil {
		t.Fatal(err)
	}
	if err := app.Close(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"open database", "configure", "start worker", "stop intake",
		"join worker", "close database", "finished SIGTERM",
	}
	if !slices.Equal(events, want) {
		t.Fatalf("events=%q", events)
	}
}
```

The second close leaves the event list unchanged. Remove the import and the database callbacks disappear because nothing includes that module. Registering both modules as unrelated roots can make startup depend on root ordering. Use an explicit import to express the dependency.
