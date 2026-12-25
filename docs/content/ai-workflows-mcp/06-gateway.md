# Gateway fallback and recovery

Route a failed request to a second model, inspect the recorded attempts, and verify which provider handles the next request.

## Configure a primary and a backup

Create the gateway once for the process. Here a support desk prefers OpenAI for short drafts and uses Anthropic as its backup. Supply two approved deployment IDs and load credentials from your service configuration. The names in `DefaultModels` give each provider its own implementation of the same `draft` workload.

```go
package example

import (
	"context"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/gateway"
)

type DraftConfig struct {
	PrimaryKey, PrimaryModel string
	BackupKey, BackupModel   string
}

func NewDraftGateway(cfg DraftConfig) (*gateway.Gateway, error) {
	if cfg.PrimaryKey == "" || cfg.BackupKey == "" || cfg.PrimaryModel == "" || cfg.BackupModel == "" {
		return nil, errors.New("configure both draft providers")
	}
	return gateway.New(gateway.Config{
		CooldownDuration: 45 * time.Second,
		Providers: []gateway.ProviderConfig{
			{Name: "openai", APIKey: cfg.PrimaryKey, DefaultModels: map[string]string{"draft": cfg.PrimaryModel}},
			{Name: "anthropic", APIKey: cfg.BackupKey, DefaultModels: map[string]string{"draft": cfg.BackupModel}},
		},
	}), nil
}

func Draft(ctx context.Context, gw *gateway.Gateway, prompt string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	model := gw.Model("openai/draft", gateway.RoutingOptions{
		Fallbacks: []string{"anthropic/draft"},
	})
	return model.Generate(ctx, prompt, core.WithMaxTokens(200))
}
```

For a temporary failure with enough time remaining, a successful backup call returns the draft through the same Go interface. If a response includes regulated customer information, check that both destinations are approved before adding the fallback. Give the entire operation a deadline so the backup cannot extend the request indefinitely.

## Inspect the provider state

Use `Candidates()` to inspect the [routing plan](/docs/ai-workflows-mcp/routing) before sending traffic and `Stats()` to inspect the observed behavior afterwards. The statistics belong to the gateway. Simultaneous callers contribute to the same counters.

```go
for name, stats := range gw.Stats() {
    slog.Info("draft provider", "name", name,
        "calls", stats.Requests, "failed", stats.Failures,
        "cooldown_until", stats.CooldownUntil)
}
```

For a single configured provider with no explicit fallback list, a provider-qualified model such as `gw.Model("openai/draft")` keeps the request on that provider. To use the built-in environment discovery path, use `gateway.NewFromEnv()` and review the resulting providers and credential fallback policy before enabling it.

## Decide what may fail over

A support assistant should keep drafting replies when one provider is overloaded. A malformed request should fail promptly so the caller can fix it. Forest distinguishes these outcomes at the gateway boundary. The distinction depends on the error a provider returns.

Build a [gateway.Gateway](/reference/gateway#Gateway) once for the application. It owns the provider registry and its in-memory observations. Calling [Model](/reference/gateway#Gateway.Model) produces a routed model that fits the same `core.LLM` interface as a direct client. You can pass it to [GenerateText](/docs/ai-workflows-mcp/generate-text) without changing the prompt or history.

Use explicit [ProviderConfig](/reference/gateway#ProviderConfig) entries when a service has a defined list of destinations. For development, `gateway.NewFromEnv()` registers OpenAI, Anthropic and Google when their corresponding environment keys are present. Google reads `GEMINI_API_KEY` before `GOOGLE_API_KEY`. Setting `AI_GATEWAY_API_KEY` adds the Vercel proxy and `AI_GATEWAY_URL` overrides its URL. If the process registers no suitable provider, model construction still succeeds. The first request reports that no eligible provider is registered.

## Reproduce a temporary outage

Save the following as `gateway_test.go` and run `go test -v /path/to/gateway_test.go` from your Forest checkout. The primary simulates a 503. The backup has exactly two scripted responses, so an extra call is observable.

```go
package example_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/gateway"
)

func TestDeskFailover(t *testing.T) {
	busy := &core.ProviderError{Status: 503, Cause: errors.New("busy")}
	primary := ai.NewFakeModel().RespondError(busy)
	backup := ai.NewFakeModel().
		RespondText("First draft", core.Usage{TotalTokens: 11}).
		RespondText("Second draft", core.Usage{TotalTokens: 13})
	gw := gateway.New(gateway.Config{
		CooldownDuration: time.Minute,
		Providers: []gateway.ProviderConfig{
			{Name: "east", Factory: func(string, string) core.LLM { return primary }},
			{Name: "west", CostPer1K: 0.01,
				Factory: func(string, string) core.LLM { return backup }},
		},
	})
	model := gw.Model("east/draft", gateway.RoutingOptions{
		Fallbacks: []string{"west/draft"},
	})
	for _, want := range []string{"First draft", "Second draft"} {
		got, err := model.Generate(t.Context(), "Draft a pickup reminder.")
		if err != nil || got != want {
			t.Fatalf("got %q, %v", got, err)
		}
	}
	stats := gw.Stats()
	if primary.CallCount() != 1 || stats["east"].Failures != 1 ||
		stats["west"].Successes != 2 || stats["west"].TotalTokens != 24 {
		t.Fatalf("unexpected attempts %#v", stats)
	}
	t.Logf("backup estimate $%.5f", stats["west"].EstimatedCostUSD)
}
```

Expect `backup estimate $0.00024`. The first request tries east and then west. On the next request east is still cooling down, so west runs first. No timer needs to fire for the assertion to pass.

## Understand what cooldown changes

The gateway resolves candidates for each operation, separates active and cooling providers, then attempts the active group first. Cooling providers remain eligible when all active choices fail. A successful request clears that provider's cooldown. A zero `CooldownDuration` leaves cooldown disabled.

Cooldown belongs to a provider name. Two aliases served by the same provider share it. A new gateway instance starts with fresh counters and no knowledge of the outage. Creating one gateway per request defeats both recovery ordering and useful statistics.

Try changing the fixture's status to 401. The first call should now return the original error and leave the backup untouched. A non-temporary [core.ProviderError](/reference/core#ProviderError) exits early, before normal failure accounting. An arbitrary Go error does not carry the same classification. Give custom adapters typed errors when the distinction matters.

## Budget the total wait

The HTTP adapters can retry a transient rejection before the gateway receives it. A routed attempt can therefore contain several HTTP attempts. An additional service retry can repeat the entire route. Put a deadline around the complete operation and choose which layer owns each retry.

| Observation | What to inspect |
| --- | --- |
| A provider has no recorded failure after a rejected call | Check for a permanent provider error, cancellation or unsupported operation |
| The backup served a request first | Compare candidate order with `CooldownUntil` at request time |
| Costs look lower than invoices | `CostPer1K` is a flat estimate based on reported total tokens. Use [model pricing](/docs/ai-workflows-mcp/budgets-guardrails) for separate input and output rates. |
| First words arrived and the answer stopped | Once a stream opens, later failures travel through the stream. The gateway cannot retract already delivered text. |

## Verify the recovery policy

[Stats](/reference/gateway#Gateway.Stats) returns a snapshot. Successful latency measurements use an exponentially weighted average after the first success. For more detail, the gateway emits one model span per provider attempt. Inspect the route before interpreting a slow overall call as one slow model.

```bash
go test ./gateway -run 'Test(Gateway_RoutingFallbacksAndBYOK|UsageRecordedForAllCalls|Trace_OneLLMSpanPerAttempt|Trace_StreamAndEmbedSpans)$' -v
```

Continue to [candidate selection](/docs/ai-workflows-mcp/routing) to test aliases and destination restrictions before intentionally simulating failures.
