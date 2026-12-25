# Inject named models and embedders

Give two handlers a shared model registry, route a failed chat call to a backup and verify which settings and embedding dimensions reach the provider.

## Register named models once for the application

Use separate names for a short notice, its fallback and the embedding space used by the park handbook. Pass provider clients into a module factory during startup. The application can switch deployments behind those names while the controllers continue to request the same capability.

```go
package example

import (
	"context"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
)

func RangerAI(primary, backup core.LLM, search core.Embedder) *forest.Module {
	return ai.ModuleWithConfig(ai.ModuleConfig{
		DefaultModel: "summaries",
		Models: map[string]ai.ModelConfig{
			"summaries": {Model: primary, MaxOutputTokens: 100, Fallback: "reserve"},
			"reserve":   {Model: backup},
		},
		DefaultEmbedder: "handbook",
		EmbeddingModels: map[string]core.Embedder{"handbook": search},
		Defaults:        ai.DefaultsConfig{Timeout: 15 * time.Second, MaxOutputTokens: 256},
	})
}

func Summarize(ctx context.Context, svc *ai.Service, notice string) (string, error) {
	result, err := svc.GenerateText(ctx, ai.ServiceGenerateRequest{
		ModelName: "summaries",
		GenerateTextRequest: ai.GenerateTextRequest{
			Instructions: "Summarize the notice. Preserve trail names, dates and closure times.",
			Prompt:       notice,
		},
	})
	if err != nil {
		return "", err
	}
	return result.Text, nil
}
```

Import the returned module with the rest of the application. A constructor that accepts `*ai.Service` receives the registry-backed service through dependency injection. A standalone command can resolve it directly after bootstrap.

```go
app, err := forest.CreateApplicationContext(ctx, []*forest.Module{
    RangerAI(chat, backupChat, handbookEmbedder),
})
if err != nil { return err }
defer app.Close(context.Background())
service, err := forest.Resolve[*ai.Service](app.Container())
if err != nil { return err }
summary, err := Summarize(ctx, service, notice)
```

The summaries route gets the 100-token model setting in preference to the 256-token module default. A missing model name uses `DefaultModel`. An unknown explicit name is an error. Use a stable alias at application boundaries and check the configured names before starting background work.

## Use the registry from an indexing job

```go
batch, err := service.EmbedMany(ctx, "handbook", paragraphs)
if err != nil { return err }
return index.Store(ctx, articleID, batch.Embeddings)
```

A chat fallback can produce a different sentence without changing the response type. An embedding fallback can produce an incompatible vector space even at the same dimension. Keep index versions tied to an explicit embedding deployment and rebuild the index before switching aliases.

## Choose a name for the job

A ranger wants a short description for each trail. An indexer wants a vector for each document. One controller may use both. Keep the client objects and provider settings in the application's composition root. Give the service names that describe the work, such as `summaries` and `handbook`. Keep the external provider's model identifiers in the configuration used to construct its client.

[ModuleWithConfig](/reference/ai#ModuleWithConfig) registers an [ai.Service](/reference/ai#Service) with Forest. Dependency injection supplies the same service to constructors that accept `*ai.Service`. Its chat and embedding registries have independent defaults. An empty model name chooses the configured default for the operation. Use an explicit name when an index depends on a particular vector space.

## Observe fallback through the real container

Save `registry_test.go` and run `go test -v registry_test.go`. The test creates a standalone application, scripts a failure and inspects what the second model actually received. No HTTP routes or model credentials are needed.

```go
package example_test

import (
    "errors"
    "testing"
    "time"

    "github.com/nuulabhq/goforest"
    "github.com/nuulabhq/goforest/ai"
    "github.com/nuulabhq/goforest/core"
)

func TestRangerRegistry(t *testing.T) {
    primary := ai.NewFakeModel().RespondError(errors.New("provider unavailable"))
    backup := ai.NewFakeModel().RespondText("Cedar Loop is open.")
    module := ai.ModuleWithConfig(ai.ModuleConfig{
        DefaultModel: "summaries",
        Models: map[string]ai.ModelConfig{
            "summaries": {Model: primary, Fallback: "reserve", MaxOutputTokens: 80},
            "reserve": {Model: backup},
        },
        DefaultEmbedder: "handbook",
        EmbeddingModels: map[string]core.Embedder{
            "handbook": ai.NewFakeEmbedder(16),
            "research": ai.NewFakeEmbedder(32),
        },
        Defaults: ai.DefaultsConfig{MaxOutputTokens: 256, Timeout: time.Second},
    })
    ctx := t.Context()
    app, err := forest.CreateApplicationContext(ctx, []*forest.Module{module})
    if err != nil { t.Fatal(err) }
    defer app.Close(ctx)
    service, err := forest.Resolve[*ai.Service](app.Container())
    if err != nil { t.Fatal(err) }
    req := ai.ServiceGenerateRequest{
        GenerateTextRequest: ai.GenerateTextRequest{Prompt: "Summarize today's notice."},
    }
    result, err := service.GenerateText(ctx, req)
    if err != nil || result.Text != "Cedar Loop is open." { t.Fatal(result, err) }
    last := backup.LastCall()
    if last == nil || last.Options.MaxTokens != 80 || primary.CallCount() != 1 {
        t.Fatal("unexpected request", last)
    }
    stats := service.Stats()["summaries"]
    if stats.Fallbacks != 1 { t.Fatal(stats) }

    one, err := service.Embed(ctx, "", "trail maintenance")
    if err != nil || len(one.Embedding) != 16 { t.Fatal(one, err) }
    batch, err := service.EmbedMany(ctx, "research", []string{"bridge", "cabin"})
    if err != nil || len(batch.Embeddings) != 2 || len(batch.Embeddings[0]) != 32 {
        t.Fatal(batch, err)
    }
    req.ModelName = "retired"
    if _, err := service.GenerateText(ctx, req); err == nil {
        t.Fatal("unknown model silently accepted")
    }
}
```

The default model has a limit of 80 tokens and the module supplies 256. The model-level setting wins. Forest resolves the request before handing it to the fallback chain. The backup therefore sees 80. Remove the model-level setting and update the assertion to 256 to test inheritance. For call-specific values use the request options and inspect the resulting provider request.

## Keep fallbacks and budgets understandable

The failed primary call and successful reply describe different events. Preserve the selected model name and service statistics with the request trace. A successful reply may hide sustained provider failures. Compare primary, backup and timeout cases with different fake replies so the test can identify the route.

When using registry fallback, check [pricing and budget behavior](/docs/ai-workflows-mcp/budgets-guardrails) for the selected configuration. Do not assume that a successful fallback is free or that every model reports comparable usage. If you layer a [gateway](/docs/ai-workflows-mcp/gateway) beneath the registry, count attempts at both levels and set an overall deadline.

## Change an embedding model safely

The two output lengths deliberately differ. An existing 16-dimensional index cannot accept the new 32-dimensional vectors. Even equal lengths do not establish that two models use the same representation. Build a separate index with the intended model, re-embed the documents and compare retrieval for a known query set before directing new searches to it. Keep the older index available during the transition.

Use `go test -v ./ai -run TestAIServiceRegistryResilienceFallbacksAndEmbeddings` from the Forest checkout for a second example including retries and structured output.
