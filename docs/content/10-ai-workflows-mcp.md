# AI SDK, RAG, Workflows & MCP

A ranger asks, “Is Cedar Loop open, and can you notify the volunteer crew if it closes?” The ranger is asking for two things. The first needs an answer grounded in a current trail record. The second creates a lasting commitment, even if the browser disconnects. Start with the answer. To try a complete program without credentials, [run a two-process MCP lookup](/docs/ai-workflows-mcp/mcp-server) or [follow a refund through approval](/docs/examples/refund-approval). Each section shows where to add the next capability.

To use an agent to create a project, add features and deploy it, [connect the Forest CLI to an MCP client](/docs/cli-deployment/agent-cli).

To test an assistant without a model key, [check a recorded tool call](/docs/ai-workflows-mcp/trajectory-checks). For a running application, [inspect requests and grades in TrajectDB](/docs/ai-workflows-mcp/trajectdb) or [send AI metadata to Phoenix, Langfuse or an OTLP collector](/docs/ai-workflows-mcp/ai-tracing). These features require Forest v0.6.0 or later.

## 1. Core Provider Interfaces (`core/`)

A visitor asks about a specific trail. Read the authorized record by ID first, then ask the model to explain the status in plain language. The application returns the actual record and revision alongside the generated wording so the browser has a reliable value for its status badge. Keep the delivery of notifications separate from this read path.

```go
package example

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
)

type Trail struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Revision int    `json:"revision"`
}

type Ranger struct {
	Model   core.LLM
	Current func(context.Context, string) (Trail, error)
}

type Answer struct {
	Source Trail      `json:"source"`
	Text   string     `json:"text"`
	Usage  core.Usage `json:"usage"`
}

func (r Ranger) Ask(ctx context.Context, id, question string) (Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	record, err := r.Current(ctx, id)
	if err != nil {
		return Answer{}, err
	}
	if record.ID != id || record.Status == "" || record.Revision < 1 {
		return Answer{}, errors.New("no current report")
	}
	source, err := json.Marshal(record)
	if err != nil {
		return Answer{}, err
	}
	reply, err := ai.GenerateText(ctx, ai.GenerateTextRequest{
		Model: r.Model, Instructions: "Explain only the recorded status. Do not promise notifications.",
		Prompt:  "Record: " + string(source) + "\nQuestion: " + question,
		Options: []core.Option{core.WithMaxTokens(160)}, MaxSteps: 1,
	})
	if err != nil {
		return Answer{Source: record}, err
	}
	return Answer{Source: record, Text: reply.Text, Usage: reply.Usage}, nil
}
```

When the source says that Cedar Loop is closed at revision 12, the API can return `source.status` and `source.revision` unchanged even if you later change the model. Handle lookup failures before calling the provider. If text generation fails, the caller can still show the verified source from the partial answer.

[Choose a provider interface](/docs/ai-workflows-mcp/providers) for a text, tool or embedding request. You can [adapt a private model](/docs/ai-workflows-mcp/custom-model) without changing `Ranger.Ask`. The separate `core.Embedder` interface is useful when the search index and the assistant use different providers.

## 2. LLM Providers (`llm/`) & Model Gateway (`gateway/`)

### Direct Providers

Create a provider at the point where you construct the assistant. Keep the provider object outside the handler and pass the request context through each operation. Start with a single provider so you can tell whether an error came from your application, the request format or the model.

The fragments below use the application’s configured provider, request context, repositories and authenticated session. This first one reads `OPENAI_API_KEY` through the client constructor. Supply a model ID enabled for your account.

```go
model := openai.New("", openai.WithModel(cfg.ChatModel))
ranger := Ranger{Model: model, Current: trails.CurrentForVisitor}
answer, err := ranger.Ask(ctx, "cedar", "Can I hike Cedar Loop?")
if err != nil { return err }
return c.OK(answer)
```

| Client | First integration check |
| --- | --- |
| [OpenAI and compatible endpoints](/docs/ai-workflows-mcp/openai) | Inspect the request path, token limit and streaming events sent through a test transport. |
| [Anthropic](/docs/ai-workflows-mcp/anthropic) | Replay a tool result in a second turn and check which content blocks are retained. |
| [Gemini](/docs/ai-workflows-mcp/gemini) | Check the mapping between chat messages and the provider's content parts. |

### Multi-Provider `gateway.Gateway`

A busy trail office might send routine questions to one model and complicated requests to another. Register the available providers in the [gateway](/docs/ai-workflows-mcp/gateway). Define which models are acceptable substitutes before you [configure fallback and routing](/docs/ai-workflows-mcp/routing). An endpoint that can complete a sentence may have no way to emit a tool call. Verify every fallback against the same contract test.

Record the attempted model, deadline and final error for each call. Multiplying a gateway retry by an SDK retry and a worker retry can run the same request many times. Put the retry limit where you can account for the full cost.

```go
gw := gateway.NewFromEnv()
chat := gw.Model("openai/default", gateway.RoutingOptions{
    Fallbacks: []string{"anthropic/default"},
})
ranger := Ranger{Model: chat, Current: trails.CurrentForVisitor}
```

Configure both provider credentials before relying on that fallback. Inspect `chat.Candidates()` to see the resolved destinations. When data must remain with one provider, restrict the route using `RoutingOptions.Only`.

## 3. AI SDK (`ai/` & `ai/cassette`)

### `GenerateText` & `StreamText`

Use [text generation](/docs/ai-workflows-mcp/generate-text) for a completed response that you can check before returning it. Choose [streaming](/docs/ai-workflows-mcp/streaming) when seeing progress matters. Consume the stream and check the terminal result. A client that received the first sentence may still be missing an important closure notice.

```go
request := ai.GenerateTextRequest{
    Model: model, Prompt: question,
    Instructions: "Answer using only the supplied record.\n" + publishedRecord,
    Options: []core.Option{core.WithMaxTokens(160)},
}
result, err := ai.GenerateText(ctx, request)
if err != nil { return err }
return c.OK(result.Text)
```

Replace the call with `ai.StreamText(ctx, request)` to use the streaming transport below. Choose one path per request. Calling both initiates two generations.

### Structured Outputs (`GenerateObject` & `ObjectOutput`)

For a dispatch screen, define the fields the application needs, such as `trailID`, `status` and `sourceRevision`. [Decode a typed result](/docs/ai-workflows-mcp/structured-output), then compare the revision with your authoritative record before acting. A valid JSON object can still refer to yesterday's report.

```go
type Dispatch struct {
    TrailID string `json:"trailID"`
    Status string `json:"status" enum:"open,closed"`
    Revision int `json:"sourceRevision"`
}
result, err := ai.GenerateObject(ctx, ai.GenerateObjectRequest[Dispatch]{
    Model: model, SchemaName: "dispatch", Prompt: publishedRecord,
})
if err != nil { return err }
d := result.Object
if d.TrailID != source.ID || d.Revision != source.Revision || d.Status != source.Status {
    return errors.New("dispatch disagrees with the current report")
}
```

A dispatch screen that needs only stored fields can read the source directly. Extraction is useful for moving a free-text ranger report into a reviewable draft. For a tool loop, use `Output: ai.ObjectOutput[Dispatch]("dispatch")` on the text request.

### Guardrails & PII Masking

Before a request leaves your service, remove information the model does not need. In this case the model needs the trail record. The volunteer roster belongs in the notification service. [Exercise a rejected request and a budget limit](/docs/ai-workflows-mcp/budgets-guardrails) and assert how many provider calls were actually made.

```go
request.Guardrails = ai.TextPolicy(regexp.MustCompile("(?i)internal-only"), true)
request.Budget = &ai.Budget{MaxTotalTokens: 2400}
request.MaxSteps = 2
```

Apply these settings before generation. The text policy masks supported patterns. Remove structured private fields at the application boundary too. A budget uses reported usage and can be exceeded by the final request.

### `ai.ModuleWithConfig` — Named Model & Embedder Registry, Resilience, Pricing & Budgets

Keep names such as `ranger-chat` and `trail-search` stable in the application. [Inject a registry and trace a fallback call](/docs/ai-workflows-mcp/model-registry) at the composition root. Supply prices for the actual model used. Treat unknown pricing or missing token usage as a measurement gap. Check usage even on errors because the provider may have processed the request before your service rejected the result.

```go
models := ai.ModuleWithConfig(ai.ModuleConfig{
    DefaultModel: "ranger-chat",
    Models: map[string]ai.ModelConfig{
        "ranger-chat": {Model: chat, MaxOutputTokens: 160, Pricing: &prices},
    },
    DefaultEmbedder: "trail-search",
    EmbeddingModels: map[string]core.Embedder{"trail-search": embedder},
    Defaults: ai.DefaultsConfig{Timeout: 15*time.Second},
})
```

Import `models` into the application and request `*ai.Service` in a constructor. Per-call settings can override defaults. Measure generation and indexing separately so an ingestion batch cannot be mistaken for user traffic.

### Guarded Agent Functions & Dual MCP Export (`ai.AgentFunction`)

Write one typed read operation for the trail lookup. [Expose it as a tool](/docs/ai-workflows-mcp/tools) with an explicit input type, validation and access checks. [Test both the agent registry and the MCP client](/docs/ai-workflows-mcp/guarded-tools) with one permitted and several rejected requests. Both paths must resolve the caller's allowed park before reading a trail. Derive that identity from the caller context.

```go
type Lookup struct { ID string `json:"id"` }
read := ai.AgentFunction("lookup_trail", "Read a published trail record",
    func(ctx context.Context, in Lookup) (Trail, error) {
        return trails.CurrentForVisitor(ctx, in.ID)
    }, ai.WithToolScopes("trails:read"), ai.ToolReadOnly())
registry := tools.NewRegistry()
if err := registry.Register(read.AsTool()); err != nil { return err }
```

For a local call, pass verified grants with `ai.WithScopes(ctx, session.Scopes...)`. On the MCP side register `read.AsTool()` through `server.AddForestTool` with an interceptor that maps verified MCP identity and grants into the AI context. The [complete shared-tool example](/docs/ai-workflows-mcp/guarded-tools) shows that bridge.

### HTTP UI Message Stream (`ai.PipeUIStream` / `ai.WriteUIStream`)

The browser needs to distinguish a partial answer from a finished one. The [streaming guide](/docs/ai-workflows-mcp/streaming) follows progress through the HTTP response. Validate the request before committing headers. After streaming begins, cancel downstream work when the reader closes and report any terminal failure through the stream protocol.

```go
stream, err := ai.StreamText(c.Context(), request)
if err != nil { return err }
defer stream.Close()
return ai.PipeUIStream(c, stream)
```

For a standard `net/http` handler, call `ai.WriteUIStream(w, stream)`. A consumer outside HTTP can read `stream.TextStream`, then call `stream.Wait()` to check the aggregate result and error.

### Durable Human-in-the-Loop Action Ledger (`ai.ApprovalLedger`)

A notification goes to real people. Show the reviewer the recipients and message, persist the proposal and return its action ID. Use the [approval ledger](/docs/ai-workflows-mcp/approvals) to recover the pending action after a restart. Recheck the caller's permissions and the trail revision before dispatch. Give the notification operation a deduplication key so a repeated delivery attempt cannot send a second copy.

```go
loop := ai.NewToolLoopAgent(ai.ToolLoopConfig{
    Model: model, Tools: noticeTools,
}).RequireApproval("notify_volunteers")
run, pending, err := ledger.RunOrPropose(ctx, loop, requestText,
    ai.ApprovalMeta{AgentName: "ranger", RequestedBy: session.UserID, TTL: time.Hour})
if err != nil { return err }
if pending != nil {
    return c.JSON(202, map[string]string{"action_id": pending.ID})
}
return c.OK(run.Text)
```

Here `noticeTools` contains the publication operation and `ledger` uses a durable store. The authenticated reviewer later calls `ledger.Decide` with the saved action ID and the same tool configuration. A pending result means the notification still awaits a decision.

### Deterministic Offline Testing (`ai.FakeModel`, `ai.FakeEmbedder` & `ai/cassette`)

Keep separate tests for prompt construction, provider encoding and end-to-end behavior. [Script a failure and replay a fixture](/docs/ai-workflows-mcp/testing) to make the first two repeatable. Exercise [the AI playground](/playground?tab=ai) to explore the flow, then inspect the complete [TimberOps application](/examples/timberops).

A smaller version of the answer function can verify the prompt independently of storage. Start in a Go module with Forest installed. Save this file as `ranger_test.go` and run `go test -v ranger_test.go`. There is no API key, database, or background process. The model replies from a script so you can inspect the **request your application built**.

```go
package example_test

import (
    "context"
    "strings"
    "testing"

    "github.com/nuulabhq/goforest/ai"
    "github.com/nuulabhq/goforest/core"
)

func answer(ctx context.Context, model core.LLM, record, question string) (string, error) {
    result, err := ai.GenerateText(ctx, ai.GenerateTextRequest{
        Model: model,
        Prompt: "Use only this record: " + record + "\nQuestion: " + question,
    })
    if err != nil {
        return "", err
    }
    return result.Text, nil
}

func TestRanger(t *testing.T) {
    model := ai.NewFakeModel().RespondText("Cedar Loop is closed for repairs.")
    reply, err := answer(t.Context(), model, "Cedar Loop: closed", "Can I hike Cedar Loop?")
    if err != nil {
        t.Fatal(err)
    }
    call := model.LastCall()
    if call == nil || len(call.Messages) == 0 {
        t.Fatal("expected a model request")
    }
    prompt := call.Messages[len(call.Messages)-1].Content
    if !strings.Contains(prompt, "Cedar Loop: closed") || !strings.Contains(prompt, "Can I hike") {
        t.Fatalf("missing evidence or question in %q", prompt)
    }
    t.Log(reply)
}
```

The test prints `Cedar Loop is closed for repairs.` Remove the record from the prompt and run it again. The fake still gives the same plausible answer. The assertion now fails. A test that checked only the reply would have missed a broken retrieval step.

## 4. Retrieval-Augmented Generation (`rag/`)

Index published reports when visitors may describe a trail without knowing its identifier. A trail ID already known to the caller is a good database key. Use [semantic retrieval](/docs/ai-workflows-mcp/retrieval) for questions like “Which of the shaded trails are closed?” where several records might contribute. Keep the document ID and revision beside each passage so the UI can link to the source.

```mermaid
flowchart TD
    Q[Question] --> R[Search allowed records]
    R --> H{Current evidence?}
    H -->|No| U[Ask for clarification]
    H -->|Yes| M[Generate with evidence]
    M --> V[Check trail and revision]
    V --> A[Answer with source]
```

Test the empty result, a record from a different park, and an obsolete revision. Each should have a defined outcome before you measure answer quality.

```go
index := &rag.Index{Model: embedder, Store: vectors}
err := index.Ingest(ctx, rag.Document{
    ID: "cedar-12", Text: publishedRecord,
    Metadata: map[string]string{"park": "north", "edition": "2026"},
}, 800, 100)
if err != nil { return err }
hits, err := index.Search(ctx, question,
    map[string]string{"park": authorizedPark, "edition": currentEdition}, 3, nil)
if err != nil { return err }
if len(hits) == 0 { return errors.New("no matching park record") }
```

Run ingestion on publication and search on the request path. Pass relevant `hit.Text` values into the model request. Retain each `hit.ID` and its rune offsets for citations.

## 5. Agents (`agent/`), Long-Term Memory (`memory/`) & Evals (`eval/`)

### ReAct & Multi-Agent Orchestration (`agent/`)

The trail lookup has a predictable order. An [agent loop](/docs/ai-workflows-mcp/agents) becomes useful when a follow-up question changes which operation to perform. Limit turns and inspect tool events. When several specialists own different parts of the answer, compare [multi-agent orchestration](/docs/ai-workflows-mcp/multi-agent) with [typed agent networks](/docs/ai-workflows-mcp/agent-networks). Decide who can finish the conversation and what happens if a specialist times out.

```go
guide := agent.New(model, publicTools, agent.WithID("visitor-guide"),
    agent.WithMaxIterations(4), agent.WithMemory(agent.NewBufferMemory(12)))
result, err := guide.RunWithEvents(ctx, question, func(event agent.RunEvent) {
    if event.Type == agent.EventToolResult {
        slog.InfoContext(ctx, "trail lookup", "tool", event.Tool, "failed", event.Err != nil)
    }
})
```

Give each visitor a separate conversation. The text-action protocol used by `agent.New` differs from the provider-native tool calls used by `ai.NewToolLoopAgent`. Choose the latter when a write requires the approval path above.

### Long-Term Memory (`memory/`)

[Conversation memory](/docs/ai-workflows-mcp/memory) can retain the hiker's preference for short walks. Trail closures expire and need a fresh lookup. Choose a [memory store](/docs/ai-workflows-mcp/memory-stores) with a retention policy, and test two hikers asking about the same trail without sharing their private history.

```go
scope := memory.Scope{UserID: session.UserID, Namespace: "trail-preferences"}
saved, err := memories.Add(ctx, memory.AddRequest{
    Scope: scope, Text: "Prefers walks under five kilometres", Infer: memory.Bool(false),
})
if err != nil { return err }
hits, err := memories.Search(ctx, memory.SearchRequest{
    Scope: scope, Query: "short walks", Limit: 3,
})
```

Persist explicit preferences only with the visitor’s consent. Use the same scope for later searches and check ownership before updating an item by its ID.

### Model Evaluations (`eval/`)

Build [an evaluation set](/docs/ai-workflows-mcp/evaluations) with a clear answer, ambiguous trail names and a missing report. Score evidence selection separately from presentation. If retrieval returns the wrong trail, changing the wording of the final prompt will obscure where the error began.

```go
cases := []eval.Case{
    {Input: "Cedar: closed. Can I hike it?", Expected: "closed"},
    {Input: "No report. Is Pine open?", Expected: "unknown"},
}
reports, err := eval.Compare(ctx, cases, []eval.Variant{{
    Name: "status", Model: model, System: "Return only open, closed or unknown.",
}}, eval.Exact, 1)
```

Read the case-level results even when `err` reports a failed threshold. These two examples check exact labels. Add an independent retrieval check for source selection.

## 6. Job Queues (`queue/` & `queue/pgqueue`)

When a closure report arrives, [enqueue an index update](/docs/ai-workflows-mcp/queues) containing its ID and revision. [Workers](/docs/ai-workflows-mcp/workers) fetch the current record and retry transient failures. A newer revision may already be indexed when an old job runs. Check the revision at write time.

Use [PostgreSQL queues](/docs/ai-workflows-mcp/postgres-queues) when another worker must recover a lease after a crash. [Schedule a reconciliation pass](/docs/ai-workflows-mcp/scheduling) to find missed updates. Track age of the oldest pending job alongside queue depth. A single stalled closure update can matter even when the queue is almost empty.

```go
job, err := queue.NewJob("trail.index.v1", map[string]any{
    "trail": source.ID, "rev": source.Revision,
})
if err != nil { return err }
if err := jobs.Enqueue(ctx, job.WithPriority(10)); err != nil { return err }
return c.JSON(202, map[string]string{"job_id": job.ID})
```

Send that response after the publication and enqueue have succeeded. When the two writes must be coordinated, store an outbox record in the publication transaction and let a relay submit the job.

## 7. Durable Workflows (`workflow/`)

A workflow is useful when later actions depend on earlier results. Capture a closure, wait for review, notify volunteers and record delivery. Model each external write as a step whose outcome you can reconcile.

| Decision | Guide |
| --- | --- |
| Which steps run together, and how do we undo a reservation? | [Steps, retries and compensation](/docs/ai-workflows-mcp/workflows) |
| What survives a crash between dispatch and recording a receipt? | [Persistence, signals and recovery](/docs/ai-workflows-mcp/durable-workflows) |
| Can a park manager choose the trigger and actions? | [User-configurable workflows](/docs/ai-workflows-mcp/workflow-kit) |
| How do we connect a customer's external service? | [Connections](/docs/ai-workflows-mcp/connect) |
| Where should tools read and write their working files? | [Workspaces](/docs/ai-workflows-mcp/workspace) |

```go
flow := workflow.New("closure-v1").
    Step("verify", verifyApprovedClosure).Then().
    Checkpoint("verified").
    Step("deliver", notifyCrewOnce).Then().Build()
engine := workflow.NewEngine(workflow.NewPersistence(redisClient))
engine.Register(flow)
run, err := engine.StartRun(workerCtx, "closure-v1", map[string]any{
    "trail": source.ID, "revision": source.Revision,
})
```

Both application actions accept `context.Context` and `*workflow.State` and return `(any, error)`. Check `err` before persisting `run.ID` for recovery. If approval could expire while the process is down, recheck it before sending even when the verification step is already checkpointed.

## 8. Model Context Protocol (`mcp/`)

### Building & Mounting an MCP Server

An MCP server lets a second application discover and call the same trail lookup. [Run a server and a Go client in two terminals](/docs/ai-workflows-mcp/mcp-server). Verify discovery and input validation before choosing [stdio or Streamable HTTP](/docs/ai-workflows-mcp/mcp-transport). In a stdio process reserve stdout for protocol messages.

```go
server := mcp.NewServer("park-directory", "1.0.0", nil)
mcp.AddTool(server, "lookup_trail", "Read a public trail",
    func(ctx context.Context, in Lookup) (Trail, error) {
        return trails.Published(ctx, in.ID)
    }, mcp.ReadOnly())
directory := mcp.Module(server, "/visitors/mcp")
```

Include `directory` in the list of modules passed to `forest.New`. This variant exposes a public read. Use the scoped version and verified caller context for protected records.

### Resources, URI Templates, Prompts, Scopes, Guards & Progress

Use a resource for a named report, a prompt for reusable instructions and a tool for an operation. See [resources and prompts](/docs/ai-workflows-mcp/mcp-resources) and [permissions and guards](/docs/ai-workflows-mcp/mcp-permissions). Include a denied request in your test suite. The handler should never run in that case.

```go
server.AddPrompt("brief", "Draft a trail briefing",
    func(ctx context.Context, ec *mcp.ExecutionContext, args map[string]string) ([]mcp.PromptMessageSpec, error) {
        if args["trail"] == "" { return nil, errors.New("missing trail") }
        return []mcp.PromptMessageSpec{mcp.UserPrompt("Look up and summarize " + args["trail"])}, nil
    }, mcp.PromptArg("trail", "Trail ID", true))
```

The caller receives a prompt. It decides when to invoke a model. A long-running tool registered with `mcp.AddToolWithContext` can call `ec.ReportProgress(ctx, completed, total, "checked")` as records are processed.

### Connecting as an MCP Client

[Connect a client](/docs/ai-workflows-mcp/mcp-client), list the available tools and call the lookup with a known trail ID. Check the returned result for a tool failure even when transport succeeded. When many servers advertise overlapping capabilities, the [tool hub](/docs/ai-workflows-mcp/tool-hub) lets the caller find a smaller set to inspect before making a call.

```go
client, err := mcp.Connect(ctx, mcp.ServerConfig{
    Name: "park", URL: cfg.DirectoryURL, Timeout: 10*time.Second,
})
if err != nil { return err }
defer client.Close()
if _, err := client.ListTools(ctx, false); err != nil { return err }
result, err := client.CallTool(ctx, "lookup_trail", Lookup{ID: "cedar"})
if err != nil { return err }
if result.IsError { return errors.New("directory lookup failed") }
var trail Trail
if err := json.Unmarshal(result.JSON(), &trail); err != nil { return err }
```

The public directory returns the same `Trail` shape used by the initial answer service. Attach the decoded record to the response and use its ID to fetch an authoritative revision before any downstream write.
