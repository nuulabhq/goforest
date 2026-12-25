# Agents and tool calls

Build a trail information assistant that looks up a distance, reports its progress and stops after a bounded number of turns.

## Create the trail guide

Give the model a read operation it can choose when someone asks about a route. Keep credentials and access decisions in your service. The caller supplies a lookup restricted to the park the visitor can access. The model sees the tool name, its description and a small input object.

```go
package example

import (
	"context"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/agent"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

type RouteQuery struct {
	Slug string `json:"slug" description:"Published route slug, for example cedar-loop"`
}
type Distance struct {
	Kilometres float64 `json:"km"`
}

func AskGuide(ctx context.Context, model core.LLM, lookup func(context.Context, string) (Distance, error), question string) (*agent.RunResult, error) {
	registry := tools.NewRegistry()
	distance := tools.NewTool("distance", "Look up the current length of a published trail.",
		func(ctx context.Context, in RouteQuery) (Distance, error) {
			if in.Slug == "" {
				return Distance{}, errors.New("provide a trail slug")
			}
			return lookup(ctx, in.Slug)
		})
	if err := registry.Register(distance); err != nil {
		return nil, err
	}
	cfg := agent.DefaultConfig()
	cfg.MaxIterations = 4
	cfg.StopOnError = true
	cfg.SystemPrompt = "Use distance for trail lengths. If unavailable, say so. " + cfg.SystemPrompt
	guide := agent.New(model, registry, agent.WithConfig(cfg), agent.WithID("trail-guide"))
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return guide.Run(ctx, question)
}
```

Construct a provider once during startup. Create the agent inside `AskGuide` so a new visitor never inherits a previous visitor’s conversation. This handler fragment uses the [OpenAI client](/docs/ai-workflows-mcp/openai) with `OPENAI_API_KEY` and an application repository.

```go
model := openai.New("")
result, err := AskGuide(ctx, model, trails.Distance, "How long is cedar-loop?")
if err != nil {
    return err
}
return c.OK(result.Output)
```

```mermaid
flowchart TD
    Q[Visitor question] --> M[Model turn]
    M --> A{Action?}
    A -->|distance| D[Read trail length]
    D --> O[Add observation]
    O --> M
    A -->|final_answer| R[Return answer]
```

For a database result of four kilometres, a typical turn begins with the following model response.

```json
{"action":"distance","action_input":{"slug":"cedar-loop"}}
```

Forest executes the registered function, appends an observation containing `{"km":4}` and calls the model again. A final response of `{"action":"final_answer","action_input":"Cedar Loop is 4 km."}` puts the sentence in `result.Output`. A model can also answer directly. If a source lookup is mandatory, fetch the record in Go before generation or require a verified call in the returned steps.

## Observe the work without logging private inputs

[Hooks](/reference/agent#Hooks) run inside the agent. Choose specific callbacks when your application needs metrics across many runs. To measure calls, add these options where the guide is constructed.

```go
hooks := agent.NewHooks().
    OnToolResult(func(ctx context.Context, name, _ string, err error) {
        slog.InfoContext(ctx, "tool finished", "tool", name, "failed", err != nil)
    }).
    OnComplete(func(ctx context.Context, result *agent.RunResult) {
        slog.InfoContext(ctx, "guide finished", "turns", result.Iterations)
    }).Build()
guide := agent.New(model, registry, agent.WithConfig(cfg), agent.WithHooks(hooks))
```

Use `RunWithEvents` for a single caller’s progress. With `agent.WithStreamTokens(true)`, model tokens can include the JSON action itself. Forward curated status updates to visitors and use the final answer as the response. Keep hooks quick because synchronous callbacks add to the request time.

```go
result, err := guide.RunWithEvents(ctx, question, func(e agent.RunEvent) {
    if e.Type == agent.EventToolResult && e.Err == nil {
        reportProgress("Finished " + e.Tool)
    }
})
```

## Set the limits independently

A four-iteration limit allows four model turns, including the final answer. A deadline covers the elapsed time spent waiting for the model and tools. `StopOnError` ends a run when the step returns an error, such as a failed model request. A tool’s execution error normally becomes an observation, allowing the model to correct its input. Check `StepResult.Error` or `OnToolResult` when failed lookups must affect the application’s decision.

## Pick the loop your model can run

A hiker asks how far they will walk on the Cedar Loop. The model can phrase a response. The current route length belongs in the park's records. Give the agent a single lookup tool and keep the lookup separate from the response so you can test which facts it actually retrieved.

Forest has two ways to run this conversation.

| API | How the model requests a tool | When to use it |
| --- | --- | --- |
| [agent.New](/reference/agent#New) | The model writes a JSON action in its text response. | Use an existing `core.LLM`, observe individual steps or keep a short conversation between tasks. |
| [ai.NewToolLoopAgent](/reference/ai#NewToolLoopAgent) | The model returns structured tool calls through the AI generation API. | Use model tool schemas, step settings or [approval before a write](/docs/ai-workflows-mcp/approvals). |

The distinction matters in tests. For `agent.New`, script `RespondText` or `RespondJSON`. For `ToolLoopAgent`, use `RespondToolCall`. The first test below checks the text protocol.

## Run a complete turn offline

Save this as `agent_test.go` in a Go module that depends on Forest. Run `go test -v agent_test.go`. No model account or service is required. The fake model supplies two decisions. The registry and the handler are real.

```go
package example_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/agent"
	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/tools"
)

func TestCedarDistance(t *testing.T) {
	type request struct {
		Trail string `json:"trail"`
	}
	registry := tools.NewRegistry()
	distance := tools.NewTool("distance", "Return km for a trail by its slug.",
		func(ctx context.Context, in request) (int, error) {
			if in.Trail != "cedar" {
				return 0, fmt.Errorf("unknown trail %q", in.Trail)
			}
			return 4, nil
		})
	if err := registry.Register(distance); err != nil {
		t.Fatal(err)
	}

	model := ai.NewFakeModel().
		RespondText(`{"action":"distance","action_input":{"trail":"cedar"}}`).
		RespondText(`{"action":"final_answer","action_input":"Cedar Loop is 4 km."}`)
	guide := agent.New(model, registry, agent.WithID("trail-guide"),
		agent.WithMaxIterations(2))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()

	result, err := guide.RunWithEvents(ctx, "How long is Cedar Loop?", func(e agent.RunEvent) {
		if e.Type == agent.EventToolResult {
			t.Logf("%s returned %s", e.Tool, e.Output)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Iterations != 2 || len(result.ToolCalls) != 1 ||
		result.ToolCalls[0].Name != "distance" || result.ToolCalls[0].Output != "4" ||
		result.Output != "Cedar Loop is 4 km." {
		t.Fatalf("unexpected run %+v", result)
	}
}
```

Expect `distance returned 4` and `PASS: TestCedarDistance`. The output is scripted, so checking its text alone would let a broken tool pass. The test also verifies the call count, selected tool and serialized observation.

## Read the conversation in order

1. Forest builds a system message from the configured prompt and names and descriptions of registered tools. If the memory supplies a summary, it follows in another system message. Prior messages and the new question come next.
2. The first model response names `distance`. The agent passes the raw JSON object in `action_input` to the tool. The typed handler returns an integer, which serializes to `4`.
3. Forest appends a message containing `Observation: 4`. The model gets that observation on the next iteration.
4. `final_answer` ends the run. A string becomes `result.Output` without its JSON quotes. A structured final answer remains JSON text. Decode it and validate its fields before using it as a business record.

The final answer uses an iteration too. Set `WithMaxIterations(1)` in the test to see the lookup succeed and the run fail with `agent reached max iterations (1) without final answer`. A timeout and an iteration limit serve different purposes. The first bounds elapsed work in cooperating components, while the second limits model turns.

## Configure prompts and memory

The default is ten iterations and a 20-message buffer. A tool exchange can consume several messages. If you customize the instruction, preserve the JSON action contract. Start with `cfg := agent.DefaultConfig()`, append domain instructions to `cfg.SystemPrompt` and pass `agent.WithConfig(cfg)`. An empty `Config` supplied through `WithConfig` replaces the defaults, including the iteration limit.

A second call on the same agent sees earlier tasks, model messages and observations. Use a separate agent per independent conversation. `Reset` clears its current conversation and memory. Calls on the same agent are serialized, so a long-running task can delay the next one. For durable facts that must outlive a conversation, connect [scoped memory](/docs/ai-workflows-mcp/memory).

## Report progress and recover from failures

[RunWithEvents](/reference/agent#Agent.RunWithEvents) calls its callback synchronously. Keep it short and avoid calling back into the same agent except to cancel. For a UI that consumes events independently, use `guide.Stream(ctx, task)` and read until the channel closes. Cancel the context when that UI disconnects. `WithStreamTokens(true)` enables token events on those event paths. Plain `Run` still waits for the response.

Inspect `result.Steps` when an answer looks suspicious. A malformed action or failed tool can become an observation that the model corrects on the next turn. A successful final answer can therefore follow a step with a non-nil `Error`. Check the actual step or the tool result event when a lookup is mandatory. For request metrics use [WithHooks](/reference/agent#WithHooks), keep raw arguments out of routine logs and count terminal outcomes once per run.

Run the framework's event and cancellation tests from the Forest checkout.

```bash
go test -count=1 -v ./agent -run '^TestAgent_(RunWithEvents|StreamTokens|MemoryCarriedBetweenRuns|DeadlineReported)$'
```

Next, [design a typed tool](/docs/ai-workflows-mcp/tools) or inspect the [support agent application](/examples/16_ai_support_agent).
