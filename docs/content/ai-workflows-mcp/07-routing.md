# Route models and embeddings

Assign chat and search workloads to approved models, preview the candidate order and choose a fallback policy before sending traffic.

## Define a routing policy for one workload

Make a named workload such as `draft` available on two providers. Each provider can use a different model ID, cost estimate and allowed operation. Keep the embedding route explicit so every new query remains compatible with the existing index.

```go
package example

import (
	"errors"

	"github.com/nuulabhq/goforest/gateway"
)

type Deployment struct {
	Key, Model    string
	EstimatedCost float64
}

func DeskRoutes(primary, alternate Deployment, embedding string) (*gateway.RoutedModel, *gateway.RoutedModel, error) {
	if primary.Model == "" || alternate.Model == "" || embedding == "" {
		return nil, nil, errors.New("all model IDs are required")
	}
	gw := gateway.New(gateway.Config{Providers: []gateway.ProviderConfig{
		{Name: "openai", APIKey: primary.Key, CostPer1K: primary.EstimatedCost,
			DefaultModels: map[string]string{"draft": primary.Model, "embedding": embedding}},
		{Name: "anthropic", APIKey: alternate.Key, CostPer1K: alternate.EstimatedCost,
			DefaultModels: map[string]string{"draft": alternate.Model}},
	}})
	draft := gw.Model("draft", gateway.RoutingOptions{
		Only: []string{"openai", "anthropic"}, Sort: gateway.SortCost,
	})
	search := gw.EmbeddingModel("openai/default")
	if len(draft.Candidates()) == 0 || len(search.Candidates()) == 0 {
		return nil, nil, errors.New("no eligible deployment")
	}
	return draft, search, nil
}
```

At startup, review the resulting provider and concrete model IDs. This does not send a prompt. The first eligible chat candidate should be the lower-cost deployment for distinct positive estimates. Credentials, quotas and actual feature support still need an integration check.

```go
for _, target := range draft.Candidates() {
    slog.Info("candidate", "provider", target.Provider,
        "model", target.Model, "customer_key", target.BYOK)
}
vector, err := search.EmbedQuery(ctx, question)
if err != nil { return err }
passage, err := index.Nearest(ctx, vector)
if err != nil { return err }
answer, err := draft.Generate(ctx, "Answer from this record: "+passage+"\n"+question)
```

To enforce a single approved destination for one request, construct a more restrictive route from the same gateway instead of relying on a preference order.

```go
privateDraft := gw.Model("draft", gateway.RoutingOptions{Only: []string{"openai"}})
```

An empty candidate set is a configuration problem. Check spelling, provider registration and workload aliases before retrying. Use [gateway recovery](/docs/ai-workflows-mcp/gateway) to distinguish that case from a temporary failure of a valid candidate.

## Start with a workload name

A support team wants to choose a fast model for drafts and a separate embedding model for search. Hard-coding upstream model IDs in every handler makes a change of provider expensive. Give each registered provider a `DefaultModels` map. Use `default` for its chat model, `embedding` for vectors and application names such as `draft` for other workloads.

[ParseModelID](/reference/gateway#ParseModelID) splits a specification at the first slash. The provider name is normalized and `gemini` becomes `google`. A specification such as `west/team/small` selects provider `west` and leaves `team/small` intact.

| Input to the gateway | How it finds a group |
| --- | --- |
| `east/draft` | Resolve the alias at east. A configured Vercel proxy can also serve the full upstream specification. |
| `draft` | Select providers declaring that alias. For a known model family Forest can also infer the owner. |
| `default` or empty | Resolve each eligible provider's default for this operation |
| An unrecognized bare name | Without an inferred family or alias, the gateway tries eligible providers using that name |

This last case matters when a workload name is misspelled. A nonempty candidate list cannot prove that a remote model exists.

## Inspect the plan offline

Save `routing_test.go` and run `go test -v /path/to/routing_test.go` from your checkout. [Candidates](/reference/gateway#RoutedModel.Candidates) computes a plan without constructing a client. The test installs factories that fail immediately if the planner ever starts issuing requests.

```go
package example_test

import (
	"testing"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/gateway"
)

func TestDraftPlan(t *testing.T) {
	unexpected := func(string, string) core.LLM {
		t.Fatal("planning should not instantiate a client")
		return nil
	}
	gw := gateway.New(gateway.Config{Providers: []gateway.ProviderConfig{
		{Name: "east", Priority: 10, CostPer1K: 0.02, Factory: unexpected,
			DefaultModels: map[string]string{"draft": "e-fast", "embedding": "e-index"}},
		{Name: "west", CostPer1K: 0.01, Factory: unexpected,
			DefaultModels: map[string]string{"draft": "w-fast"}},
	}})
	ranked := gw.Model("draft", gateway.RoutingOptions{
		Sort:      gateway.SortCost,
		Fallbacks: []string{"east/deep", "east/e-fast"},
	}).Candidates()
	if len(ranked) != 3 || ranked[0].Model != "w-fast" ||
		ranked[1].Model != "e-fast" || ranked[2].Model != "deep" {
		t.Fatalf("unexpected plan %+v", ranked)
	}
	restricted := gw.Model("draft", gateway.RoutingOptions{
		Only: []string{"east"}, Fallbacks: []string{"west/archive"},
	}).Candidates()
	if len(restricted) != 1 || restricted[0].Provider != "east" {
		t.Fatalf("unexpected destination %+v", restricted)
	}
	search := gw.EmbeddingModel("east/default").Candidates()
	if len(search) != 1 || search[0].Model != "e-index" {
		t.Fatalf("unexpected embedding alias %+v", search)
	}
}
```

The cheaper west model wins the first comparison despite east's higher priority. The east backup remains behind both primary candidates. The repeated `east/e-fast` entry disappears because Forest deduplicates a resolved provider, model and credential combination. The restricted plan excludes west even though it is explicitly listed as a fallback.

## Control the order

Each primary or fallback specification produces a group. Within a sortable group, Forest applies the following rules in order.

1. `Only` restricts eligible destinations. `Order` ranks named providers ahead of unlisted ones. An order is a preference, so unlisted providers can still be called.
2. `SortCost` prefers a smaller `CostPer1K`. `SortLatency` prefers lower measured latency. `SortUptime` prefers a larger success fraction. A fresh provider starts with zero observed latency and an uptime score of one. Configure costs explicitly, since omitted costs sort as zero.
3. Higher `Priority` wins remaining ties, followed by provider name. Explicit provider specifications normally keep the direct provider ahead of the proxy unless an order or sort overrides that preference.

The [fallback guide](/docs/ai-workflows-mcp/gateway) explains a final runtime adjustment. `Candidates` ignores cooldowns, so the first listed target can differ from the first live attempt.

## Separate credentials and operations

With a `BYOKKey`, the gateway places the supplied credential first. If `AllowBYOKFallback` is enabled and a platform `APIKey` exists, a second candidate can use the platform credential. A permanent provider rejection can still terminate execution before the second candidate. Inspect the `BYOK` flag on a candidate instead of logging a key.

Per-call [RoutingOptions](/reference/gateway#RoutingOptions) replace nonempty lists from the gateway defaults. Passing an empty list does not clear a configured fallback. Passing false does not turn off an inherited true `AllowBYOKFallback`. Use separate gateway configurations when two services must have different credential policies.

For vector search, prefer [EmbeddingModel](/reference/gateway#Gateway.EmbeddingModel). The planner accepts a potential embedding provider when it has an embedding factory or a chat factory. At execution time, a chat factory's returned client still has to implement `core.Embedder`. The example checks the alias only. Before deployment, verify that every permitted fallback produces compatible vectors for the index.

## Exercise the edge cases

```bash
go test ./gateway -run 'Test(BareAndDefaultSpecs_DeterministicPriorityOrder|FallbacksStayAfterPrimaryWithOrder|Embeddings_FailoverAndModelResolution|SortStrategies_MissingStatsDoNotPanic)$' -v
```

Use the [Gemini embedding test](/docs/ai-workflows-mcp/gemini) to check query and document settings independently before adding a second vector provider.
