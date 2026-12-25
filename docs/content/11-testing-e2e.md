# Testing & Live-TCP E2E

Choose the smallest boundary that exercises the behavior you need. Verify a controller and its dependencies in memory. Use a real client when cookies, redirects, an upgraded connection or the deployed gateway are part of the contract.

| Package | Transport | Best For |
| --- | --- | --- |
| `github.com/nuulabhq/goforest/testing` (`foresttest`) | In-memory `httptest` | Exercise routing, binding, guards and application providers with local fixtures |
| `github.com/nuulabhq/goforest/e2e` | Real TCP server (`e2e.Start`) or live staging URL (`e2e.Remote`) | Full-stack HTTP, cookies, GraphQL, WebSocket, SSE, async queues, JUnit CI scenarios, load tests, and hybrid AI E2E agents |

---

## 1. Fast Module Testing (`testing/` — `foresttest`)

[Exercise HTTP requests and sessions](/docs/testing-e2e/http-tests).

`foresttest.New` creates an isolated `*foresttest.TestApp` that automatically registers `t.Cleanup` to run `app.Close`. Before the first request (or `.Start()`), swap any DI provider with `foresttest.OverrideValue[T]` or `ta.OverrideProvider(...)`:

```go
package orders_test

import (
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mail"
	foresttest "github.com/nuulabhq/goforest/testing"
)

type Order struct {
	SKU string `json:"sku" validate:"required"`
	Qty int    `json:"qty" validate:"required,min=1"`
}

func OrdersModule() *forest.Module {
	return forest.NewModule("orders").Controllers(func(mailer *mail.Mailer) forest.ControllerFunc {
		return func(r *forest.Router) {
			r.POST("/orders", forest.Handle(func(c *forest.Ctx, in Order) (map[string]string, error) {
				err := mailer.Send(c.Context(), mail.Message{
					To: []string{"buyer@acme.test"}, Subject: "Order Confirmed", Text: in.SKU,
				})
				if err != nil {
					return nil, err
				}
				return map[string]string{"id": "order-1", "status": "confirmed"}, nil
			}))
		}
	})
}

func TestCreateOrder(t *testing.T) {
	fakeMail := mail.NewFakeDriver()
	mailer := mail.New(fakeMail, "noreply@test.local")

	ta := foresttest.New(t, []*forest.Module{
		mail.Module(nil),
		OrdersModule(),
	})

	// Select a driver the test can inspect before the controller is constructed.
	foresttest.OverrideValue(ta, mailer)

	var created struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}

	ta.Post("/orders").
		JSON(map[string]any{"sku": "AXE-01", "qty": 2}).
		Do().
		ExpectStatus(201).
		ExpectHeaderContains("Content-Type", "application/json").
		DecodeJSON(&created)

	if created.ID != "order-1" || created.Status != "confirmed" {
		t.Fatalf("unexpected receipt: %+v", created)
	}
	if !fakeMail.HasSentTo("buyer@acme.test", "Order Confirmed") {
		t.Fatal("expected confirmation email to be sent")
	}
}
```

Save the complete example as `orders_test.go` in a Go module with Forest installed and run `go test -v orders_test.go`. The fixed order ID and recipient keep this test focused on the response and outbound message. The driver records the message locally. To try a rejection, start a fresh test with `qty: 0` and assert `422` with no recorded mail.

### `foresttest` Fluent API

- **Request builders**: `Get`, `Post`, `Put`, `Patch`, `Delete`, `Request(method, path)` → `.Header(k, v)`, `.Bearer(tok)`, `.Query(k, v)`, `.JSON(v)`, `.Body(ct, bytes)`, `.Do()`.
- **Assertions**: `.ExpectStatus(code)`, `.ExpectHeader(k, want)`, `.ExpectHeaderContains(k, substr)`, `.ExpectBodyContains(substr)`, `.DecodeJSON(&dst)`.
- **DI Overrides**: `foresttest.OverrideValue[T](ta, mockVal)` and `ta.OverrideProvider(forest.Provider(...))`.

---

## 2. Live-TCP End-to-End Suite (`e2e/`)

`e2e.Start(t, app)` bootstraps the app and opens an HTTP server on an available loopback port. It creates a Go client with a cookie jar and registers cleanup. Use `e2e.StartHandler` for a handler you own or `e2e.Remote(t, baseURL)` to reach an existing deployment. The local suite uses plain HTTP. TLS, proxy behavior and browser enforcement of cross-origin rules need separate checks.

```go
suite := e2e.Start(t, app,
	e2e.WithTimeout(10*time.Second),
	e2e.WithDefaultHeader("X-Request-Source", "e2e"),
	e2e.WithGraphQLPath("/graphql"),
)

// Check the endpoint, OpenAPI 3.1.0 version and paths object.
suite.AssertOpenAPIValid()
```

### Auth Personas & Cookie Jars

Each `*e2e.Suite` maintains its own cookie jar. Clones get a fresh jar and a copy of the parent’s default headers. Start with an anonymous base so derived clients do not inherit another user’s credentials.

```go
admin := suite.AsJWT(jwtSvc, auth.Claims{Subject: "usr_admin", Roles: []string{"admin"}})
apiClient := suite.AsAPIKey(testAPIKey)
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
ws := admin.WebSocket("/ws")
defer ws.Close()

ws.SendJSON(map[string]any{"event": "join", "room": "support", "ack_id": "1"})
var ack map[string]any
ws.ExpectJSON(&ack, 2*time.Second)
if ack["ack_id"] != "1" { t.Fatalf("unexpected join reply: %v", ack) }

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
	var body map[string]any
	if err := json.Unmarshal(resp.Body, &body); err != nil { return err }
	if status, _ := e2e.EvalJSONPath(body, "$.status"); status != "completed" {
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

[Test asynchronous scenarios](/docs/testing-e2e/scenarios) with bounded waits.

`e2e.NewScenario` executes ordered steps and calls the registered cleanup functions in reverse order. Return errors from steps so Forest can identify the first failure. A failing step calls `t.Fatalf`, so report export after `Run` only executes on success. Capture `go test -json` as a separate CI artifact for failures.

```go
report := e2e.NewScenario(t, "Checkout Journey").
	Step("Create cart", func() error {
		res, err := member.Post("/api/cart").JSON(map[string]any{"sku": "SAW-1"}).DoErr()
		if err != nil { return err }
		if res.Status != 201 { return fmt.Errorf("cart returned %d", res.Status) }
		return nil
	}).
	Step("Complete payment", func() error {
		res, err := member.Post("/api/checkout").DoErr()
		if err != nil { return err }
		var receipt struct { Paid bool `json:"paid"` }
		if err := json.Unmarshal(res.Body, &receipt); err != nil { return err }
		if res.Status != 200 || !receipt.Paid { return fmt.Errorf("checkout incomplete") }
		return nil
	}).
	Defer(func() {
		// Runs even if an earlier step fails
		cleanupTestCart() // remove only the test-owned fixture
	}).
	Run()

if err := os.MkdirAll("reports", 0755); err != nil { t.Fatal(err) }
if err := report.WriteJUnitXML("reports/checkout-junit.xml"); err != nil { t.Fatal(err) }
if err := report.WriteJSON("reports/checkout.json"); err != nil { t.Fatal(err) }
```

---

## 4. Concurrent Live-TCP Load Testing (`LoadTest`)

Run a bounded concurrency check against an isolated service. Choose latency thresholds for the test environment. The client and server can compete for the same CPU on a loopback run, so interpret results in that context.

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
2. A successful replay of `agent.Act(ctx, goal)` executes the recorded HTTP operations without a planning model call. The operations still run against the target and can create real records.
3. For CI, enable `StrictCache: true` or `FOREST_E2E_STRICT_CACHE=1`. A missing or broken `Act` recording fails the test. The separate `Assert` and `Explore` methods require a model. Keep these out of replay-only runs.
4. Outside strict mode, `SelfHeal: true` allows a model to propose replacement actions when a cached replay fails. Review the updated recording for changed expectations and sensitive request contents before sharing it.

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
