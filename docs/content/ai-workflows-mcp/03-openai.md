# OpenAI and compatible servers

Configure a Chat Completions client for direct or proxied traffic, limit output and account for usage on each request.

## Draft a response and capture token use

Configure one client at application startup. Use the default endpoint for a direct connection or supply your operator’s approved Chat Completions prefix. The empty key argument lets Forest read `OPENAI_API_KEY`. Pass a model ID available to your account.

```go
package example

import (
	"context"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/openai"
)

func NewSupportClient(model, baseURL string) *openai.Client {
	opts := []openai.Option{openai.WithModel(model), openai.WithTimeout(30 * time.Second)}
	if baseURL != "" {
		opts = append(opts, openai.WithBaseURL(baseURL))
	}
	return openai.New("", opts...)
}

func ConfirmDispatch(ctx context.Context, c *openai.Client, dispatch string) (*core.ModelResponse, error) {
	if dispatch == "" {
		return nil, errors.New("dispatch record is missing")
	}
	req := core.ModelRequest{Messages: []core.ChatMessage{
		{Role: core.RoleSystem, Content: "Summarize this shipping update in one sentence. Use only supplied facts."},
		{Role: core.RoleUser, Content: dispatch},
	}}
	core.WithMaxTokens(120)(&req.Options)
	return c.GenerateWithTools(ctx, req)
}
```

`GenerateWithTools` accepts a request with no tools. Use it when you need the returned model, finish reason and usage alongside the text. A plain `client.Generate(ctx, prompt)` is sufficient when the text alone is useful.

```go
client := NewSupportClient(cfg.ChatModel, cfg.ChatBaseURL)
reply, err := ConfirmDispatch(ctx, client, "Order 104 left the warehouse on Tuesday")
if err != nil { return err }
recordUsage(reply.Model, reply.Usage)
if reply.FinishReason == "length" { return errors.New("reply was truncated") }
return c.OK(reply.Text)
```

A successful update should preserve Tuesday and avoid inventing an arrival date. Inspect the response before sending it to a customer. If a proxy rejects the token limit field, configure the client using the parameter that proxy accepts.

```go
client := openai.New(cfg.ProxyKey,
    openai.WithModel(cfg.ProxyModel),
    openai.WithBaseURL(cfg.ProxyPrefix),
    openai.WithMaxTokensParam("max_tokens"))
```

Keep proxy credentials scoped to the chosen endpoint. Set the URL in service configuration and use a fixed deployment list if customers can select a model.

## Decide which protocol your endpoint speaks

[openai.New](/reference/llm/openai#New) creates a Chat Completions client. The base URL is a prefix. Forest appends `/chat/completions` for chat and `/embeddings` for vectors. Pointing the client at a URL that already ends with the operation duplicates the path. A server exposing only `/responses` needs [llm.Native](/reference/llm#Native) with `Provider: "responses"`, an explicit `Model` and the corresponding authorization settings.

These defaults describe the Forest adapter in this release. Your deployment can pin its own model identifiers.

| Setting | Initial value | Override |
| --- | --- | --- |
| Credential | An empty constructor argument reads `OPENAI_API_KEY` | Pass a backend-managed value to `New` |
| Chat model | `gpt-6.2-sol` | `openai.WithModel` |
| Embedding model | `text-embedding-3-small` | `openai.WithEmbeddingModel` |
| Base URL | `https://api.openai.com/v1` | `openai.WithBaseURL` |
| HTTP timeout | 120 seconds, including response reads | `openai.WithTimeout` or a configured HTTP client |

Constructor options apply in order. `WithHTTPClient` replaces the HTTP client. A later `WithTimeout` changes that client's timeout in place. When several services share a transport but need different timeouts, give each service its own `http.Client` using the shared transport.

## Test a direct route and a proxy

A proxy can work for the first prompt and fail when you introduce an output limit. Forest chooses the JSON field from the configured hostname. Use [MaxTokensParam](/reference/llm/openai#Client.MaxTokensParam) to inspect that decision.

Save `openai_test.go` and run `go test -v /path/to/openai_test.go` from your Forest checkout. The HTTP transport responds in memory even for the direct URL. The sample credential and model response are fixtures.

```go
package example_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/openai"
)

type completionTransport func(*http.Request) (*http.Response, error)

func (f completionTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestCompletionRoutes(t *testing.T) {
	for _, tc := range []struct {
		name, url, override, want string
	}{
		{"direct", "", "", "max_completion_tokens"},
		{"compatible", "https://desk.invalid/v1", "", "max_tokens"},
		{"forwarding", "https://desk.invalid/v1", "max_completion_tokens", "max_completion_tokens"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var payload map[string]any
			rt := completionTransport(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				if r.URL.Path != "/v1/chat/completions" ||
					r.Header.Get("Authorization") != "Bearer fixture" {
					t.Fatalf("unexpected request to %s", r.URL.Path)
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					return nil, err
				}
				const body = `{"model":"support-demo","choices":[
                    {"message":{"content":"Sent."},"finish_reason":"stop"}],
                    "usage":{"prompt_tokens":9,"completion_tokens":2}}`
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			c := openai.New("fixture", openai.WithModel("support-demo"),
				openai.WithBaseURL(tc.url), openai.WithMaxTokensParam(tc.override),
				openai.WithHTTPClient(&http.Client{Transport: rt}))
			req := core.ModelRequest{
				Messages: []core.ChatMessage{{Role: core.RoleUser, Content: "Confirm dispatch."}},
			}
			core.WithMaxTokens(64)(&req.Options)
			res, err := c.GenerateWithTools(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if payload[tc.want] != float64(64) || res.Text != "Sent." || res.Usage.TotalTokens != 11 {
				t.Fatalf("payload %#v, response %#v", payload, res)
			}
			t.Log(c.MaxTokensParam(), res.FinishReason, res.Usage.TotalTokens)
		})
	}
}
```

Expect three passing cases with the same answer and usage. The host `api.openai.com` selects `max_completion_tokens`. A different host selects `max_tokens` unless you specify [WithMaxTokensParam](/reference/llm/openai#WithMaxTokensParam). The usage decoder added nine input and two output tokens because the response omitted a total.

## Select the right client for a deployment

For a private compatibility layer, pass its versioned prefix, model name and credential together. A blank key can pick up the process's default OpenAI credential. Keep the endpoint and credential in the same trusted configuration record.

For deployment-based Azure requests, [WithAzure](/reference/llm/openai#WithAzure) builds `/openai/deployments/{deployment}`, sets the model to the deployment name and switches authentication to `api-key`. It adds `api-version` to the URL, defaulting to `2024-10-21` when the version argument is empty. Select the token parameter explicitly if the deployment expects the completion-specific field.

## Interpret a successful response

A successful HTTP status does not guarantee a customer-facing answer. Forest reads the first choice. A tool request can have empty text and populated `ToolCalls`. Keep the call ID and original arguments until validation and tool execution finish. An empty choices list produces `no choices returned`.

[StreamWithTools](/reference/llm/openai#Client.StreamWithTools) requests usage in the stream. The terminal response contains assembled tool calls and reported usage. A compatibility server may accept plain chat while rejecting `stream_options`. Compare the streaming request with its ordinary counterpart before changing the prompt.

For search, `EmbedWithUsage` splits input into batches of up to 2,048 texts, requests float vectors and orders the response by index. `EmbedQuery` uses the same embedding model as document inputs. The adapter rejects an empty text slice. Store model ID and dimensions alongside your index so later queries can use the same representation.

## Diagnose a failed request

- If a request returns 404, check the final path and deployment name. Retrying a duplicated path costs time.
- For HTTP 408, 429 and server errors, the shared request helper can retry twice when it can replay the body. It stops when `Retry-After` exceeds 30 seconds or the context ends. Budget for these attempts before adding [gateway fallback](/docs/ai-workflows-mcp/gateway).
- A dropped event stream needs a [streaming error handler](/docs/ai-workflows-mcp/streaming). The request retry logic operates before the response stream is consumed.

Run the adapter's local tests to exercise parameter selection, chunk assembly and vector ordering.

```bash
go test ./llm/openai -run 'Test(MaxCompletionTokensOnOpenAI|MaxTokensOnCompatibleBaseURL|StreamWithTools_DeltasToolCallsAndUsage|Embed_DefaultModelBatchOrderAndUsage)$' -v
```
