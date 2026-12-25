# Design a workflow

Compose a publication workflow that retries a temporary drafting failure and releases a reserved slot when a later step fails.

## Compose a publication workflow

Your editorial service has three operations. Reserve a publication slot, draft a report from a known source and publish it with that reservation. Only drafting is safe to repeat automatically. If a later step fails, free the slot through a compensation action.

```go
package example

import (
	"context"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/workflow"
)

type Reports interface {
	Reserve(context.Context, string) (string, error)
	Release(context.Context, string) error
	Draft(context.Context, string) (string, error)
	Publish(context.Context, string, string) (string, error)
}

func Publication(service Reports, retryable func(error) bool) *workflow.Workflow {
	return workflow.New("trail-report-v1").
		Step("reserve", func(ctx context.Context, s *workflow.State) (any, error) {
			id, _ := s.Value("trail").(string)
			if id == "" {
				return nil, errors.New("trail required")
			}
			return service.Reserve(ctx, id)
		}).Compensate(func(ctx context.Context, s *workflow.State) error {
		raw, _ := s.GetResult("reserve")
		key, ok := raw.(string)
		if !ok || key == "" {
			return errors.New("missing reservation")
		}
		return service.Release(ctx, key)
	}).Then().
		Step("draft", func(ctx context.Context, s *workflow.State) (any, error) {
			id, _ := s.Value("trail").(string)
			return service.Draft(ctx, id)
		}).Retry(&workflow.RetryPolicy{
		MaxAttempts: 3, InitialDelay: 250 * time.Millisecond, Multiplier: 2,
		MaxDelay: time.Second, RetryOn: retryable,
	}).Then().
		Step("publish", func(ctx context.Context, s *workflow.State) (any, error) {
			reservation, _ := s.GetResult("reserve")
			draft, _ := s.GetResult("draft")
			key, ok := reservation.(string)
			text, ready := draft.(string)
			if !ok || !ready || key == "" || text == "" {
				return nil, errors.New("incomplete report")
			}
			return service.Publish(ctx, key, text)
		}).Then().Build()
}
```

Pass a predicate that accepts temporary drafting errors and rejects malformed input or a denied request. Use a stable reservation key for idempotent publication and release. An external service can commit an operation before its response reaches the worker, so compensation needs to check the reservation’s current state.

```go
flow := Publication(reports, func(err error) bool { return errors.Is(err, ErrEditorBusy) })
engine := workflow.NewEngine(nil)
state, err := engine.Execute(ctx, flow, map[string]any{"trail": "cedar"})
if err != nil { return err }
publicationID, ok := state.GetResult("publish")
```

A successful call yields the publisher’s identifier. Keep `engine.Execute` on the request path only when the caller can wait for all three steps. For longer runs, register the definition and use [a durable engine](/docs/ai-workflows-mcp/durable-workflows) with a worker-owned context.

## Decide which work belongs in a step

Imagine an assistant that publishes a weekly trail report. Before asking a model to generate prose, the service reserves one unit of capacity. A temporary provider failure should retry only the generation request. A rejected publication should return the reserved capacity. Running the whole function again could reserve two units for the same report.

Use [workflow.New](/reference/workflow#New) to give the operation a stable name. Give each step a name you would recognize in an incident report. The engine stores a successful action's return value under that name. The submitted input and any shared working data live in a separate map. A later step can distinguish the trail requested by the caller from the report produced by the model.

## Prove that retries and compensation work

Save this as `report_test.go` in a Go module that uses Forest. Run `go test -v report_test.go`. The failing publisher is deliberate. The test succeeds when the engine reports the failure and releases the reservation.

```go
package example_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nuulabhq/goforest/workflow"
)

func TestReportRollback(t *testing.T) {
	attempts, reserved := 0, 0
	rejected := errors.New("report needs an editor")
	report := workflow.New("trail-report").
		Step("reserve", func(context.Context, *workflow.State) (any, error) {
			reserved++
			return "reservation-17", nil
		}).Compensate(func(ctx context.Context, s *workflow.State) error {
			reserved--
			return nil
		}).Then().
		Step("draft", func(ctx context.Context, s *workflow.State) (any, error) {
			attempts++
			if attempts == 1 {
				return nil, errors.New("provider busy")
			}
			return s.Value("trail"), nil
		}).Retry(&workflow.RetryPolicy{MaxAttempts: 2}).Then().
		Step("publish", func(ctx context.Context, s *workflow.State) (any, error) {
			if title, ok := s.GetResult("draft"); !ok || title != "Cedar Loop" {
				return nil, errors.New("missing draft")
			}
			return nil, rejected
		}).Then().Build()

	engine := workflow.NewEngine(nil)
	state, err := engine.Execute(t.Context(), report, map[string]any{"trail": "Cedar Loop"})
	if !errors.Is(err, rejected) || state.Status != workflow.StatusCompensated {
		t.Fatalf("status=%s err=%v", state.Status, err)
	}
	if attempts != 2 || reserved != 0 {
		t.Fatalf("attempts=%d reserved=%d", attempts, reserved)
	}
}
```

The local counters make it easy to see what ran. For an external reservation, save the receipt as the result of `reserve` and read it with `s.GetResult("reserve")` in the compensator. The compensator should handle a receipt that has already been released. An external system can commit a change before your process records its result.

## Give retries a budget

An action with no retry policy calls its handler once. [NewRetryPolicy](/reference/workflow#NewRetryPolicy) allows three total attempts, with a one-second initial delay, a multiplier of two and a 30-second delay cap. The test uses a literal policy for two immediate attempts. For a network call, choose a delay that gives the remote service time to recover.

```go
policy := workflow.NewRetryPolicy().
	Attempts(3).
	Exponential(250*time.Millisecond, 2*time.Second)
```

Set `.Timeout(...)` on the action to bound all attempts together. Pass the handler's context through to your HTTP or model client so cancellation can actually interrupt work. Return `workflow.WrapFatal(err)` for a permanent input error or `workflow.NewRetryableError("busy", delay)` when a provider gives you a retry interval. Count retries in your provider budget as well. Three attempts in the client and three in the workflow can produce nine outbound calls.

## Choose the shape of the work

| Requirement | Construct | Behavior to account for |
| --- | --- | --- |
| Route sensitive reports to a reviewer | `workflow.If(...).Then(...).Else(...)` | A skipped branch has no result. Check the boolean returned by `GetResult`. |
| Process each entry in a list | `workflow.Loop("entries").ForEach("trails").MaxIterations(50).Do(...)` | The input must be `[]any`. The loop exposes `_item` and `_index`. Each repeated action writes the same result key. |
| Fetch independent sources | `workflow.Parallel("sources", a, b)` | The default waits for all branches. Each branch shares the same state. |
| Accept the first successful source | `.WaitFor(workflow.WaitAny)` on a parallel step | Remaining branches receive cancellation. The caller waits for their goroutines to exit. |

Pass these step objects to `builder.Add(...)`. In a loop, collect outputs explicitly. In parallel work, use separate result keys or `State.Update` for a single read-modify-write operation. Keep the update function short and avoid calling another locking accessor inside it. A lock on the map cannot protect a slice that you mutate later in another goroutine.

## Interpret a failure before rerunning

The engine registers a compensator only after its action succeeds. On an unhandled error it walks those registrations in reverse order. Successful cleanup yields `compensated` and the original error. A failed cleanup yields `failed` and details in `state.Errors`. Inspect the external resource before trying again.

An `OnError` callback that returns `nil` tells the engine to continue. Reserve that for cases where downstream steps can work without the failed result. `OnComplete` runs after failure as well as success, so check status before sending a success notification.

Run `go test -race ./workflow` in the Forest checkout to exercise branching and cancellation. [TimberOps](/examples/timberops) applies these patterns to retrieval and generation. Continue with [durable runs](/docs/ai-workflows-mcp/durable-workflows) before allowing a process restart during publication.
