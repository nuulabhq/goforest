# Test AI calls and replay fixtures

Build a support service that can use a live model, record an approved fixture and replay the same turn offline in CI.

## Build a replayable support integration

Separate the business operation from its model transport. Here the same pickup reminder function runs under three conditions. Normal traffic supplies a configured [provider](/docs/ai-workflows-mcp/providers). An explicit fixture update wraps that provider in a recorder. A regression job loads the resulting file without credentials or a network client.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/ai/cassette"
	"github.com/nuulabhq/goforest/core"
)

func Reminder(ctx context.Context, model core.LLM, record string) (string, error) {
	result, err := ai.GenerateText(ctx, ai.GenerateTextRequest{
		Model: model, Instructions: "Write a short pickup reminder. Preserve the exact time.",
		Prompt: record, Options: []core.Option{core.WithMaxTokens(80)},
	})
	if err != nil {
		return "", err
	}
	return result.Text, nil
}

func RecordReminder(ctx context.Context, live core.ToolLLM, path, record string) error {
	recorder, err := cassette.WrapModel(path, cassette.ModeRecord, live)
	if err != nil {
		return err
	}
	if _, err := Reminder(ctx, recorder, record); err != nil {
		return err
	}
	return recorder.Save()
}

func ReplayReminder(ctx context.Context, path, record string) (string, error) {
	replay, err := cassette.WrapModel(path, cassette.ModeReplay, nil)
	if err != nil {
		return "", err
	}
	return Reminder(ctx, replay, record)
}
```

Create an example from synthetic records in a separate fixture-generation command. Recording talks to the supplied live model and can incur charges. Review the saved data for private content before sharing it.

```go
const path = "testdata/noon-pickup.json"
const record = "Order A104 is ready for pickup at noon."
if err := RecordReminder(ctx, provider, path, record); err != nil { return err }
```

In CI, call only `ReplayReminder`. An absent or exhausted fixture should fail the build. Model replay returns the next saved response in order. To detect an accidental prompt change, inspect what your application sent to a fake before replaying more complex conversations.

```go
model := ai.NewFakeModel().RespondText("Ready at noon.")
reply, err := Reminder(ctx, model, record)
if err != nil { return err }
request := model.LastCall()
if request == nil || request.Options.MaxTokens != 80 {
    return errors.New("reminder omitted its response limit")
}
```

To exercise the provider adapter’s actual request path and serialization, attach a [cassette transport](/reference/ai/cassette#NewTransport) to the provider’s HTTP client. This records and replays at a different boundary from `WrapModel`.

## Test one boundary at a time

Start with a failure you want the test to catch. A classifier might send the wrong instructions. A provider might return a valid tool call in a new shape. A streaming browser might show a partial reply after a disconnect. These failures need different fixtures.

| Question | Test double | What it exercises |
| --- | --- | --- |
| Did the SDK send the right system text and tools? | [FakeModel](/reference/ai#FakeModel) | Inspect every `ModelRequest` with `Calls` or `LastCall` |
| Does a known conversation still run through the workflow? | [cassette.WrapModel](/reference/ai/cassette#WrapModel) | Replay ordered native responses and errors |
| Does a provider adapter decode the HTTP response correctly? | [cassette.NewTransport](/reference/ai/cassette#NewTransport) | Feed stored HTTP responses through the real client |
| Does the UI render deltas in order? | `RespondStream` or a local SSE fixture | Exercise chunk delivery and completion events |
| Does indexing produce the expected shape and call count? | [FakeEmbedder](/reference/ai#FakeEmbedder) | Generate repeatable vectors and inspect requested texts |

A recorded reply alone cannot establish that your code sent the right prompt. Pair a replay assertion with a request assertion when changing model inputs.

## Record a local turn and replay it twice

The test below starts from a fake, writes a JSON cassette into a temporary directory, and then drops the model entirely. It also demonstrates why a replay can pass after an accidental prompt change.

Save `cassette_test.go` and run `go test -v /path/to/cassette_test.go` from your checkout.

```go
package example_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/ai/cassette"
	"github.com/nuulabhq/goforest/core"
)

func TestDraftCassette(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pickup.json")
	fake := ai.NewFakeModel().RespondText("Noon.", core.Usage{InputTokens: 7, OutputTokens: 2})
	recorder, err := cassette.WrapModel(path, cassette.ModeRecord, fake)
	if err != nil {
		t.Fatal(err)
	}
	const original = "When does pickup start?"
	first, err := recorder.Generate(t.Context(), original, core.WithMaxTokens(30))
	if err != nil {
		t.Fatal(err)
	}
	call := fake.LastCall()
	if call == nil || call.Messages[0].Content != original || call.Options.MaxTokens != 30 {
		t.Fatal("the actual request changed")
	}
	if err := recorder.Save(); err != nil {
		t.Fatal(err)
	}

	for _, prompt := range []string{original, "A different question"} {
		replay, err := cassette.WrapModel(path, cassette.ModeReplay, nil)
		if err != nil {
			t.Fatal(err)
		}
		reply, err := replay.Generate(t.Context(), prompt)
		if err != nil || reply != first {
			t.Fatalf("unexpected replay %q, %v", reply, err)
		}
		_, err = replay.Generate(t.Context(), prompt)
		if err == nil || !strings.Contains(err.Error(), "exhausted") {
			t.Fatalf("expected exhaustion, got %v", err)
		}
	}
	if fake.CallCount() != 1 {
		t.Fatal("replay contacted the original model")
	}
}
```

Both prompts return `Noon.` on the first read. The duplicate call exhausts the cassette. Opening it again creates a fresh cursor. Model and HTTP cassettes consume entries in sequence. Neither layer compares the incoming body with the recorded request. Give parallel subtests independent cassettes if they require a fixed order.

## Choose a mode deliberately

- `ModeRecord` collects interactions and saves them when you explicitly call `Save`. Check the error before treating the fixture as durable.
- `ModeReplay` requires the file to exist. Use it for CI so a missing fixture produces a clear error.
- `ModeAuto` reads an existing file or starts recording when the file is absent. It is the default for an empty mode. With a real HTTP transport, a missing file can lead to an actual network request.

The HTTP transport scrubs recognized authorization, key and cookie headers. URLs, request bodies, response bodies and custom headers can still contain sensitive values. Model recordings include messages, tool inputs, responses and error strings. Generate fixtures from synthetic data and inspect the JSON before sharing it.

## Know what replay loses

A model cassette converts recorded errors back into ordinary errors containing the saved message. Use `RespondError` with a typed `core.ProviderError` to exercise [gateway error classification](/docs/ai-workflows-mcp/gateway). Model cassette streaming also delivers a completed answer in one chunk. HTTP recording reads the response body before returning it. Neither approach proves incremental delivery timing.

To test retry counts, queue one error and one success on the fake, then assert `CallCount`. To inspect a changing request, queue `RespondFunc` and examine the request inside the callback. `Reset` clears recorded calls and rewinds the existing script. It does not replace the script.

## Run the regression checks

```bash
go test ./ai/cassette -run 'Test(HTTPCassetteRecordReplayAndScrubSecrets|ModelCassetteRecordAndReplay)$' -v
go test ./ai -run 'Test(StreamText_UnreadStreamsDoNotBlock|StreamText_WaitWithoutReadingAndCloseReleasesGoroutines)$' -v
```

For a complete application test, open [LumberBot](/examples/16_ai_support_agent?file=app_e2e_test.go) and compare its deterministic dependencies with the [custom model adapter](/docs/ai-workflows-mcp/custom-model).
