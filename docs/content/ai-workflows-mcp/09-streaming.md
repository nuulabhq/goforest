# Stream a reply over HTTP

Stream text from a Forest route to a browser, consume the same API in a worker and handle cancellation and partial responses.

## Expose a streaming response in Forest

Serve a pickup explanation to a signed-in visitor. The current order comes from your application service. Resolve it before starting the stream so a missing order can still produce an ordinary HTTP error. Passing the request context to generation lets a canceled browser request reach the model.

```go
package example

import (
	"context"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
)

type PickupRecord func(*forest.Ctx) (string, error)

func PickupChat(model core.LLM, current PickupRecord) *forest.Module {
	return forest.NewModule("pickup-chat").Controllers(forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/pickup/explanation", func(c *forest.Ctx) error {
			record, err := current(c)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(c.Context(), 30*time.Second)
			defer cancel()
			stream, err := ai.StreamText(ctx, ai.GenerateTextRequest{
				Model: model, Instructions: "Explain the collection time and location. Use only the record.",
				Prompt: record, Options: []core.Option{core.WithMaxTokens(180)},
			})
			if err != nil {
				return err
			}
			defer stream.Close()
			return ai.PipeUIStream(c, stream)
		})
	}))
}
```

Register the module alongside the providers that load and authorize the order. The endpoint sends a sequence of server-sent events. A browser can append the visible text as it arrives and stop at the terminal record. Each new connection starts a fresh generation, so disable uncontrolled reconnects and avoid putting private prompts in the URL.

```go
chat := PickupChat(model, orders.CurrentForVisitor)
app := forest.New([]*forest.Module{accounts, chat})
```

## Consume a stream in a worker

When the output belongs in an editor or background process, consume the text channel directly and inspect the aggregate result. A closed channel also occurs on a failed generation. `Wait` tells you whether the completed answer is safe to save.

```go
stream, err := ai.StreamText(ctx, ai.GenerateTextRequest{Model: model, Prompt: question})
if err != nil { return err }
defer stream.Close()
for delta := range stream.TextStream {
    if err := editor.Append(delta); err != nil { return err }
}
final, err := stream.Wait()
if err != nil { return err }
return drafts.Save(ctx, final.Text)
```

If content must pass a final policy check before visitors see any part of it, use [GenerateText](/docs/ai-workflows-mcp/generate-text) and review the completed response first.

## Pick the stream your consumer needs

[StreamText](/reference/ai#StreamText) accepts the same request as [GenerateText](/docs/ai-workflows-mcp/generate-text). Its result offers three independent views of the run. `TextStream` exposes text fragments. `PartialObjectStream` exposes JSON snapshots. `FullStream` includes step boundaries, tool calls, approvals, usage and errors.

Choose one view per consumer. Reading both text and full events into the same text box duplicates content. Unread views buffer parts in memory. Call `Close` when the consumer finishes, especially for a background context that may never be cancelled. `Wait` gives you the final result and any generation error, even if the consumer only read text.

## Exercise a Forest HTTP route

This endpoint returns a fixed two-part answer so the test can verify the wire format. Save `chat_stream_test.go` and run `go test -v /path/to/chat_stream_test.go` from the repository root. The recorder exercises Forest routing without listening on a port.

```go
package example_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
)

func TestChatStream(t *testing.T) {
	module := forest.NewModule("support").Controllers(forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/chat", func(c *forest.Ctx) error {
			model := ai.NewFakeModel().RespondStream([]string{"Pickup ", "at noon."},
				core.Usage{InputTokens: 8, OutputTokens: 4, TotalTokens: 12})
			stream, err := ai.StreamText(c.Context(), ai.GenerateTextRequest{
				Model: model, Prompt: "When can I collect the order?",
			})
			if err != nil {
				return err
			}
			defer stream.Close()
			return ai.PipeUIStream(c, stream)
		})
	}))
	app := forest.New([]*forest.Module{module})
	if err := app.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer app.Close(t.Context())
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/chat", nil))
	if w.Code != 200 || !w.Flushed || w.Header().Get("X-Vercel-AI-UI-Message-Stream") != "v1" {
		t.Fatalf("status %d, headers %v", w.Code, w.Header())
	}

	var text string
	var total int
	var events []string
	for _, record := range strings.Split(w.Body.String(), "\n\n") {
		data := strings.TrimPrefix(record, "data: ")
		if data == "" || data == "[DONE]" {
			continue
		}
		var event struct {
			Type, Delta string
			Usage       core.Usage
		}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			t.Fatal(err)
		}
		t.Log(event.Type)
		events = append(events, event.Type)
		switch event.Type {
		case "text-delta":
			text += event.Delta
		case "finish":
			total = event.Usage.TotalTokens
		case "error":
			t.Fatal("generation failed")
		}
	}
	const want = "start text-start text-delta text-delta text-end finish-step finish"
	if strings.Join(events, " ") != want || text != "Pickup at noon." || total != 12 ||
		!strings.HasSuffix(w.Body.String(), "data: [DONE]\n\n") {
		t.Fatalf("unexpected stream %q", w.Body.String())
	}
}
```

Look for `start`, `text-start`, two `text-delta` events, `text-end`, `finish-step` and `finish`. A final `[DONE]` marker closes the protocol. The message and part IDs are generated per run. Assert relationships and content. The exact two deltas belong to the scripted model. A live provider can split the same words into any number of fragments.

## Connect the browser

[PipeUIStream](/reference/ai#PipeUIStream) delegates to [WriteUIStream](/reference/ai#WriteUIStream), which accepts a standard Go response writer. Both send one JSON object per SSE data record. For a GET endpoint such as the example, the browser can parse records with `EventSource`.

```js
const source = new EventSource('/chat')
const reply = document.querySelector('#reply')
source.onmessage = ({ data }) => {
  if (data === '[DONE]') return source.close()
  const event = JSON.parse(data)
  if (event.type === 'text-delta') reply.append(event.delta)
  if (event.type === 'error') {
    reply.append(' The assistant could not finish this answer.')
    source.close()
  }
}
source.onerror = () => source.close()
```

Provide a `<div id="reply">` before this script. Closing the connection matters because a browser can reconnect automatically and start another paid generation. For a POST body or custom headers, consume a fetch response with an SSE parser that retains incomplete records across network reads.

## Bound slow readers

In Forest v0.7.0, choose only the incremental events you need. Set `Stream` on `GenerateTextRequest` or `ToolLoopConfig`. A UI stream needs `ai.StreamFullView`. A text editor can request `ai.StreamTextView`. Combine flags with `|` or use `ai.StreamFinalOnly` when only waiting for the result.

```go
opts := ai.StreamOptions{Views: ai.StreamTextView, MaxPending: 256}
run, err := ai.StreamText(ctx, ai.GenerateTextRequest{Model: model, Prompt: question, Stream: opts})
if err != nil { return err }
defer run.Close()
for delta := range run.TextStream {
    if err := editor.Append(delta); err != nil { return err }
}
answer, err := run.Wait()
if err != nil { return err }
if run.TruncatedViews()&ai.StreamTextView != 0 {
    return editor.Replace(answer.Text)
}
return nil
```

By default, each view can hold 4,096 undelivered parts. At the limit that view stops accepting parts and delivers its buffered prefix. Other views and generation continue. Replace the partial display with the aggregate after `Wait`. A typed `StreamObject` exposes `Truncated()`. Disabled channels are closed immediately. This limit counts events, so also bound model output and request duration. The v0.6.1 release buffers overflow until drained or cancelled. Always close streams.

## Handle partial failures

A 200 response only confirms the stream opened. Inspect the `error` event and the final `stoppedBy` value. A tool approval can pause an otherwise successful run. The UI adapter forwards reasoning events, tool payloads and error text as well as visible text. If your users should see only the final answer, select and sanitize events on the server before transmitting them.

If the page displays everything at once, check that response middleware preserves `http.Flusher` and that the proxy allows streaming. The adapter sends `X-Accel-Buffering: no`. An output guardrail deliberately buffers the response until it passes review. A provider without incremental delivery can also emit a single chunk.

For a long-lived feed backed by a replayable log, see [resuming server-sent events](/docs/realtime-webhooks/server-sent-events). A generated answer has different recovery needs. Preserve the text already received and offer a deliberate retry if the conversation cannot resume at a known part.

```bash
go test ./ai -run 'Test(UIStreamHTTPAdapter|StreamText_ContextCancelReleasesUnreadStreams|StreamText_ToolPartsIncrementalDeltasAndUsage)$' -v
```

See [LumberBot](/examples/16_ai_support_agent) for a support application and [budgets and guardrails](/docs/ai-workflows-mcp/budgets-guardrails) for output review.
