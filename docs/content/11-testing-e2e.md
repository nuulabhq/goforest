# Testing & Live-TCP E2E

Forest ships two complementary testing layers so you can validate both isolated modules in microseconds and complete distributed systems over real TCP sockets:

| Package | Transport | Best For |
| --- | --- | --- |
| `github.com/nuulabhq/goforest/testing` (`foresttest`) | In-memory `httptest` | Fast unit & module integration tests with NestJS-style DI overrides |
| `github.com/nuulabhq/goforest/e2e` | Real TCP server (`e2e.Start`) or live staging URL (`e2e.Remote`) | Full-stack HTTP, cookies, GraphQL, WebSocket, SSE, async queues, JUnit CI scenarios, load tests, and hybrid AI E2E agents |

---

## 1. Fast Module Testing (`testing/` — `foresttest`)

`foresttest.New` creates an isolated `*foresttest.TestApp` that automatically registers `t.Cleanup` to run `app.Close`. Before the first request (or `.Start()`), swap any DI provider with `foresttest.OverrideValue[T]` or `ta.OverrideProvider(...)`:

```go
package orders_test

import (
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mail"
	foresttest "github.com/nuulabhq/goforest/testing"
)

func TestCreateOrder(t *testing.T) {
	fakeMail := mail.NewFakeDriver()
	mailer := mail.New(fakeMail, "noreply@test.local")

	ta := foresttest.New(t, []*forest.Module{
		mail.Module(nil),
		OrdersModule(),
	})

	// Replace real provider before app bootstrap (NestJS overrideProvider equivalent)
	foresttest.OverrideValue(ta, mailer)

	var created struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}

	ta.Post("/orders").
		Bearer("test-token").
		Header("X-Tenant-ID", "acme").
		JSON(map[string]any{"sku": "AXE-01", "qty": 2}).
		Do().
		ExpectStatus(201).
		ExpectHeaderContains("Content-Type", "application/json").
		DecodeJSON(&created)

	if !fakeMail.HasSentTo("buyer@acme.test", "Order Confirmed") {
		t.Fatal("expected confirmation email to be sent")
	}
}
```

### `foresttest` Fluent API

- **Request builders**: `Get`, `Post`, `Put`, `Patch`, `Delete`, `Request(method, path)` → `.Header(k, v)`, `.Bearer(tok)`, `.Query(k, v)`, `.JSON(v)`, `.Body(ct, bytes)`, `.Do()`.
- **Assertions**: `.ExpectStatus(code)`, `.ExpectHeader(k, want)`, `.ExpectHeaderContains(k, substr)`, `.ExpectBodyContains(substr)`, `.DecodeJSON(&dst)`.
- **DI Overrides**: `foresttest.OverrideValue[T](ta, mockVal)` and `ta.OverrideProvider(forest.Provider(...))`.

---

## 2. Live-TCP End-to-End Suite (`e2e/`)

Unlike in-memory recorders, `e2e.Start(t, app)` binds a real ephemeral TCP listener with an HTTP cookie jar so redirects, hijackable WebSockets, SSE streams, timeouts, TLS/CORS headers, and connection pooling behave identically to production. Use `e2e.Remote(t, "https://staging.example.com")` to run the exact same test suite against a deployed environment.

```go
suite := e2e.Start(t, app,
	e2e.WithTimeout(10*time.Second),
	e2e.WithDefaultHeader("X-Request-Source", "e2e"),
	e2e.WithGraphQLPath("/graphql"),
)

// Validate the auto-generated OpenAPI 3.1 schema
suite.AssertOpenAPIValid()
```

### Auth Personas & Cookie Jars

Each `*e2e.Suite` maintains its own `http.CookieJar`. Clone isolated client personas without mutating the parent suite:

```go
admin := suite.AsJWT(jwtSvc, auth.Claims{Subject: "usr_admin", Roles: []string{"admin"}})
apiClient := suite.AsAPIKey("sk_live_demo")
member := suite.AsBearer(accessToken)
anon := suite.Clone() // fresh isolated cookie jar
```

### Fluent HTTP, JSONPath, HTML & Snapshots

```go
var ticketID int64

admin.Post("/api/tickets").
	JSON(map[string]any{"title": "Printer offline", "priority": "high"}).
	Do().
	ExpectCreated().
	ExpectLatencyUnder(250 * time.Millisecond).
	ExpectJSONPath("$.priority", "high").
	ExpectJSONExists("$.id").
	CaptureJSONPath("$.id", &ticketID)

admin.Get("/api/tickets").
	Do().
	ExpectOK().
	ExpectJSONLen("$.items", 1)

// SSR HTML page assertions
anon.Get("/blog/hello-forest").
	Do().
	ExpectOK().
	ExpectTitle("Hello Forest — MossCMS").
	ExpectBodyContains("Pure Go")

// Golden snapshot assertions (writes/compares against testdata/snapshots/)
admin.Get("/api/public/catalog").
	Do().
	ExpectOK().
	ExpectSnapshot("testdata/snapshots", "catalog_v1")
```

### GraphQL E2E Client

```go
admin.GraphQL(`
	query GetTicket($id: ID!) {
		ticket(id: $id) { id title author { name } }
	}
`).
	Operation("GetTicket").
	Var("id", ticketID).
	Do().
	ExpectNoErrors().
	ExpectDataPath("$.ticket.title", "Printer offline")
```

### Realtime WebSocket & SSE Clients

Test real RFC 6455 WebSockets and `text/event-stream` endpoints over live TCP:

```go
// WebSocket
ws := admin.WebSocket("/ws?user_id=u1")
defer ws.Close()

ws.SendJSON(map[string]any{"event": "join", "room": "presence-support", "ack_id": "1"})
var ack map[string]any
ws.ExpectJSON(&ack, 2*time.Second)

// Server-Sent Events
sse := admin.SSE("/api/events/stream")
defer sse.Close()

ev := sse.ExpectEvent("ticket.created", 3*time.Second)
```

### Flake-Free Async Assertions (`Eventually` / `Consistently`)

Wait cleanly for background queues, durable workflows, or async event listeners without brittle `time.Sleep` calls:

```go
e2e.Eventually(t, 5*time.Second, 25*time.Millisecond, func() error {
	resp, err := admin.Get("/api/jobs/42").DoErr()
	if err != nil {
		return err
	}
	if status, _ := e2e.EvalJSONPath(mustJSON(resp.Body), "$.status"); status != "completed" {
		return fmt.Errorf("still %v", status)
	}
	return nil
})

// Verify an invariant remains true over a window
e2e.Consistently(t, 300*time.Millisecond, 50*time.Millisecond, func() error {
	return checkNoDeadLetterJobs()
})
```

---

## 3. Multi-Step Scenarios & CI Reports

`e2e.NewScenario` organizes complex user journeys into timed steps with guaranteed `Defer` cleanup and exports standard JSON or JUnit XML reports for GitHub Actions / GitLab CI:

```go
report := e2e.NewScenario(t, "Checkout Journey").
	Step("Create cart", func() error {
		member.Post("/api/cart").JSON(map[string]any{"sku": "SAW-1"}).Do().ExpectCreated()
		return nil
	}).
	Step("Complete payment", func() error {
		member.Post("/api/checkout").Do().ExpectOK().ExpectJSONPath("$.paid", true)
		return nil
	}).
	Defer(func() {
		// Runs even if an earlier step fails
		admin.Delete("/api/test-fixtures").Do()
	}).
	Run()

_ = report.WriteJUnitXML("reports/checkout-junit.xml")
_ = report.WriteJSON("reports/checkout.json")
```

---

## 4. Concurrent Live-TCP Load Testing (`LoadTest`)

Assert throughput and tail latency SLAs right inside your Go test suite:

```go
res := suite.LoadTest(e2e.LoadConfig{
	Concurrency: 16,
	Requests:    1000,
	MaxErrorPct: 0.0,
	MaxP95:      50 * time.Millisecond,
}, func(workerID, iter int) error {
	resp, err := suite.Get("/health").DoErr()
	if err != nil {
		return err
	}
	if resp.Status != 200 {
		return fmt.Errorf("status %d", resp.Status)
	}
	return nil
})

t.Logf("RPS=%.0f p50=%s p95=%s p99=%s", res.RPS, res.P50, res.P95, res.P99)
```

---

## 5. Hybrid AI E2E Agent & Zero-LLM Deterministic Replay

`suite.Agent(llm, cfg)` combines natural-language authoring with deterministic CI execution:

1. **First run (Authoring)**: `agent.Act(ctx, goal)` uses your LLM to plan HTTP steps against the live app, executes them, and writes the exact recorded HTTP steps into `.forest/e2e-cache/`.
2. **Subsequent & CI runs (Zero-LLM Replay)**: `agent.Act(ctx, goal)` replays the cached actions directly over TCP with **zero LLM calls**, zero latency overhead, and zero API cost.
3. **Strict CI Mode (`StrictCache: true` or `FOREST_E2E_STRICT_CACHE=1`)**: Fails fast if a recording is missing or broken so CI never unexpectedly invokes an LLM.
4. **Self-Healing (`SelfHeal: true`)**: When an API contract evolves locally, the agent automatically re-invokes the LLM to repair and update the cached recording.

```go
ag := suite.Agent(model, e2e.AgentConfig{
	CacheDir:    ".forest/e2e-cache",
	StrictCache: false, // set true (or FOREST_E2E_STRICT_CACHE=1) in CI
	SelfHeal:    true,
	MaxSteps:    10,
})

// 1. Natural-language goal backed by deterministic replay cache
actRes := ag.Act(ctx, "Create a new urgent ticket and verify it appears in the open list")

// 2. Semantic AI assertion against any response or payload
ag.Assert(ctx, "The response confirms the ticket is open with high urgency", actRes.LastResponse)

// 3. Autonomous exploratory QA across your API
exploreRep, err := ag.Explore(ctx, "Probe edge cases on ticket creation and pagination")
```

### Exporting Pure Go Tests & Running the E2E MCP Server

- **Eject to pure Go**: Call `e2e.ExportGoTest("TestTicketLifecycle", rec)` on any `*e2e.ReplayRecording` from `ag.Cache().Load(goal)` to generate a standalone, zero-AI Go E2E test file.
- **Expose E2E to Coding Agents**: Call `e2e.NewMCPServer(suite, ".forest/e2e-cache")` to mount an MCP server that lets Claude Code, Cursor, or CI agents run live E2E flows, inspect responses, and author cached recordings interactively.

---

**Previous**: [AI SDK, RAG, Workflows & MCP](10-ai-workflows-mcp.md) · **Next**: [Observability & Benchmarks](12-observability-benchmarks.md)
