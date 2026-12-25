# Build a custom model

Connect a private text service to Forest so handlers can use the same prompts, options and cancellation behavior across providers.

## Wrap an internal completion service

Suppose your company already ships an HTTP client for a private model. Keep its authentication, connection pool and response parsing in that client. A small adapter converts Forest’s message history and request options into the arguments your existing client expects. The following type satisfies all four methods of [core.LLM](/reference/core#LLM).

```go
package example

import (
	"context"
	"errors"

	"github.com/nuulabhq/goforest/core"
)

type Turn struct {
	Role core.Role
	Text string
}
type Complete func(context.Context, []Turn, *float64, int) (string, error)
type Desk struct{ Complete Complete }

var _ core.LLM = Desk{}

func (m Desk) GenerateChat(ctx context.Context, msgs []core.Message, opts ...core.Option) (string, error) {
	var cfg core.CallOptions
	for _, apply := range opts {
		apply(&cfg)
	}
	var temp *float64
	if cfg.HasTemperature() {
		temp = &cfg.Temperature
	}
	turns := make([]Turn, 0, len(msgs))
	for _, msg := range msgs {
		if len(msg.Parts) > 0 || msg.Role == core.RoleTool {
			return "", errors.New("text turns only")
		}
		turns = append(turns, Turn{msg.Role, msg.Content})
	}
	return m.Complete(ctx, turns, temp, cfg.MaxTokens)
}
func (m Desk) Generate(ctx context.Context, prompt string, opts ...core.Option) (string, error) {
	return m.GenerateChat(ctx, []core.Message{{Role: core.RoleUser, Content: prompt}}, opts...)
}
func (m Desk) StreamChat(ctx context.Context, msgs []core.Message, opts ...core.Option) (<-chan string, error) {
	text, err := m.GenerateChat(ctx, msgs, opts...)
	if err != nil {
		return nil, err
	}
	ch := make(chan string, 1)
	ch <- text
	close(ch)
	return ch, nil
}
func (m Desk) Stream(ctx context.Context, prompt string, opts ...core.Option) (<-chan string, error) {
	return m.StreamChat(ctx, []core.Message{{Role: core.RoleUser, Content: prompt}}, opts...)
}
```

Bind a method matching `Complete` when constructing the adapter. Continue using the SDK’s [text generation](/docs/ai-workflows-mcp/generate-text) interface in your controllers.

```go
model := Desk{Complete: privateClient.Complete}
reply, err := ai.GenerateText(ctx, ai.GenerateTextRequest{
    Model: model, Instructions: "Use local time.", Prompt: "When is pickup?",
    Options: []core.Option{core.WithTemperature(0), core.WithMaxTokens(40)},
})
```

The private client receives two ordered turns, an explicit pointer to zero and a limit of 40. Propagate the context to the outbound request. If the endpoint returns an HTTP error, wrap the status and a non-nil cause in `core.ProviderError` so a [gateway](/docs/ai-workflows-mcp/gateway) can distinguish a temporary outage from an invalid request. The runnable HTTP version below shows that mapping in full.

## Define a small wire contract

An internal support service accepts a list of turns, an optional temperature and an optional output limit. It returns a single JSON object containing `answer`. On failure it returns a non-success HTTP status. We will adapt this protocol to [core.LLM](/reference/core#LLM), then use the same adapter with [ai.GenerateText](/reference/ai#GenerateText).

Make `GenerateChat` the only method that translates requests. `Generate` adds a user turn. Both streaming methods can offer the completed answer as one buffered chunk while the server lacks incremental delivery. This preserves the common call shape. Time to first text will still equal time to completion.

The private endpoint understands text only. Silently discarding a photograph or tool result can change the meaning of a request. Reject unsupported input before issuing the HTTP call.

## Write and test the adapter

Save this as `custom_model_test.go` and run `go test -v /path/to/custom_model_test.go` from a Forest checkout. The test installs its own HTTP transport. The host name never resolves and no socket opens.

```go
package example_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
)

type deskModel struct {
	endpoint string
	client   *http.Client
}

var _ core.LLM = deskModel{}

type deskTurn struct {
	Role core.Role `json:"role"`
	Text string    `json:"text"`
}

type deskRequest struct {
	Turns []deskTurn `json:"turns"`
	Temp  *float64   `json:"temperature,omitempty"`
	Limit int        `json:"limit,omitempty"`
}

func (m deskModel) GenerateChat(ctx context.Context, history []core.Message,
	opts ...core.Option) (string, error) {
	var options core.CallOptions
	for _, apply := range opts {
		apply(&options)
	}
	data := deskRequest{Limit: options.MaxTokens}
	if options.HasTemperature() {
		data.Temp = &options.Temperature
	}
	for _, msg := range history {
		if len(msg.Parts) > 0 || msg.Role == core.RoleTool {
			return "", errors.New("desk model accepts text turns only")
		}
		data.Turns = append(data.Turns, deskTurn{msg.Role, msg.Content})
	}
	body, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &core.ProviderError{
			Status: resp.StatusCode,
			Cause:  fmt.Errorf("desk returned HTTP %d", resp.StatusCode),
		}
	}
	var out struct {
		Answer string `json:"answer"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", err
	}
	if strings.TrimSpace(out.Answer) == "" {
		return "", errors.New("desk response has no answer")
	}
	return out.Answer, nil
}

func (m deskModel) Generate(ctx context.Context, prompt string, opts ...core.Option) (string, error) {
	return m.GenerateChat(ctx, []core.Message{{Role: core.RoleUser, Content: prompt}}, opts...)
}

func (m deskModel) StreamChat(ctx context.Context, history []core.Message,
	opts ...core.Option) (<-chan string, error) {
	answer, err := m.GenerateChat(ctx, history, opts...)
	if err != nil {
		return nil, err
	}
	ch := make(chan string, 1)
	ch <- answer
	close(ch)
	return ch, nil
}

func (m deskModel) Stream(ctx context.Context, prompt string, opts ...core.Option) (<-chan string, error) {
	return m.StreamChat(ctx, []core.Message{{Role: core.RoleUser, Content: prompt}}, opts...)
}

type deskTransport func(*http.Request) (*http.Response, error)

func (f deskTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestDeskModel(t *testing.T) {
	var sent deskRequest
	status := 200
	transport := deskTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: status,
			Body: io.NopCloser(strings.NewReader(`{"answer":"Ready at noon."}`))}, nil
	})
	model := deskModel{"https://desk.invalid/reply", &http.Client{
		Transport: transport, Timeout: 3 * time.Second,
	}}
	result, err := ai.GenerateText(t.Context(), ai.GenerateTextRequest{
		Model: model, Prompt: "When is pickup?", Instructions: "Use local time.",
		Options: []core.Option{core.WithTemperature(0), core.WithMaxTokens(40)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "Ready at noon." || len(sent.Turns) != 2 ||
		sent.Temp == nil || *sent.Temp != 0 || sent.Limit != 40 {
		t.Fatalf("reply %q, request %#v", result.Text, sent)
	}
	status = http.StatusTooManyRequests
	_, err = model.Stream(t.Context(), "Try again")
	var providerErr *core.ProviderError
	if !errors.As(err, &providerErr) || !providerErr.Temporary() {
		t.Fatalf("wanted a temporary rejection, got %v", err)
	}
}
```

## Interpret the two outcomes

The first call goes through the SDK's plain chat path. Forest converts the instructions into a system turn ahead of the user message. The pointer in `deskRequest.Temp` distinguishes a deliberate zero from an omitted field. Try removing the temperature option and inspect the outgoing JSON.

The second call returns a typed [ProviderError](/reference/core#ProviderError) before a stream opens. The client can examine `Status` without parsing prose. This adapter classifies failures but makes one attempt. Adding retries here and again in a service multiplies the number of requests. Set a total deadline on the context before choosing where to retry.

## Extend the adapter when the protocol changes

- For a real streaming endpoint, read incrementally, stop on cancellation and close the output channel on every exit. A plain string channel cannot describe a late failure. Implement [ToolStreamer](/reference/core#ToolStreamer) to return a terminal event carrying the aggregated response or an error.
- For native tools, add [GenerateWithTools](/reference/core#ToolLLM) and preserve argument JSON, call IDs, finish reasons and usage. A method that ignores the schemas can make a capability check pass while breaking every tool call.
- For a metered backend, keep the provider's reported usage. This four-method adapter returns text alone. Zero reported cost cannot establish that a request was free.

Compare the model in [the support agent example](/examples/16_ai_support_agent?file=app.go). Run `go test ./core -run TestProviderError -v` for status classification and `go test ./llm -run TestNativeTrueStreaming -v` for an incremental implementation.
