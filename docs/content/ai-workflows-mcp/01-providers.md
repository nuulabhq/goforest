# LLM providers and capabilities

Choose the smallest Go interface that can carry your request, then verify what survives a round trip through the AI SDK.

## Write a provider-independent reply service

Pass a configured model into your service. A support desk already has order status in its database, so the model only needs to turn verified facts into a short response. Keep the request deadline and output limit in the service. Keep provider credentials and model selection in startup code.

```go
package example

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/core"
)

type ReplyDesk struct{ Model core.LLM }

func (d ReplyDesk) Draft(ctx context.Context, status, question string) (string, error) {
	if strings.TrimSpace(status) == "" {
		return "", errors.New("order status required")
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	return d.Model.GenerateChat(ctx, []core.Message{
		{Role: core.RoleSystem, Content: "Reply briefly using the order record. Do not invent a delivery date."},
		{Role: core.RoleUser, Content: "Order record: " + status + "\nCustomer question: " + question},
	}, core.WithMaxTokens(120))
}
```

At startup, use a configured [OpenAI](/docs/ai-workflows-mcp/openai), [Anthropic](/docs/ai-workflows-mcp/anthropic) or [Gemini](/docs/ai-workflows-mcp/gemini) client. Each implements [core.LLM](/reference/core#LLM). The model can be reused across requests while each call receives its own messages.

```go
desk := ReplyDesk{Model: openai.New("", openai.WithModel(cfg.ChatModel))}
draft, err := desk.Draft(ctx, "Order 104 shipped on Tuesday", "Has my order left?")
if err != nil { return err }
return c.OK(draft)
```

The return value is a string such as “Order 104 shipped on Tuesday.” To attribute token use to the request, ask for a richer capability at the point of construction. Reject an incompatible model early if usage reporting or tool calling is required.

```go
native, ok := desk.Model.(core.ToolLLM)
if !ok { return errors.New("the support desk requires native tool calling") }
reply, err := native.GenerateWithTools(ctx, core.ModelRequest{
    Messages: []core.ChatMessage{{Role: core.RoleUser, Content: prompt}},
})
if err != nil { return err }
recordUsage(reply.Model, reply.Usage)
```

A successful type assertion identifies the adapter’s methods. Some compatible endpoints omit usage, and individual model deployments can reject particular options. Verify each selected model against the operations you enable.

## Choose what your application needs back

Suppose a support desk needs a short reply to a customer. A string is enough to display the reply. Now add a token allowance, a tool for checking order status and a browser that displays progress. A single string cannot tell the desk how many tokens it used, which tool ran or whether the stream ended successfully.

Forest separates these requirements into Go interfaces. Accept the interface for the operation you perform. At the boundary where your application chooses a client, check any additional requirements before handling the first customer request.

| Task | Interface | Result to keep |
| --- | --- | --- |
| Complete a prompt or conversation | [core.LLM](/reference/core#LLM) | Text from `Generate` or `GenerateChat` |
| Show text as it arrives | `core.LLM` | A channel of strings from `Stream` or `StreamChat` |
| Inspect usage or invoke native tools | [core.ToolLLM](/reference/core#ToolLLM) | A `ModelResponse` containing text, calls, usage and provider state |
| Detect a stream failure after the first chunk | [core.ToolStreamer](/reference/core#ToolStreamer) | Deltas followed by an error or final response |
| Index documents and search them | [core.Embedder](/reference/core#Embedder) | A vector per text or one query vector |
| Choose dimensions and inspect embedding costs | [core.UsageEmbedder](/reference/core#UsageEmbedder) | Vectors plus model identity and reported usage |
| Turn audio into a transcript | [core.Transcriber](/reference/core#Transcriber) | A transcription response from `Transcribe` |
| Request spoken output | [core.SpeechSynthesizer](/reference/core#SpeechSynthesizer) | A speech response from `Synthesize` |
| Request a generated image | [core.ImageGenerator](/reference/core#ImageGenerator) | An image response from `GenerateImage` |

`ToolLLM` embeds `LLM`. `ToolStreamer` stands alone. A wrapper implementing only the four `LLM` methods can hide a native streaming implementation on the underlying client. Check the value your application actually passes to the SDK.

## Run a provider contract test

Save the example as `providers_test.go` in a scratch directory. With a Forest checkout and its Go dependencies installed, run `go test -v /path/to/providers_test.go` from the repository root. The fake consumes one scripted reply. No credentials or network connection are needed.

```go
package example_test

import (
	"testing"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
)

func TestSupportProvider(t *testing.T) {
	fake := ai.NewFakeModel().RespondText("Order 104 has shipped.", core.Usage{
		InputTokens: 18, OutputTokens: 5, TotalTokens: 23,
	})
	var model core.LLM = fake
	native, ok := model.(core.ToolLLM)
	if !ok {
		t.Fatal("support requires native usage reporting")
	}
	req := core.ModelRequest{
		System: "Use the supplied shipment record only.",
		Messages: []core.ChatMessage{
			{Role: core.RoleUser, Content: "Order 104: shipped. Write a reply."},
		},
	}
	core.WithTemperature(0)(&req.Options)
	core.WithMaxTokens(60)(&req.Options)
	reply, err := native.GenerateWithTools(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	sent := fake.LastCall()
	if sent == nil || !sent.Options.HasTemperature() || sent.Options.Temperature != 0 ||
		sent.Options.MaxTokens != 60 || reply.Usage.TotalTokens != 23 {
		t.Fatalf("sent %#v, received %#v", sent, reply)
	}
	t.Log(reply.Text, reply.Usage.TotalTokens)
}
```

Expect `Order 104 has shipped. 23`. Remove `WithTemperature(0)` and rerun the test. The numeric field still reads zero, but `HasTemperature()` now returns false. This distinction lets an adapter use its own defaults when the caller leaves sampling unset. A model can also decline a sampling option. Use a fake when a test needs exactly repeatable words.

## Pick a constructor

The provider guides inspect requests with local transports so you can evaluate compatibility before calling a paid endpoint. The model identifiers in those guides are defaults stored in this release of Forest. Check the model configured for your deployment.

| Configuration | Where to start | Important choice |
| --- | --- | --- |
| Chat Completions or a compatible server | [OpenAI](/docs/ai-workflows-mcp/openai) | Select the URL and token limit field together |
| Messages with thinking and tool use | [Anthropic](/docs/ai-workflows-mcp/anthropic) | Keep the original assistant metadata |
| Gemini content generation and search vectors | [Gemini](/docs/ai-workflows-mcp/gemini) | Keep function signatures and separate query from document embeddings |
| Ollama, Bedrock Converse or OpenAI Responses | [llm.Native](/reference/llm#Native) | Set `Provider` to `ollama`, `bedrock` or `responses` and supply `Model` |
| A private protocol | [Custom model](/docs/ai-workflows-mcp/custom-model) | Map your protocol explicitly and handle cancellation |

For a separate embedding service, [NewVoyageEmbedder](/reference/llm#NewVoyageEmbedder) takes a key and model. The [model registry walkthrough](/docs/ai-workflows-mcp/model-registry) demonstrates how to keep separate embedding configurations for two indexes. Check each modality independently. A successful text completion says nothing about support for other endpoints on a compatible service.

For a compatible service, [llm.NewPreset](/reference/llm#NewPreset) looks up Groq, DeepSeek, xAI, Mistral, Together, Perplexity or Cohere. It trims and lowercases the provider name. An empty key triggers the preset's environment lookup. A missing key or unknown provider returns an error. The convenience constructors such as `NewGroq` return a client directly, so choose `NewPreset` when startup must catch configuration mistakes.

## Preserve the conversation across turns

Use `core.Message` for text chat and `core.ChatMessage` when history includes calls or results. After a native call, keep the assistant's text, complete `ToolCalls` slice and `ProviderMetadata`. Follow it with a tool message carrying the corresponding `ToolCallID`, `ToolName` and result. Reconstructing history from displayed text loses the IDs needed to associate results with calls.

For attachments, [ModelRequest.ValidateParts](/reference/core#ModelRequest.ValidateParts) expects parts on user messages. An inline attachment takes base64 data and a MIME type. A remote attachment takes a URL. Setting both is ambiguous. Provider rules can narrow the accepted set further.

## Check an integration change

Run these tests from the checkout after changing a wrapper or adding a provider.

```bash
go test ./core -run 'Test(CallOptions|ValidateParts|ProviderError)$' -v
go test ./llm -run 'Test(NativeTrueStreaming|PresetsAndVoyageEmbedder)$' -v
go test ./ai -run TestProviderMetadataCarriedIntoHistory -v
```

Compare the deterministic model in [LumberBot](/examples/16_ai_support_agent?file=app.go) with the [generation tutorial](/docs/ai-workflows-mcp/generate-text). If a client needs automatic failover, choose the [gateway](/docs/ai-workflows-mcp/gateway) before adding retries inside each handler.
