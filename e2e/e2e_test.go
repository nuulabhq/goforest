package e2e_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/e2e"
	"github.com/nuulabhq/goforest/events"
	"github.com/nuulabhq/goforest/graphql"
	"github.com/nuulabhq/goforest/queue"
)

/* ───────────────────────── Full-Stack Test App ───────────────────────── */

type Order struct {
	ID    string `json:"id"`
	Item  string `json:"item"`
	Owner string `json:"owner"`
}

type CreateOrderReq struct {
	Item string `json:"item" validate:"required,min=2"`
}

type demoController struct {
	mu     sync.RWMutex
	orders []Order
	jwt    *auth.JWT
	bus    *events.Bus
	q      queue.Queue
}

func newDemoController(jwt *auth.JWT, bus *events.Bus, q queue.Queue) *demoController {
	return &demoController{jwt: jwt, bus: bus, q: q}
}

func (c *demoController) Routes(r *forest.Router) {
	// Cookie session endpoint
	r.POST("/session", func(ctx *forest.Ctx) error {
		ctx.SetCookie(&http.Cookie{Name: "forest_sid", Value: "sid-abc-123", Path: "/"})
		return ctx.OK(map[string]string{"session": "created"})
	})
	r.GET("/session", func(ctx *forest.Ctx) error {
		ck, err := ctx.Cookie("forest_sid")
		if err != nil {
			return forest.Unauthorized("no session cookie")
		}
		return ctx.OK(map[string]string{"sid": ck.Value})
	})

	// Protected REST Orders endpoints
	r.POST("/orders", forest.Handle(func(ctx *forest.Ctx, req CreateOrderReq) (Order, error) {
		p, _ := auth.PrincipalFromCtx(ctx)
		c.mu.Lock()
		ord := Order{ID: fmt.Sprintf("ord_%d", len(c.orders)+1), Item: req.Item, Owner: p.Subject}
		c.orders = append(c.orders, ord)
		c.mu.Unlock()
		_ = c.bus.Emit(ctx.Context(), "order.created", ord)
		if j, err := queue.NewJob("order.fulfill", ord); err == nil {
			_ = c.q.Enqueue(ctx.Context(), j)
		}
		return ord, nil
	})).Guards(auth.JWTGuard(c.jwt))

	r.GET("/orders", forest.HandleNoBody(func(_ *forest.Ctx) (map[string]any, error) {
		c.mu.RLock()
		defer c.mu.RUnlock()
		return map[string]any{"orders": c.orders}, nil
	}))

	// Real SSE streaming endpoint
	r.GET("/stream", func(ctx *forest.Ctx) error {
		sse, err := ctx.SSE()
		if err != nil {
			return err
		}
		_ = sse.Send("chunk", "hello")
		_ = sse.SendJSON("chunk", map[string]string{"word": "forest"})
		_ = sse.Send("done", "ok")
		return nil
	})

	// Real RFC 6455 WebSocket echo endpoint
	r.GET("/ws", func(ctx *forest.Ctx) error {
		ws, err := ctx.UpgradeWebSocket()
		if err != nil {
			return err
		}
		defer ws.Close()
		for {
			_, payload, err := ws.ReadMessage()
			if err != nil {
				return nil
			}
			_ = ws.WriteText("echo:" + string(payload))
		}
	})
}

func buildFullStackApp(jwtCfg auth.JWTConfig, asyncCount *atomic.Int32) *forest.App {
	schema := graphql.NewSchema()
	type PingRes struct {
		OK     bool   `json:"ok"`
		Mascot string `json:"mascot"`
	}
	graphql.Query(schema, "ping", func(_ *forest.Ctx, _ graphql.NoArgs) (PingRes, error) {
		return PingRes{OK: true, Mascot: "lumberjack-gopher"}, nil
	})

	demoMod := forest.NewModule("demo").
		Controllers(newDemoController).
		OnBootstrap(func(_ context.Context, c *forest.Container) error {
			bus := forest.MustResolve[*events.Bus](c)
			bus.OnAsync("order.created", func(_ context.Context, _ events.Event) error {
				time.Sleep(15 * time.Millisecond)
				asyncCount.Add(1)
				return nil
			})
			return nil
		})

	return forest.New([]*forest.Module{
		auth.Module(jwtCfg),
		events.Module(),
		queue.Module(nil),
		graphql.Module(graphql.ModuleOptions{Schema: schema}),
		demoMod,
	},
		forest.WithName("e2e-demo"),
		forest.WithOpenAPI(forest.OpenAPIConfig{Title: "E2E Demo API"}),
	)
}

/* ───────────────────────── E2E Test Suite ───────────────────────── */

func TestFullStackE2EOverRealTCP(t *testing.T) {
	jwtCfg := auth.JWTConfig{Secret: "forest-e2e-super-secret-32-bytes!", Issuer: "forest", TTL: time.Hour}
	jwtSvc, err := auth.NewJWT(jwtCfg)
	if err != nil {
		t.Fatalf("NewJWT: %v", err)
	}

	var asyncOrderEvents atomic.Int32
	app := buildFullStackApp(jwtCfg, &asyncOrderEvents)
	suite := e2e.Start(t, app)

	// 1. OpenAPI contract check
	suite.AssertOpenAPIValid()

	// 2. Cookie jar persists session cookies automatically over real HTTP
	suite.Get("/session").Do().ExpectStatus(http.StatusUnauthorized)
	suite.Post("/session").Do().ExpectOK().ExpectJSONPath("$.session", "created")
	suite.Get("/session").Do().ExpectOK().ExpectJSONPath("$.sid", "sid-abc-123")

	// 3. Multi-user JWT personas, JSONPath capture, and Golden Snapshot
	alice := suite.AsJWT(jwtSvc, auth.Claims{Subject: "alice", Roles: []string{"member"}})
	var createdID string
	alice.Post("/orders").JSON(CreateOrderReq{Item: "Flannel Shirt"}).Do().
		ExpectCreated().
		ExpectLatencyUnder(2 * time.Second).
		ExpectJSONPath("$.item", "Flannel Shirt").
		ExpectJSONPath("$.owner", "alice").
		ExpectJSONExists("$.id").
		CaptureJSONPath("$.id", &createdID)
	if createdID != "ord_1" {
		t.Fatalf("expected captured ID ord_1, got %q", createdID)
	}

	snapDir := t.TempDir()
	t.Setenv("UPDATE_SNAPSHOTS", "1")
	suite.Get("/orders").Do().ExpectOK().
		ExpectJSONLen("$.orders", 1).
		ExpectJSONPath("$.orders[0].id", "ord_1").
		ExpectSnapshot(snapDir, "orders_list")
	t.Setenv("UPDATE_SNAPSHOTS", "")
	suite.Get("/orders").Do().ExpectOK().ExpectSnapshot(snapDir, "orders_list")

	// 4. Flake-free Eventually waits for async event handler & background queue job
	e2e.Eventually(t, 2*time.Second, 10*time.Millisecond, func() error {
		if asyncOrderEvents.Load() != 1 {
			return fmt.Errorf("async events=%d, want 1", asyncOrderEvents.Load())
		}
		q := forest.MustResolve[queue.Queue](app.Container())
		n, err := q.Len(context.Background())
		if err != nil || n != 1 {
			return fmt.Errorf("queue len=%d err=%v, want 1", n, err)
		}
		return nil
	})

	// 5. GraphQL over real TCP
	suite.GraphQL(`{ ping { ok mascot } }`).Do().
		ExpectNoErrors().
		ExpectDataPath("$.ping.ok", true).
		ExpectDataPath("$.ping.mascot", "lumberjack-gopher")

	// 6. Real RFC 6455 WebSocket over real TCP
	ws := suite.WebSocket("/ws")
	ws.SendText("timber").ExpectText("echo:timber", 2*time.Second)
	ws.SendJSON(map[string]string{"hi": "gopher"}).ExpectText(`echo:{"hi":"gopher"}`, 2*time.Second)

	// 7. Real Server-Sent Events (SSE) stream over real TCP
	sse := suite.SSE("/stream")
	ev1 := sse.ExpectEvent("chunk", 2*time.Second)
	if ev1.Data != "hello" {
		t.Fatalf("expected SSE chunk 'hello', got %q", ev1.Data)
	}
	ev2 := sse.ExpectEvent("chunk", 2*time.Second)
	if !strings.Contains(ev2.Data, "forest") {
		t.Fatalf("expected SSE JSON containing 'forest', got %q", ev2.Data)
	}
	sse.ExpectEvent("done", 2*time.Second)

	// 8. Multi-step Scenario with Defer cleanup + JUnit XML & JSON report export
	var cleanedUp bool
	report := e2e.NewScenario(t, "Order Checkout Journey").
		Defer(func() { cleanedUp = true }).
		Step("Health check", func() error {
			suite.Get("/health").Do().ExpectOK().ExpectJSONPath("$.status", "ok")
			return nil
		}).
		Step("Create second order as Alice", func() error {
			alice.Post("/orders").JSON(CreateOrderReq{Item: "Pine Axe"}).Do().ExpectCreated()
			return nil
		}).
		Step("Verify 2 orders exist", func() error {
			suite.Get("/orders").Do().ExpectOK().ExpectJSONLen("$.orders", 2)
			return nil
		}).
		Run()

	if !cleanedUp || !report.Passed || len(report.Steps) != 3 {
		t.Fatalf("unexpected scenario result: cleanedUp=%v report=%+v", cleanedUp, report)
	}
	reportDir := t.TempDir()
	junitPath := filepath.Join(reportDir, "junit.xml")
	jsonPath := filepath.Join(reportDir, "report.json")
	if err := report.WriteJUnitXML(junitPath); err != nil {
		t.Fatalf("WriteJUnitXML: %v", err)
	}
	if err := report.WriteJSON(jsonPath); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	junitRaw, _ := os.ReadFile(junitPath)
	if !strings.Contains(string(junitRaw), `testsuite name="Order Checkout Journey" tests="3" failures="0"`) {
		t.Fatalf("unexpected JUnit XML:\n%s", string(junitRaw))
	}

	// 9. Concurrent LoadTest over real TCP with p95 SLA & 0% error rate
	loadRes := suite.LoadTest(e2e.LoadConfig{
		Concurrency: 8,
		Requests:    60,
		MaxErrorPct: 0,
		MaxP95:      500 * time.Millisecond,
	}, func(_, _ int) error {
		resp, err := suite.Get("/health").DoErr()
		if err != nil {
			return err
		}
		if resp.Status != http.StatusOK {
			return fmt.Errorf("status %d", resp.Status)
		}
		return nil
	})
	if loadRes.Succeeded != 60 || loadRes.RPS <= 0 {
		t.Fatalf("unexpected LoadTest result: %+v", loadRes)
	}

	// 10. Remote() targets the exact same live BaseURL identically
	remote := e2e.Remote(t, suite.BaseURL())
	remote.Get("/health").Do().ExpectOK().ExpectJSONPath("$.app", "e2e-demo")
}
