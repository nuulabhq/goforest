# AI SDK, RAG, Workflows & MCP

Forest treats AI engineering as a first-class application concern, integrating model providers, routing/failover, structured outputs, RAG vector stores, ReAct agents, long-term memory, evaluations, durable workflows, job queues, and MCP servers/clients directly into the DI container and tracing pipeline.

---

## 1. Core Provider Interfaces (`core/`)

Package `github.com/nuulabhq/goforest/core` defines provider-agnostic interfaces so business logic never couples to a single vendor:

| Interface | Methods |
| --- | --- |
| `core.LLM` | `Generate`, `GenerateChat`, `Stream`, `StreamChat` |
| `core.ToolLLM` | Structured tool calling & multi-turn `ModelRequest` / `ModelResponse` |
| `core.Embedder` | `Embed(ctx, texts []string) ([][]float32, error)`, `EmbedQuery(ctx, query string) ([]float32, error)` |
| `core.Transcriber` / `core.SpeechSynthesizer` / `core.ImageGenerator` | Multimodal audio & image generation |

Common call options include `core.WithTemperature`, `core.WithMaxTokens`, `core.WithTopP`, `core.WithReasoningEffort`, `core.WithThinkingBudget`, and `core.WithPromptCache`.

---

## 2. LLM Providers (`llm/`) & Model Gateway (`gateway/`)

### Direct Providers

- Native clients: `llm/openai.New(apiKey, opts...)`, `llm/anthropic.New(apiKey, opts...)`, `llm/gemini.New(apiKey, opts...)`
- Embeddings: `llm.NewVoyageEmbedder(apiKey, model)`
- OpenAI-compatible presets: `llm.NewGroq`, `llm.NewDeepSeek`, `llm.NewXAI`, `llm.NewMistral`, `llm.NewTogether`, `llm.NewPerplexity`, `llm.NewCohere`, or `llm.NewPreset(...)`

### Multi-Provider `gateway.Gateway`

`gateway` routes `"provider/model"` specs across providers with latency/cost/order sorting, automatic circuit-breaker cooldowns, BYOK support, and fallback models:

```go
gw := gateway.NewFromEnv() // auto-discovers OPENAI_API_KEY, ANTHROPIC_API_KEY, GEMINI_API_KEY, etc.

model := gw.Model("anthropic/claude-sonnet-4-20250514", gateway.RoutingOptions{
	Fallbacks: []string{"openai/gpt-4.1", "gemini/gemini-2.5-flash"},
	Sort:      gateway.SortDefault,
})

// Register globally in Forest DI (provides *gateway.Gateway & core.LLM):
// gateway.Module(gw, "anthropic/claude-sonnet-4-20250514")
```

Inspect runtime health and usage across providers with `gw.Stats()` and `gw.Providers()`.

---

## 3. AI SDK (`ai/` & `ai/cassette`)

Package `github.com/nuulabhq/goforest/ai` provides Vercel AI SDK-inspired primitives in idiomatic Go.

### `GenerateText` & `StreamText`

```go
res, err := ai.GenerateText(ctx, ai.GenerateTextRequest{
	Model:        model,
	System:       "You are a concise Go systems engineer.",
	Prompt:       "Explain why pgqueue uses SELECT FOR UPDATE SKIP LOCKED.",
	Tools:        toolRegistry, // optional *tools.Registry
	MaxSteps:     5,
	Guardrails:   ai.TextPolicy(regexp.MustCompile(`(?i)secret_key`), true),
	Options:      []core.Option{core.WithTemperature(0.2)},
})
fmt.Println(res.Text)
```

For token streaming (ideal inside a `ctx.SSE()` route):

```go
stream, err := ai.StreamText(ctx, ai.GenerateTextRequest{
	Model:  model,
	Prompt: "Write a haiku about static Go binaries.",
})
if err != nil {
	return err
}
defer stream.Close()

for chunk := range stream.TextStream {
	_ = sse.Send("token", chunk)
}
finalRes, err := stream.Wait()
```

### Structured Outputs (`GenerateObject` & `ObjectOutput`)

Infer JSON schemas directly from Go structs and unmarshal strongly-typed responses:

```go
type TicketTriage struct {
	Category string `json:"category"`
	Priority string `json:"priority"`
	Summary  string `json:"summary"`
}

obj, err := ai.GenerateObject[TicketTriage](ctx, ai.GenerateObjectRequest[TicketTriage]{
	Model:      model,
	Prompt:     "Classify: Billing page returns 500 when updating VAT ID.",
	SchemaName: "ticket_triage",
})
// Or pass Output: ai.ObjectOutput[TicketTriage]("ticket_triage") to GenerateTextRequest
```

### Guardrails & PII Masking

- `ai.Guardrails{Input: ..., Output: ...}` runs before every model step and before output/tool calls are released.
- `ai.TextPolicy(blockedRegexp, mask)` blocks or redacts matching input/output patterns.
- `ai.MaskPII(text)` scrubs emails, phone numbers, and common PII tokens.

### Deterministic Offline Testing (`ai/cassette`)

Record live LLM calls once and replay them deterministically in CI with zero network traffic or API spend:

```go
wrapped, err := cassette.WrapModel("testdata/triage.cassette.json", cassette.ModeAuto, toolLLM)
// ModeRecord: call real model & save (scrubbing secret headers)
// ModeReplay: replay offline with zero network calls
// ModeAuto: replay if file exists, otherwise record
```

Register `ai.Module(model, guardrails...)` to inject `*ai.Service` across controllers and services.

---

## 4. Retrieval-Augmented Generation (`rag/`)

Package `github.com/nuulabhq/goforest/rag` indexes documents into pluggable `VectorStore` backends with configurable chunkers and rerankers:

| Backend | Constructor | Notes |
| --- | --- | --- |
| `MemoryStore` | `rag.NewMemoryStore()` | Zero-setup in-memory cosine similarity store |
| `PGVectorStore` | `rag.NewPGVectorStore(pool, "doc_chunks")` | PostgreSQL + `pgvector` over `pgxpool` |
| `QdrantStore` | `rag.NewQdrantStore(rag.QdrantConfig{BaseURL: ..., Collection: ...})` | Pure-Go Qdrant HTTP REST store |

```go
idx := &rag.Index{
	Model:   embedder,
	Store:   rag.NewMemoryStore(),
	Chunker: rag.MarkdownChunk, // or rag.RecursiveChunk
}

_ = idx.Ingest(ctx, rag.Document{
	ID:       "runbook-1",
	Text:     "# Incident Response\nRestart stuck workers with `forest ops`...",
	Metadata: map[string]string{"team": "sre"},
}, 512, 64)

hits, err := idx.Search(ctx, "how to restart stuck workers", map[string]string{"team": "sre"}, 5)

// Plug directly into ai dynamic context retrieval with optional reranking:
retriever := idx.AsContextRetriever(nil, rag.CohereReranker(apiKey, "rerank-v3.5", "", nil))
// Or fuse multi-query results with rag.ReciprocalRankFusion(60, vectorHits, keywordHits)
```

---

## 5. Agents (`agent/`), Long-Term Memory (`memory/`) & Evals (`eval/`)

### ReAct & Multi-Agent Orchestration (`agent/`)

```go
ag := agent.New(model, toolRegistry,
	agent.WithSystemPrompt("You resolve customer support tickets accurately."),
	agent.WithMaxIterations(6),
	agent.WithMemory(agent.NewBufferMemory(20)),
	agent.WithHooks(agent.LoggingHooks(log.Printf)),
)

result, err := ag.Run(ctx, "Check order #9001 and issue a replacement if delayed.")
```

`agent` also includes `NewSummaryMemory`, `NewSupervisor`, `NewHierarchicalSupervisor`, `NewStateMachine`, `NewPipeline`, `NewConsensus`, `NewDebate`, and `NewChannelHub` for multi-agent patterns.

### Long-Term Memory (`memory/`)

`memory.New(memory.Config{...})` extracts atomic facts from conversations, reconciles updates (`ADD`/`UPDATE`/`INVALIDATE`/`NOOP`) with temporal validity history, and searches using hybrid vector + BM25 RRF ranking:

```go
mem := memory.New(memory.Config{
	LLM:      model,
	Embedder: embedder,
	// Store defaults to NewInMemoryStore(); also supports FileStore, memory/pgstore, or memory/mem0
})
```

### Model Evaluations (`eval/`)

Compare prompts and models with exact match (`eval.Exact`) or LLM-as-a-judge (`eval.Judge`) graders and enforce minimum score regression gates in CI:

```go
reports, err := eval.Compare(ctx,
	[]eval.Case{{Input: "2+2?", Expected: "4"}},
	[]eval.Variant{{Name: "fast", Model: fastModel, USDPerK: 0.0005}},
	eval.Exact,
	0.95, // fails with error if mean score < 0.95
)
```

---

## 6. Job Queues (`queue/` & `queue/pgqueue`)

Forest provides a unified `queue.Queue` contract with in-memory (`queue.NewMemoryQueue`), Redis/Dragonfly, sharded queues, dead-letter queues (`DLQ`), delayed jobs, and PostgreSQL `SELECT ... FOR UPDATE SKIP LOCKED` leases (`queue/pgqueue`).

```go
// In-memory / Redis queue worker
q := queue.NewMemoryQueue()
worker := queue.NewWorker(q).WithMaxRetries(3)
worker.Handle("invoice.pdf", func(ctx context.Context, job *queue.Job) error {
	var payload InvoiceJob
	if err := job.UnmarshalPayload(&payload); err != nil {
		return err
	}
	return generatePDF(ctx, payload.ID)
})
worker.Start(ctx, 4)
defer worker.Stop()

job, _ := queue.NewJob("invoice.pdf", InvoiceJob{ID: "inv_99"})
_ = q.Enqueue(ctx, job)
```

For transactional PostgreSQL queues with automatic lease heartbeats, crash recovery reaping, idempotency keys, and dead-letter tables, use `pgqueue.New(ctx, pool, pgqueue.Config{})` (implements `queue.Queue`, `DelayedEnqueuer`, and `DLQMover`). Register `queue.Module(q)` in `forest.New(...)` to inject `queue.Queue` globally.

---

## 7. Durable Workflows (`workflow/`)

Package `github.com/nuulabhq/goforest/workflow` orchestrates multi-step durable processes with retries, timeouts, parallel fan-out, checkpoints, human approvals, external signals, webhooks, cron schedules, and Saga compensations.

```go
wf := workflow.New("refund-approval").
	Version("1.0").
	Step("validate-order", func(ctx context.Context, s *workflow.State) (any, error) {
		orderID, _ := s.Get("order_id")
		return map[string]any{"order_id": orderID, "eligible": true}, nil
	}).
		Retry(workflow.NewRetryPolicy()).
		Timeout(10 * time.Second).
		Then().
	Parallel("enrichment",
		workflow.Action("fraud-check", func(ctx context.Context, s *workflow.State) (any, error) {
			return "low-risk", nil
		}),
		workflow.Action("ledger-snapshot", func(ctx context.Context, s *workflow.State) (any, error) {
			return 4900, nil
		}),
	).Then().
	Checkpoint("pre-approval").
	AwaitApproval("manager-review", []string{"finance@example.com"}).
		Timeout(24 * time.Hour).
		Then().
	Step("execute-refund", func(ctx context.Context, s *workflow.State) (any, error) {
		return "refunded", nil
	}).
		Compensate(func(ctx context.Context, s *workflow.State) error {
			// Automatically invoked in reverse order if a later step fails (Saga rollback)
			return reverseRefundHold(ctx, s)
		}).
		Then().
	Build()

engine := workflow.NewEngine(workflow.NewMemoryPersistence()) // or workflow.NewPersistence(redisClient)
engine.Register(wf)

stateID, err := engine.Start(ctx, "refund-approval", map[string]any{"order_id": "ord_42"})
// Later, when a manager approves:
err = engine.Approve(ctx, stateID, "finance@example.com")
```

Register `workflow.Module(engine)` to expose `*workflow.Engine` and `*workflow.Cron` globally in DI (starting cron schedules on bootstrap and stopping cleanly on shutdown).

> **Concurrency tip**: Inside `Parallel` steps, always use `state.Get(...)`, `state.Set(...)`, `state.GetResult(...)`, and `state.Update(...)` rather than indexing `state.Data` directly.

---

## 8. Model Context Protocol (`mcp/`)

Package `github.com/nuulabhq/goforest/mcp` wraps the official MCP Go SDK (`github.com/modelcontextprotocol/go-sdk`) with typed Go tool registration, Forest DI module mounting, bearer auth, and client connections.

### Building & Mounting an MCP Server

```go
type SearchDocsIn struct {
	Query string `json:"query" jsonschema:"Semantic search query"`
	TopK  int    `json:"top_k,omitempty" jsonschema:"Maximum results to return"`
}

type SearchDocsOut struct {
	Hits []string `json:"hits"`
}

srv := mcp.NewServer("timberops-mcp", "0.1.0", nil)

mcp.AddTool(srv, "search_docs", "Search the indexed engineering knowledge base",
	func(ctx context.Context, in SearchDocsIn) (SearchDocsOut, error) {
		k := in.TopK
		if k <= 0 {
			k = 5
		}
		hits, err := ragIndex.Search(ctx, in.Query, nil, k)
		if err != nil {
			return SearchDocsOut{}, err
		}
		out := make([]string, 0, len(hits))
		for _, h := range hits {
			out = append(out, h.Text)
		}
		return SearchDocsOut{Hits: out}, nil
	},
	mcp.ReadOnly(),
	mcp.Title("Search Knowledge Base"),
)

// Mount as a Streamable HTTP endpoint (/mcp) inside any Forest app:
app := forest.New([]*forest.Module{
	mcp.Module(srv, "/mcp"),
})

// Or run standalone over stdio for Claude Desktop / Cursor / CLI clients:
// _ = srv.ServeStdio(ctx)
```

For large tool catalogs, use `mcp.NewGatewayServer(api, runner, opts)` to expose search, describe, batch-call, and sandboxed code execution meta-tools without bloating LLM context windows.

### Connecting as an MCP Client

Connect to any stdio or Streamable HTTP MCP server using `mcp.Connect`:

```go
client, err := mcp.Connect(ctx, mcp.ServerConfig{
	Name:    "timberops",
	URL:     "http://localhost:8080/mcp",
	Headers: map[string]string{"Authorization": "Bearer " + token},
	Timeout: 30 * time.Second,
})
if err != nil {
	return err
}
defer client.Close()

// Call a tool directly
res, err := client.CallTool(ctx, "search_docs", map[string]any{"query": "deploy checklist", "top_k": 3})

// Or register all remote MCP tools into a Forest *tools.Registry for agents:
err = client.RegisterTools(ctx, agentToolRegistry, "timberops_")
```

---

**Previous**: [Storage, Mail, Notify, CQRS, Flags & i18n](09-batteries-ecosystem.md) · **Next**: [Testing & Live-TCP E2E](11-testing-e2e.md)
