# Run a command or background job

Reuse a service from your HTTP application in a command that exports reports, with one dependency container for the run and a fresh work scope for each report.

## Run a finite batch

A reporting command needs the same repository as your API. It also needs a temporary buffer for each export. Register the repository once and the buffer as a scoped provider. The command can process a list of trail IDs without starting a web server.

```go
package example

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/nuulabhq/goforest"
)

type Reports interface {
	Write(context.Context, string, io.Writer) error
}
type Save func(context.Context, string, io.Reader) error

func ReportModule(repo Reports) *forest.Module {
	return forest.NewModule("reports").Providers(
		forest.Value[Reports](repo),
		forest.ScopedProvider(func() *bytes.Buffer { return new(bytes.Buffer) }),
	)
}

func Export(ctx context.Context, repo Reports, ids []string, save Save) (err error) {
	app, err := forest.CreateApplicationContext(ctx, []*forest.Module{ReportModule(repo)})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err = errors.Join(err, app.Close(cleanup))
	}()

	ref, err := app.Select("reports")
	if err != nil {
		return err
	}
	source, err := forest.GetFrom[Reports](ref, true)
	if err != nil {
		return err
	}

	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		buffer, err := forest.ResolveScopedFrom[*bytes.Buffer](ref)
		if err != nil {
			return err
		}
		if err := source.Write(ctx, id, buffer); err != nil {
			return fmt.Errorf("render %s: %w", id, err)
		}
		if err := save(ctx, id, buffer); err != nil {
			return fmt.Errorf("save %s: %w", id, err)
		}
	}
	return nil
}
```

Call `Export(ctx, reports, []string{"cedar", "pine"}, archive.Store)` from the command. The example holds one rendered report in memory at a time. For large exports, give the repository a streaming destination that supports aborting a partial write. A failed export ends this batch immediately. A restart may rerun earlier IDs, so make the archive key identify a specific report revision.

## Understand the application boundary

[CreateApplicationContext](/reference/forest#CreateApplicationContext) creates the application in standalone mode, initializes its modules and runs bootstrap hooks before returning. Forest skips its HTTP controller registration, health routes and OpenAPI endpoints. Imported modules can still start their own listeners or workers. Include only the modules this command needs.

The returned application owns the lifecycle of initialized providers. A fresh shutdown context lets cleanup run after the job's deadline or cancellation. Return errors to the command entry point and exit there, after deferred cleanup has had a chance to run.

| Operation | When to use it |
| --- | --- |
| `app.Select("reports")` | Find a named module after bootstrap. An unknown name returns `ErrModuleNotFound`. |
| `forest.GetFrom[Reports](ref, true)` | Require that the module itself registered this exact type. |
| `forest.ResolveScopedFrom[T](ref)` | Resolve one dependency using a new child container for this call. |
| `forest.CreateFrom[T](ref, constructor)` | Build a temporary object from registered dependencies without registering it. |

Two independent calls to `ResolveScopedFrom` create separate scopes. If several objects in the same job need a shared scoped dependency, create one child per job and resolve both from it.

```go
scope := ref.Container().Child()
renderer, err := forest.Resolve[*Renderer](scope)
if err != nil { return err }
writer, err := forest.Resolve[*ArchiveWriter](scope)
if err != nil { return err }
return writer.Save(ctx, renderer)
```

## Run until the process is stopped

A long-lived consumer starts from a bootstrap hook. The run method waits for cancellation or an operating system signal. Register shutdown and destruction hooks to stop intake and release connections.

```go
app := forest.New([]*forest.Module{workerModule},
	forest.WithStandalone(true), forest.WithShutdownTimeout(20*time.Second))
return app.RunStandaloneSignals()
```

Use `RunStandalone(ctx)` when a caller already owns the process context. It waits for cancellation before closing. Calling it after a one-shot task would keep the process alive. Review [graceful shutdown](/docs/reliability-standalone/graceful-shutdown) for the hook order.

## Verify isolation without a listener

Save as `jobs_test.go` and run `go test -v jobs_test.go`. Each call should see a new buffer. The same module still owns the registration for both jobs.

```go
package example_test

import (
	"bytes"
	"testing"

	"github.com/nuulabhq/goforest"
)

func TestReportJobs(t *testing.T) {
	mod := forest.NewModule("reports").Providers(
		forest.ScopedProvider(func() *bytes.Buffer { return new(bytes.Buffer) }),
	)
	app, err := forest.CreateApplicationContext(t.Context(), []*forest.Module{mod})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close(nil)
	ref, err := app.Select("reports")
	if err != nil {
		t.Fatal(err)
	}
	first, err := forest.ResolveScopedFrom[*bytes.Buffer](ref)
	if err != nil {
		t.Fatal(err)
	}
	first.WriteString("cedar")
	next, err := forest.ResolveScopedFrom[*bytes.Buffer](ref)
	if err != nil {
		t.Fatal(err)
	}
	if !app.IsStandalone() || next.Len() != 0 || first == next {
		t.Fatal("expected independent report jobs")
	}
}
```
