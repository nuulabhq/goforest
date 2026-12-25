# Build a user-configurable workflow

Give park administrators a catalog of approved actions and let them compose event-driven automations within their own tenant.

## Offer a tenant-scoped automation

A park administrator wants a subject line for each closure announcement. Your service controls which actions are available. The customer chooses a trigger, an action and a template. Keep access to credentials and application repositories inside the registered handlers.

```go
package example

import (
	"context"
	"errors"
	"strings"

	"github.com/nuulabhq/goforest/workflowkit"
)

func DigestKit(cfg workflowkit.Config) (*workflowkit.Kit, error) {
	k, err := workflowkit.New(cfg)
	if err != nil {
		return nil, err
	}
	if err := k.RegisterEvent(workflowkit.EventType{Name: "trail.closed"}); err != nil {
		return nil, err
	}
	err = k.RegisterAction(workflowkit.Action{
		Kind: "subject", Name: "Format closure subject",
		Input: workflowkit.Schema{"type": "object", "required": []any{"trail"},
			"properties": map[string]any{"trail": map[string]any{"type": "string"}}},
		Handler: func(ctx context.Context, call *workflowkit.Call) (any, error) {
			trail, _ := call.Input["trail"].(string)
			if strings.TrimSpace(trail) == "" {
				return nil, errors.New("trail required")
			}
			return map[string]any{"title": "Closure at " + trail}, nil
		},
	})
	if err != nil {
		return nil, err
	}
	return k, nil
}
func DigestDefinition() *workflowkit.Definition {
	return &workflowkit.Definition{
		Name: "Closure digest", Trigger: workflowkit.Trigger{Type: workflowkit.TriggerEvent, Event: "trail.closed"},
		Nodes: []workflowkit.Node{{
			ID: "heading", Type: workflowkit.NodeAction, Action: "subject",
			Inputs: map[string]any{"trail": "{{event.data.trail}}"},
		}},
		Edges: []workflowkit.Edge{{From: workflowkit.TriggerSource, To: "heading"}},
	}
}
```

Construct the kit with a durable store and a stable token secret for a shared deployment. Register every action before `Start` because startup may resume existing runs. Create the workflow once from an authenticated administrator’s request, then enable it after validation and review.

```go
kit, err := DigestKit(cfg)
if err != nil { return err }
if err := kit.Start(serviceCtx); err != nil { return err }
defer kit.Close()
saved, err := kit.CreateWorkflow(ctx, tenantID, DigestDefinition())
if err != nil { return err }
if workflowkit.HasErrors(saved.Issues) { return showValidation(saved.Issues) }
_, err = kit.SetEnabled(ctx, tenantID, saved.Workflow.ID, true)
```

After the closure transaction commits, send the event to the same tenant. Use the application’s original event ID when retrying delivery.

```go
started, err := kit.SendEvent(ctx, tenantID, workflowkit.Event{
    ID: closure.ID, Name: "trail.closed", Data: map[string]any{"trail": "Cedar Loop"},
})
```

The `heading` node produces `{"title":"Closure at Cedar Loop"}`. The event result identifies started work. Read the resulting run to inspect node output. Add a second registered action and an edge from `heading` when the tenant is ready to deliver actual mail. Keep preview workflows free of side effects.

## Choose the boundary between code and configuration

A trail manager wants a digest every time a ranger closes a trail. The manager can choose a template, trigger and destination. Your service owns the action that sends a message, decides which destinations that customer can use and records the delivery receipt.

In [Workflow Kit](/reference/workflowkit#Kit), the developer registers an `Action`. A saved `Definition` connects instances of actions, conditions, waits and delays with edges. Each execution creates a `Run`. Keep action kinds stable across versions. Renaming a kind can invalidate definitions already saved by customers.

If the sequence always belongs to the application team, a [workflow written directly in Go](/docs/ai-workflows-mcp/workflows) requires fewer moving parts.

## Test a draft without sending a message

Save this example as `digest_test.go` and run `go test -v digest_test.go`. It registers one local handler, supplies sample event data and checks the resolved input. No editor, database or API server is required.

```go
package example_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/workflowkit"
)

func TestDigestDraft(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	k, err := workflowkit.New(workflowkit.Config{})
	if err != nil {
		t.Fatal(err)
	}
	err = k.RegisterAction(workflowkit.Action{
		Kind: "preview", Name: "Preview digest",
		Input: workflowkit.Schema{
			"type": "object", "required": []any{"title"},
			"properties": map[string]any{"title": map[string]any{"type": "string"}},
		},
		Handler: func(ctx context.Context, call *workflowkit.Call) (any, error) {
			return map[string]any{"title": call.Input["title"]}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer k.Close()

	draft := &workflowkit.Definition{
		Name: "Digest",
		Trigger: workflowkit.Trigger{Type: workflowkit.TriggerManual},
		Nodes: []workflowkit.Node{{
			ID: "subject", Type: workflowkit.NodeAction, Action: "preview",
			Inputs: map[string]any{"title": "Closure at {{event.data.trail}}"},
		}},
		Edges: []workflowkit.Edge{{From: workflowkit.TriggerSource, To: "subject"}},
	}
	event := &workflowkit.Event{Data: map[string]any{"trail": "Cedar Loop"}}
	run, err := k.TestRun(ctx, "north", draft, event, workflowkit.TestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for !run.Terminal() {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
		run, err = k.GetRun(ctx, "north", run.ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	if run.Status != workflowkit.RunCompleted {
		t.Fatal(run.Status, run.Error)
	}
	var output map[string]string
	if err := json.Unmarshal(run.Nodes["subject"].Output, &output); err != nil {
		t.Fatal(err)
	}
	if output["title"] != "Closure at Cedar Loop" {
		t.Fatal(output)
	}
}
```

The node called `subject` produces a string with the event value interpolated. Another node can read it with `{{steps.subject.output.title}}`. An expression occupying the whole input can preserve a typed value. Text around the expression makes it a string.

**Test runs execute handlers.** An action that sends messages should check `call.Run.Test` and return a sample receipt before contacting the delivery provider. `SkipDelays` completes delays immediately and makes waits time out. Use a separate test for the path where a real event arrives before a deadline.

## Validate the customer's graph

Call `k.Validate(draft)` before showing a publish button. Group issues by node ID and field so the editor can point to the actual mistake. Try changing the action kind to one that was never registered. A missing action requires a definition change or a registration fix. Retrying execution cannot resolve it.

Connect every node to a path from `TriggerSource`. After a conditional branch, a downstream template can only rely on values produced on the path that ran. Test both branches, including a missing optional value. The validator limits a definition to 200 nodes. Split very large automations along business event boundaries.

## Enable and observe a run

For event-driven execution, set `Trigger.Type` to `TriggerEvent` and `Trigger.Event` to `"trail.closed"`, set `Enabled` and use `CreateWorkflow(ctx, "north", draft)`. Send a matching event with [Kit.SendEvent](/reference/workflowkit#Kit.SendEvent). The result includes new run IDs and the number of waiting runs resumed. An empty list can mean that the workflow is disabled, a filter rejected the event or the tenant differs. Recent event IDs are deduplicated in memory by tenant. Persist your own delivery receipts for longer recovery windows.

The default store is in memory. Configure persistent storage before relying on `Start` to recover interrupted runs. History retains 500 runs per workflow by default and limits recorded node inputs and outputs to 16 KiB each. Downstream steps still receive full values. A truncated preview in history can explain why a copied payload fails to reproduce a result.

## Connect an editor

Mount [Kit.Handler](/reference/workflowkit#Kit.Handler) under `/api/workflow-kit/` behind your application's authentication layer. The surrounding service must protect administrative access. Derive the tenant from a verified session when issuing tenant tokens. The default generated signing secret changes on process restart. Keep it consistent across replicas that accept the same tokens.

Fetch the action catalog from `GET /actions`, validate drafts with `POST /workflows/validate` and observe runs through `GET /stream` under that prefix. Refetch `GET /runs/{id}` on reconnect. A slow subscriber can miss updates. Run `go test -race ./workflowkit` to exercise tenant separation, templates, history and branch behavior.
