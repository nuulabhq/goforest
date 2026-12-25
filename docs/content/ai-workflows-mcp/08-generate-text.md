# Generate text with tools

Build an order-status assistant that reads one record, sends the result back to its model, and returns a final answer with an auditable step history.

## Generate a reply from a real shipment lookup

Use [GenerateText](/reference/ai#GenerateText) when a handler needs a complete answer before it writes the response. The order service owns the lookup. Pass it as a function bound to the current account so an arbitrary model-supplied order number cannot widen the search.

```go
package example

import (
	"context"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

type Shipment struct {
	Order string `json:"order"`
}

func Reply(ctx context.Context, model core.LLM, question string, status func(context.Context, string) (string, error)) (*ai.GenerateTextResult, error) {
	registry := tools.NewRegistry()
	lookup := tools.NewTool("shipment_status", "Read a shipment by order number",
		func(ctx context.Context, in Shipment) (string, error) {
			if in.Order == "" {
				return "", errors.New("missing order number")
			}
			return status(ctx, in.Order)
		})
	if err := registry.Register(lookup); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return ai.GenerateText(ctx, ai.GenerateTextRequest{
		Model: model, Prompt: question,
		Instructions: "Check the shipment before answering. Never infer dates.",
		Tools:        registry, MaxSteps: 2, ToolConcurrency: 1,
		Options: []core.Option{core.WithMaxTokens(200)},
	})
}
```

With a model that supports tool calls, the first step can request `shipment_status` with `{"order":"A104"}`. The next step receives that result and can answer “A104 has shipped.” The number of steps is an upper bound. The model may answer directly or ask for more work. Check the stop reason and required evidence before returning a reply.

```go
result, err := Reply(ctx, model, question, account.ShipmentStatus)
if err != nil { return err }
if result.StoppedBy != "completed" || len(result.ToolResults) == 0 {
    return errors.New("shipment status could not be confirmed")
}
return c.OK(result.Text)
```

Presence of a tool result proves a call was attempted. Verify its success and the requested order ID if confirmation is mandatory. For a known order, a simpler alternative is to do the lookup in application code and use the SDK for wording alone.

```go
result, err := ai.GenerateText(ctx, ai.GenerateTextRequest{
    Model: model, Instructions: "Summarize the verified shipping record.",
    Prompt: record, MaxSteps: 1,
})
```

Use [structured output](/docs/ai-workflows-mcp/structured-output) when a downstream service needs fields. Use [streaming](/docs/ai-workflows-mcp/streaming) when the browser can display a draft incrementally.

## Design a two-step request

One generation step consists of a model response and any tools it requests. For a factual question, the model may first ask the application for information and return no prose. The application executes the lookup. The next model response can then explain the result to the customer.

[GenerateText](/reference/ai#GenerateText) runs this loop for a single request. Its `Model` accepts a [provider](/docs/ai-workflows-mcp/providers), a [routed model](/docs/ai-workflows-mcp/gateway) or a scripted fake. For native tool calls, select a model implementing `core.ToolLLM`.

Keep access to application data inside the handler. In this example the only permitted order is A104. A production handler would resolve the caller's account from trusted request context and include it in the database lookup. The model supplies a candidate order ID, never the authority to view that order.

## Execute a lookup and inspect the next prompt

Save `generate_text_test.go` and run `go test -v /path/to/generate_text_test.go` from the Forest repository root. Both model turns are local. The registry still invokes a real Go handler.

```go
package example_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

func TestShipmentReply(t *testing.T) {
	registry := tools.NewRegistry()
	lookup := tools.Build("shipment_status").
		Description("Read the shipment status for an order visible to the caller.").
		Param("order", "string", "Order identifier").
		Handler(func(ctx context.Context, input string) (string, error) {
			if input != "A104" {
				return "", errors.New("order unavailable")
			}
			return "shipped", nil
		}).Create()
	if err := registry.Register(lookup); err != nil {
		t.Fatal(err)
	}

	model := ai.NewFakeModel().
		RespondToolCall("status-1", "shipment_status", map[string]string{"order": "A104"}).
		RespondText("A104 has shipped.")
	result, err := ai.GenerateText(t.Context(), ai.GenerateTextRequest{
		Model: model, Tools: registry, MaxSteps: 2,
		Instructions: "Check each order before answering.",
		Prompt:       "Where is order A104?",
		OnStepFinish: func(step ai.StepResult) {
			t.Logf("step %d ran %d tools", step.StepNumber, len(step.ToolResults))
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.StoppedBy != "completed" || len(result.Steps) != 2 ||
		result.Text != "A104 has shipped." {
		t.Fatalf("unexpected result %#v", result)
	}
	last := model.LastCall()
	if last == nil || len(last.Messages) != 3 {
		t.Fatal("missing second-turn history")
	}
	msg := last.Messages[2]
	if msg.Role != core.RoleTool || msg.ToolCallID != "status-1" || msg.Content != "shipped" {
		t.Fatalf("unexpected result turn %#v", msg)
	}
}
```

Expect `step 1 ran 1 tools` followed by `step 2 ran 0 tools`. Try changing the order in the scripted call to `A105`. The scripted final answer stays the same, but the last assertion exposes the failed lookup. In a real assistant, inspect tool errors and require appropriate evidence before presenting a confident answer.

The tool builder unwraps a single string argument, so the handler receives `A104` directly. Adding a second parameter changes the handler input to the JSON object. See `go test ./tools -run TestBuilderHandler_ -v` before changing a registered schema.

## Choose the stopping rule

[EffectiveMaxSteps](/reference/ai#GenerateTextRequest.EffectiveMaxSteps) applies the first matching rule below. A response without tool calls can complete the run earlier.

| Request | Maximum model steps |
| --- | --- |
| Positive `MaxSteps` | The exact configured cap |
| One or more `StopWhen` predicates without an explicit cap | 20 |
| At least one registered tool and no other limit | 5 |
| Text only | 1 |

With `MaxSteps: 1` the example can perform the lookup but cannot ask the model to summarize it. Inspect `StoppedBy` before assuming `Text` contains a final answer. A stop condition, an approval request and a budget error need different handling. `FinishReason` records the provider's reason for the last response.

## Continue a conversation safely

Set `Messages` to the prior turn history and `Prompt` to the new user message. Forest appends a nonempty prompt after the supplied messages. Including the latest question in both places duplicates it. `Instructions` takes precedence over `System` when both are provided. Preserve the returned assistant and tool messages together, including call IDs and provider metadata.

Tool calls from a single response can execute concurrently. The default concurrency is 16 and results retain model order. Set `ToolConcurrency: 1` when the handlers must run serially. If one action depends on the outcome of another, split them into separate steps and use `PrepareStep` to control what is available.

For side effects, configure `NeedsApproval` and examine `PendingApprovals`. Ungated calls in the same step can still run. A paused result is not evidence that every requested operation remains untouched.

## Exercise the loop

```bash
go test ./ai -run 'Test(GenerateText_ToolsDefaultMaxSteps|ApproveAndResume_MixedStep|ToolLoopAgent_PrepareStepStopWhenAndApproval)$' -v
```

Explore [LumberBot](/examples/16_ai_support_agent) for a support workflow. Continue to [streaming](/docs/ai-workflows-mcp/streaming) to render progress or [budgets and guardrails](/docs/ai-workflows-mcp/budgets-guardrails) to interrupt a run.
