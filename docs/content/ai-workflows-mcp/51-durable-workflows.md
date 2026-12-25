# Resume a durable workflow

Recover an interrupted report from its last saved step, distinguish a paused run from a failed one, and decide what to persist when a person must approve the next action.

## Persist a run that an operator can resume

A nightly handbook import downloads a large archive. Repeating the download after an index outage is expensive. Store the archive in object storage and let the workflow persist only its key. Construct the engine with a persistent [StateStore](/reference/workflow#StateStore) and register a versioned definition whenever a worker starts.

```go
package example

import (
	"context"
	"errors"

	"github.com/nuulabhq/goforest/workflow"
)

type Imports interface {
	Fetch(context.Context, string) (string, error)
	Index(context.Context, string) error
}

func ImportEngine(store workflow.StateStore, svc Imports) (*workflow.Engine, error) {
	if store == nil {
		return nil, errors.New("workflow persistence required")
	}
	engine := workflow.NewEngine(workflow.NewPersistenceWithStore(store))
	definition := workflow.New("index-trails-v1").
		Step("fetch", func(ctx context.Context, s *workflow.State) (any, error) {
			edition, _ := s.Value("edition").(string)
			if edition == "" {
				return nil, errors.New("edition required")
			}
			return svc.Fetch(ctx, edition)
		}).Then().Checkpoint("downloaded").
		Step("index", func(ctx context.Context, s *workflow.State) (any, error) {
			raw, _ := s.GetResult("fetch")
			key, ok := raw.(string)
			if !ok || key == "" {
				return nil, errors.New("missing archive key")
			}
			if err := svc.Index(ctx, key); err != nil {
				return nil, err
			}
			return key, nil
		}).Then().Build()
	engine.Register(definition)
	return engine, nil
}
```

For a shared Redis deployment you can also construct an engine with `workflow.NewEngine(workflow.NewPersistence(redisClient))` and register the same definition. The snapshot must remain available for the entire recovery window. Save the handle’s ID alongside the application’s import record.

```go
engine, err := ImportEngine(store, imports)
if err != nil { return err }
run, err := engine.StartRun(workerCtx, "index-trails-v1", map[string]any{"edition": "2026"})
if err != nil { return err }
return imports.Track(ctx, run.ID)
```

After correcting an index outage, a replacement worker can use the original run ID. Look up ownership and current status before scheduling recovery. Coordinate workers so two operators cannot resume the same run at once.

```go
replacement, err := ImportEngine(store, imports)
if err != nil { return err }
run, err := replacement.ResumeRun(workerCtx, importID)
if err != nil { return err }
snapshot, err := run.Wait(waitCtx)
if err != nil { return err }
if snapshot.Status != workflow.StatusCompleted { return errors.New("import incomplete") }
```

A successful recovery reuses the saved archive key. A wait deadline only limits how long that caller blocks. Use a separate context for the workflow itself. Changing a step’s meaning or position can invalidate persisted offsets, so keep the old definition available until its runs have finished.

```mermaid
flowchart TD
    D[Fetch archive] --> K[Save archive key]
    K --> I[Index archive]
    I -->|Offline| F[Failed run]
    F --> R[Resume by run ID]
    R -->|Reuse key| I
    I -->|Success| C[Completed run]
```

## Reproduce a restart with two engines

Suppose an import has already downloaded an expensive archive when the indexing service goes offline. Keep the archive's object key in the run snapshot. A replacement worker can retry the indexing step without downloading the archive again.

This example shares an in-memory snapshot store between two engine instances. It exercises JSON serialization, registration and restart behavior within one process. For recovery after process exit, use a store that outlives that process.

Save as `resume_test.go` and run `go test -v resume_test.go` in a module with Forest installed.

```go
package example_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/workflow"
)

func TestResumeIndex(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()

	store := workflow.NewMemoryPersistence()
	downloads := 0
	build := func(online bool) *workflow.Workflow {
		return workflow.New("index-trails-v1").
			Step("fetch", func(context.Context, *workflow.State) (any, error) {
				downloads++
				return "archives/cedar", nil
			}).Then().
			Checkpoint("downloaded").
			Step("index", func(ctx context.Context, s *workflow.State) (any, error) {
				if !online {
					return nil, errors.New("index offline")
				}
				key, ok := s.GetResult("fetch")
				if !ok {
					return nil, errors.New("missing archive key")
				}
				return key, nil
			}).Then().Build()
	}

	first, err := workflow.NewEngine(store).Execute(ctx, build(false), nil)
	if err == nil || first.Status != workflow.StatusFailed {
		t.Fatalf("expected a failed first run, got %v", err)
	}

	replacement := workflow.NewEngine(store)
	replacement.Register(build(true))
	run, err := replacement.ResumeRun(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	final, err := run.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != workflow.StatusCompleted ||
		final.StepResults["index"] != "archives/cedar" || downloads != 1 {
		t.Fatalf("downloads=%d final=%+v", downloads, final)
	}
}
```

The replacement uses the same workflow name and step order. Try changing the name only in the replacement. Expect a workflow lookup failure. The store holds data and step positions. Your deployment supplies the executable definition and any compensation handlers.

## Understand the recovery boundary

[ExecuteWithState](/reference/workflow#Engine.ExecuteWithState) records the current index **before** running each top-level step and saves again when the run finishes. A crash during a step can repeat that step, including a nested loop or parallel block. Give each external write an idempotency key such as a run ID plus a stable item ID. A named checkpoint records an index. It cannot reverse changes to your own database.

An intermediate save failure goes into the state's errors and execution continues. A failed final save contributes an error wrapping `workflow.ErrPersistence`. Check both the execution error and the recorded status. Alert on failed snapshots even if the business operation succeeded.

[NewPersistence](/reference/workflow#NewPersistence) uses a Redis client and the key `forest:workflow:<runID>` with a seven-day TTL. A workflow's own `WithPersistence` takes precedence over the engine default. For custom storage implement `StateStore.Save`, `Load` and `Delete`. A missing record should return an error wrapping `ErrStateNotFound`. Keep snapshots small and JSON-compatible. Values decoded into `any` can change Go types, particularly integers and application structs. Use stable identifiers and fetch domain records separately.

## Pick the correct run operation

| Situation | Action |
| --- | --- |
| Start background work | Register the definition and call `StartRun` with a service-lifetime context. A request context can be canceled as soon as the HTTP response finishes. |
| Check a submitted ID | Use `LookupRun` for an existence check. `GetRun` constructs a handle even for an unknown ID. |
| Stop between steps temporarily | Call `Pause` and then `Unpause`. The active step has to return before the pause can take effect. |
| Restart after failure | Call `ResumeRun`. A live unpaused run yields `ErrRunAlreadyRunning`. Completed and compensated snapshots yield `ErrRunFinished`. |
| Intentionally replay work | Use `ResumeFromCheckpoint` with a recorded name. Audit repeated effects first, particularly for a terminal snapshot. |

`Wait` waits on a local completion channel when one exists and reads the snapshot. For a handle obtained in another process, a snapshot may still show running work. Inspect `Status` and `Errors`. The engine retains up to 1,000 finished runs in memory by default. Coordinate ownership across replicas before resuming a run. The engine's live-run check is local to that instance.

## Design for human input

Use [DefineHook](/reference/workflow#DefineHook) to validate a typed reply. Create the handle on the waiting engine, deliver its token through a trusted channel and call `Await(ctx)` with a deadline. `ResumeHookJSON` applies the definition's decoder and validator. A consumed token cannot deliver another decision. For a run-specific message, use `SendSignalTo`. A global signal can reach multiple waiting runs.

Hook registrations, waiting goroutines and output streams live in the engine. Persist the decision and business identifier independently if approval must survive a restart. On recovery, check for a recorded decision before issuing a replacement token. For HTTP callbacks, `WebhookHTTPHandler` handles `/.well-known/workflow/v1/webhook/` when you mount it. Enforce the sender and payload limits before delivery.

For progress, `GetWritable(state).Write(step, value)` feeds `run.ReadableContext(ctx)`. The default replay window is 1,024 chunks per run for 256 finished runs. Slow readers can miss chunks. Keep the final result available separately.

Run `go test -race ./workflow -run 'Hook|Resume|Persistence|Writable'` in the checkout. See [the import pipeline](/examples/18_data_etl_pipeline) for a larger example.
