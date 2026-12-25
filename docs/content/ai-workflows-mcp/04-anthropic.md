# Anthropic Messages

Carry two tool results through one Claude turn while preserving the assistant state required by the next request.

## Answer a question using order records

Give the Messages client one read-only operation. The service below accepts a lookup scoped to the signed-in customer and a question such as “Compare orders A and B.” It handles multiple tool calls in one assistant response, then asks for a final summary without offering further tools.

```go
package example

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/anthropic"
)

func CompareOrders(ctx context.Context, client *anthropic.Client, question string, lookup func(context.Context, string) (string, error)) (string, error) {
	req := core.ModelRequest{
		Messages: []core.ChatMessage{{Role: core.RoleUser, Content: question}},
		Tools: []core.ToolSchema{{Name: "lookup", Description: "Get an order status by ID",
			Parameters: map[string]any{"type": "object", "properties": map[string]any{
				"id": map[string]string{"type": "string"},
			}, "required": []string{"id"}}}},
	}
	core.WithMaxTokens(512)(&req.Options)
	first, err := client.GenerateWithTools(ctx, req)
	if err != nil {
		return "", err
	}
	if len(first.ToolCalls) == 0 || len(first.ToolCalls) > 4 {
		return "", errors.New("expected one to four lookups")
	}
	req.Messages = append(req.Messages, core.ChatMessage{
		Role: core.RoleAssistant, Content: first.Text, ToolCalls: first.ToolCalls, ProviderMetadata: first.ProviderMetadata,
	})
	for _, call := range first.ToolCalls {
		var input struct {
			ID string `json:"id"`
		}
		if call.Name != "lookup" || json.Unmarshal(call.Arguments, &input) != nil || input.ID == "" {
			return "", errors.New("invalid lookup")
		}
		status, err := lookup(ctx, input.ID)
		if err != nil {
			return "", err
		}
		req.Messages = append(req.Messages, core.ChatMessage{
			Role: core.RoleTool, ToolCallID: call.ID, ToolName: call.Name, Content: status,
		})
	}
	req.Tools = nil
	final, err := client.GenerateWithTools(ctx, req)
	if err != nil {
		return "", err
	}
	return final.Text, nil
}
```

Create the client once and supply the current request context to each comparison.

```go
client := anthropic.New("", anthropic.WithModel(cfg.ChatModel),
    anthropic.WithTimeout(30*time.Second))
summary, err := CompareOrders(ctx, client, question, customerOrders.Status)
```

If A has shipped and B is processing, the expected result describes both states. Preserve assistant metadata and pair each result with the call ID exactly as received. The second request needs the whole exchange. A text summary of the first assistant message would lose the IDs. If every order must be covered, also compare the requested IDs with the customer’s selected order list in Go.

For conversations that may request several rounds of work, use [the SDK’s automatic loop](/docs/ai-workflows-mcp/generate-text). Manual control is useful when you need the four-call cap, a read policy or special handling for partial records.

## Configure a Messages client

[anthropic.New](/reference/llm/anthropic#New) accepts a credential and optional settings. Passing an empty string reads `ANTHROPIC_API_KEY`. The adapter defaults to `claude-sonnet-5-5`, `https://api.anthropic.com/v1` and a ten-minute HTTP timeout. Those values come from Forest's source. Select the model ID and deadline appropriate to your deployment with `WithModel` and `WithTimeout`.

Forest posts to `/messages` under that prefix. It sends `x-api-key` and `anthropic-version` with version `2023-06-01`. The request builder collects the explicit `System` string and all system turns, joins them with blank lines and places the result in the top-level `system` field. A nonpositive output limit becomes [DefaultMaxTokens](/reference/llm/anthropic#DefaultMaxTokens), currently 16,000.

## Round-trip one tool turn

Suppose a customer compares two orders. The assistant requests both records at once. A second request must tell the model which result belongs to which lookup. Forest also preserves provider-specific content from an assistant turn with thinking blocks.

Save `anthropic_test.go` and run `go test -v /path/to/anthropic_test.go` from the checkout. This transport fabricates two HTTP responses and inspects the JSON that Forest would send. The dummy opaque state has no meaning outside the fixture.

```go
package example_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/anthropic"
)

type messagesFixture struct{ requests []string }

func (f *messagesFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	f.requests = append(f.requests, string(raw))
	body := `{"content":[{"type":"text","text":"Only A has shipped."}],"stop_reason":"end_turn"}`
	if len(f.requests) == 1 {
		body = `{"content":[
            {"type":"thinking","thinking":"fixture","signature":"opaque"},
            {"type":"tool_use","id":"a","name":"lookup","input":{"order":"A"}},
            {"type":"tool_use","id":"b","name":"lookup","input":{"order":"B"}}],
            "stop_reason":"tool_use"}`
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestMessagesTurn(t *testing.T) {
	fixture := &messagesFixture{}
	c := anthropic.New("fixture", anthropic.WithHTTPClient(&http.Client{Transport: fixture}))
	request := core.ModelRequest{
		System:   "Compare order status.",
		Messages: []core.ChatMessage{{Role: core.RoleUser, Content: "Compare A and B."}},
		Tools: []core.ToolSchema{{Name: "lookup", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"order": map[string]string{"type": "string"}},
		}}},
	}
	first, err := c.GenerateWithTools(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.ToolCalls) != 2 || first.ProviderMetadata["anthropic"] == nil {
		t.Fatal("missing assistant state")
	}
	request.Messages = append(request.Messages, core.ChatMessage{
		Role: core.RoleAssistant, Content: first.Text,
		ToolCalls: first.ToolCalls, ProviderMetadata: first.ProviderMetadata,
	})
	for i, status := range []string{"shipped", "processing"} {
		call := first.ToolCalls[i]
		request.Messages = append(request.Messages, core.ChatMessage{
			Role: core.RoleTool, ToolCallID: call.ID, ToolName: call.Name, Content: status,
		})
	}
	final, err := c.GenerateWithTools(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Messages []struct{ Content json.RawMessage }
	}
	if err := json.Unmarshal([]byte(fixture.requests[1]), &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.Messages) != 3 || !strings.Contains(string(sent.Messages[1].Content), "opaque") ||
		strings.Count(string(sent.Messages[2].Content), "tool_result") != 2 {
		t.Fatal("missing state or incorrectly grouped results")
	}
	if final.Text != "Only A has shipped." || final.FinishReason != "end_turn" {
		t.Fatalf("unexpected answer %#v", final)
	}
}
```

The second HTTP body has three messages. The last is one user turn holding two `tool_result` blocks. Removing the assistant metadata breaks this test even though the fixture still returns a plausible final answer. This is why a request assertion can be more useful than a text comparison.

When your application delegates execution to [GenerateText](/docs/ai-workflows-mcp/generate-text), Forest carries the state for you. If you persist conversations, keep the complete assistant turn in a server-side store. Send only the intended visible answer to the browser.

## Understand request adaptation

Forest makes model-family decisions from the configured name. A private alias may change those decisions. Inspect the helpers below when a proxy behaves differently from a direct deployment.

| Decision | Forest behavior |
| --- | --- |
| [SupportsSampling](/reference/llm/anthropic#SupportsSampling) | The builder omits custom sampling for Claude 5 family prefixes, Fable, Mythos and Opus 4.7 or 4.8. Otherwise an explicit temperature takes precedence over top-p. |
| [SupportsForcedToolChoice](/reference/llm/anthropic#SupportsForcedToolChoice) | For families where forcing is disabled, a required or specific choice becomes `auto` with a system instruction. Check actual calls before assuming any tool ran. |
| [SupportsStructuredOutputs](/reference/llm/anthropic#SupportsStructuredOutputs) | Supported names use `output_config.format`. Older families use a synthetic output tool and its input becomes the returned JSON text. |

A positive `WithThinkingBudget` enables a thinking configuration and suppresses sampling. The adapter sends ephemeral cache control for a nonempty `WithPromptCache`. Keep application validation for length and range constraints because the native schema conversion moves some restrictions into descriptions.

## Debug a conversation

If the first call returns no text, inspect `ToolCalls` and `FinishReason`. Empty tool output is translated to `(no output)`. A result beginning with `Error:` gets the provider error marker. Keep tool results adjacent so that one assistant turn receives a single response group.

For an incremental UI, consume [stream events](/docs/ai-workflows-mcp/streaming) and distinguish text from reasoning and partial tool input. Execute only complete, validated calls. Run the following local checks when changing models or conversation storage.

```bash
go test ./llm/anthropic -run 'Test(ThinkingBlocksReplayedAndToolResultsGrouped|SamplingParams|ToolChoiceMapping|StructuredOutput_NativeAndToolFallback|StreamWithTools_SSE)$' -v
```
