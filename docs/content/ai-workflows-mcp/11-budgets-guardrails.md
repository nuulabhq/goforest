# Budgets and guardrails

Mask contact details before a model call, calculate a sample token cost, and stop an over-budget run before its requested action executes.

For per-tenant reservations, dynamic tools and compaction in v0.6.0, follow [context budgeting](/docs/ai-workflows-mcp/context-budgeting).

## Limit a support summary

A help desk needs a short summary for an internal queue. Remove fields the model does not need before building the prompt. Apply a text policy to the remaining message and set limits for both the next response and the entire run. Load the actual model prices from application configuration.

```go
package example

import (
	"context"
	"errors"
	"regexp"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
)

type Summarizer struct {
	Model    core.LLM
	Prices   ai.Pricing
	LimitUSD float64
}

var privateNote = regexp.MustCompile("(?i)private-note")

func (s Summarizer) Summarize(ctx context.Context, message string) (*ai.GenerateTextResult, error) {
	if s.LimitUSD <= 0 {
		return nil, errors.New("a positive spending limit is required")
	}
	return ai.GenerateText(ctx, ai.GenerateTextRequest{
		Model: s.Model, Instructions: "Summarize the issue in two sentences.", Prompt: message,
		Guardrails: ai.TextPolicy(privateNote, true),
		Options:    []core.Option{core.WithMaxTokens(160)},
		Pricing:    &s.Prices,
		Budget:     &ai.Budget{MaxCostUSD: s.LimitUSD, MaxTotalTokens: 2000},
	})
}
```

For “Write to alex@example.org about A104,” the text policy replaces the address with `[EMAIL]`. A matching private note causes an input rejection before generation. The reply limit is a provider option. The cumulative budget is checked using the usage the provider reports, which may arrive after a billable request.

## Account for a failed run

Keep the returned result alongside the error. A budget failure can carry usage and step details useful for reconciliation. Keep rejected content out of logs and avoid blindly retrying a request that already exceeded the allowed cost.

```go
summary, err := service.Summarize(ctx, customerText)
if summary != nil {
    usage.Record(summary.Usage, summary.CostUSD)
}
if errors.Is(err, ai.ErrBudgetExceeded) {
    return queueForManualReview(ctx, ticketID)
}
if err != nil { return err }
return saveSummary(ctx, ticketID, summary.Text)
```

If your own organization identifiers need masking, extend the input callback without discarding the existing checks.

```go
policy := ai.TextPolicy(privateNote, true)
check := policy.Input
policy.Input = func(ctx context.Context, text string) (string, error) {
    clean, err := check(ctx, text)
    if err != nil { return "", err }
    return accountPattern.ReplaceAllString(clean, "[ACCOUNT]"), nil
}
```

Configure that policy before sharing it across requests. For budgets shared by several requests or users, account for concurrent work and stored usage outside this per-run budget.

## Separate input review, output review and spend

A support assistant needs to read a ticket, propose a reply and occasionally request an action. These stages have different controls. [Guardrails](/reference/ai#Guardrails) can transform the text sent to the model or reject a response. [Pricing](/reference/ai#Pricing) translates reported token usage into an estimated cost. [Budget](/reference/ai#Budget) checks aggregate usage after each model response.

The order is important. A budget can stop the next action but the model has already produced the current response. A provider-side output limit and a deadline help bound individual attempts. For a shared monthly allowance, maintain an external account of usage and concurrent reservations. Each SDK run has its own accumulated totals.

## Test masking and an interrupted tool call

The example uses fictional rates to make the calculation easy to verify. Save `budget_test.go` and run `go test -v /path/to/budget_test.go` from the checkout. No billing system is involved.

```go
package example_test

import (
	"context"
	"errors"
	"math"
	"regexp"
	"testing"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

func TestTicketAllowance(t *testing.T) {
	model := ai.NewFakeModel().RespondToolCall("n1", "notify", map[string]string{
		"order": "A104",
	}, core.Usage{InputTokens: 1000, CacheReadTokens: 400, OutputTokens: 100})
	registry := tools.NewRegistry()
	executed := false
	if err := registry.Register(tools.Build("notify").
		Param("order", "string", "Order ID").
		Handler(func(context.Context, string) (string, error) {
			executed = true
			return "sent", nil
		}).Create()); err != nil {
		t.Fatal(err)
	}
	result, err := ai.GenerateText(t.Context(), ai.GenerateTextRequest{
		Model: model, Tools: registry,
		Prompt:     "Update alex@example.org about order A104",
		Guardrails: ai.TextPolicy(regexp.MustCompile("private-note"), true),
		Pricing: &ai.Pricing{
			InputPerMillion: 2, CachedInputPerMillion: 0.5, OutputPerMillion: 6,
		},
		Budget: &ai.Budget{MaxCostUSD: 0.0019},
	})
	if !errors.Is(err, ai.ErrBudgetExceeded) || result == nil {
		t.Fatalf("wanted budget error with result, got %v", err)
	}
	if executed || result.StoppedBy != "budget" || math.Abs(result.CostUSD-0.002) > 1e-9 {
		t.Fatalf("executed=%v, result=%#v", executed, result)
	}
	sent := model.LastCall()
	if sent == nil || sent.Messages[0].Content != "Update [EMAIL] about order A104" {
		t.Fatal("customer address reached the model")
	}
	t.Logf("estimated cost $%.4f after %d step", result.CostUSD, len(result.Steps))
}
```

Expect `estimated cost $0.0020 after 1 step`. The handler never runs. Forest includes the over-budget step in the result and returns an error that matches `ErrBudgetExceeded`. Keep the usage for accounting and avoid displaying the interrupted reply as a confirmed action.

## Reconcile the numbers

The model reported 1,000 input tokens, including 400 cached reads, and 100 output tokens. The configured rates are per million.

| Category | Calculation | Example cost |
| --- | --- | --- |
| Uncached input | 600 × 2 ÷ 1,000,000 | $0.0012 |
| Cached reads | 400 × 0.5 ÷ 1,000,000 | $0.0002 |
| Output | 100 × 6 ÷ 1,000,000 | $0.0006 |

A zero cached-read price falls back to the normal input rate. Cache writes add a separate charge when their rate is positive. A nil pricing configuration calculates zero, so a cost-only budget needs pricing and provider usage to be meaningful.

A positive hard limit trips when the measured value **exceeds** the limit. The [MaxTokens](/reference/ai#MaxTokens) and [MaxCost](/reference/ai#MaxCost) stop conditions instead use greater-than-or-equal comparisons after the step's tool processing. Choose a hard budget when the action itself must be blocked. Total-token checks can fall back to input plus output when the provider omits the total.

## Understand the limits of text masking

[TextPolicy](/reference/ai#TextPolicy) checks a regular expression before applying optional email and US Social Security number masking. Its input hook covers system instructions, message content and text parts. Binary attachments, arbitrary metadata and external logs require separate treatment. Use synthetic records when testing those paths.

On output, the policy can rewrite visible text. It rejects tool arguments if masking would change their JSON. That prevents executing a modified identifier. An output hook buffers the whole response before releasing text, so a [streaming UI](/docs/ai-workflows-mcp/streaming) may receive one combined delta.

## Put defaults in a service

For several named models, use [NewServiceWithConfig](/reference/ai#NewServiceWithConfig). Set shared budgets and guardrails in `Defaults` and more specific ones on each `ModelConfig`. An explicit request configuration takes precedence. Exercise both the default and fallback paths with representative usage before deploying a new configuration.

```bash
go test ./ai -run 'Test(AIPricingAndBudgetEnforcement|AIServiceRegistryResilienceFallbacksAndEmbeddings)$' -v
```

Compare estimates in the [AI playground](/playground?tab=ai) and preserve the failure case with [offline tests](/docs/ai-workflows-mcp/testing).
