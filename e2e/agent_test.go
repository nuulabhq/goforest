package e2e_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/e2e"
)

/* ───────────────────────── Deterministic Mock core.LLM ───────────────────────── */

type mockLLM struct {
	calls atomic.Int32
	fn    func(prompt string) string
}

func (m *mockLLM) Generate(_ context.Context, prompt string, _ ...core.Option) (string, error) {
	m.calls.Add(1)
	return m.fn(prompt), nil
}

func (m *mockLLM) GenerateChat(_ context.Context, _ []core.Message, _ ...core.Option) (string, error) {
	return "", nil
}

func (m *mockLLM) Stream(_ context.Context, _ string, _ ...core.Option) (<-chan string, error) {
	ch := make(chan string)
	close(ch)
	return ch, nil
}

func (m *mockLLM) StreamChat(_ context.Context, _ []core.Message, _ ...core.Option) (<-chan string, error) {
	ch := make(chan string)
	close(ch)
	return ch, nil
}

/* ───────────────────────── Tests ───────────────────────── */

func TestAgentHybridActReplayCacheStrictModeSelfHealAndAssert(t *testing.T) {
	var mu sync.Mutex
	items := map[string]string{}
	useV2 := false

	mod := forest.NewModule("items").Controllers(&itemsCtrl{
		mu:    &mu,
		items: items,
		useV2: &useV2,
	})
	app := forest.New([]*forest.Module{mod},
		forest.WithName("agent-e2e"),
		forest.WithOpenAPI(forest.OpenAPIConfig{Title: "Agent E2E API"}),
	)
	suite := e2e.Start(t, app)

	// Verify HTML docs page with ExpectTitle
	suite.Get("/docs").Do().ExpectOK().ExpectTitle("Agent E2E API")

	cacheDir := t.TempDir()
	goal := "create a flannel item and verify it can be fetched by id"

	llm := &mockLLM{
		fn: func(prompt string) string {
			// Semantic Assert judge
			if strings.Contains(prompt, "strict QA verification judge") {
				if strings.Contains(prompt, "Blue Denim") && !strings.Contains(prompt, `"name":"Blue Denim"`) {
					return `{"passed": false, "reasoning": "Expected Blue Denim in body, found Red Flannel"}`
				}
				return `{"passed": true, "reasoning": "Item name matches Red Flannel"}`
			}
			// Self-heal planner sees prior 404 failure on /v1/items and switches to /v2/items!
			if strings.Contains(prompt, "PREVIOUS CACHED REPLAY FAILED") {
				return `{
					"actions": [
						{"kind":"http","method":"POST","path":"/v2/items","body":{"name":"Red Flannel"},"expected_status":201,"capture":{"item_id":"$.id"}},
						{"kind":"http","method":"GET","path":"/v2/items/{{item_id}}","expected_status":200}
					]
				}`
			}
			// Initial planner uses /v1/items and chains {{item_id}}
			return `{
				"actions": [
					{"kind":"http","method":"POST","path":"/v1/items","body":{"name":"Red Flannel"},"expected_status":201,"capture":{"item_id":"$.id"}},
					{"kind":"http","method":"GET","path":"/v1/items/{{item_id}}","expected_status":200}
				]
			}`
		},
	}

	ctx := context.Background()
	agent := suite.Agent(llm, e2e.AgentConfig{CacheDir: cacheDir})

	// 1. First Act() invokes LLM once, runs real HTTP actions with {{item_id}} chaining, and records cache
	res1 := agent.Act(ctx, goal)
	if res1.FromCache || res1.SelfHealed || llm.calls.Load() != 1 {
		t.Fatalf("expected 1 fresh LLM call, got fromCache=%v selfHealed=%v calls=%d", res1.FromCache, res1.SelfHealed, llm.calls.Load())
	}
	res1.LastResponse.ExpectOK().ExpectJSONPath("$.name", "Red Flannel")

	// 2. Hybrid mix: semantic AI Assert on the deterministic LastResponse!
	agent.Assert(ctx, "the response returns an item named Red Flannel", res1.LastResponse)
	if passed, _, err := agent.AssertErr(ctx, "the item is named Blue Denim", res1.LastResponse); err != nil || passed {
		t.Fatalf("expected semantic AssertErr to fail cleanly on mismatch, got passed=%v err=%v", passed, err)
	}

	// 3. Second Act() in StrictCache CI mode (with nil LLM!) replays deterministically with ZERO LLM calls!
	ciAgent := suite.Agent(nil, e2e.AgentConfig{CacheDir: cacheDir, StrictCache: true})
	res2 := ciAgent.Act(ctx, goal)
	if !res2.FromCache {
		t.Fatalf("expected StrictCache CI replay hit")
	}
	res2.LastResponse.ExpectOK().ExpectJSONPath("$.name", "Red Flannel")

	// 4. StrictCache fails fast on uncached goal (never burns tokens silently in CI)
	if _, err := ciAgent.ActErr(ctx, "brand new uncached goal"); err == nil || !strings.Contains(err.Error(), "strict cache miss") {
		t.Fatalf("expected strict cache miss error, got %v", err)
	}

	// 5. Simulate API breaking change: /v1/items deprecated -> /v2/items!
	mu.Lock()
	useV2 = true
	mu.Unlock()

	// With SelfHeal enabled, agent detects replay failure, re-plans against /v2/items, passes, and updates cache!
	healAgent := suite.Agent(llm, e2e.AgentConfig{CacheDir: cacheDir, SelfHeal: true})
	resHealed := healAgent.Act(ctx, goal)
	if !resHealed.SelfHealed || resHealed.FromCache {
		t.Fatalf("expected SelfHealed=true, got %+v", resHealed)
	}
	resHealed.LastResponse.ExpectOK().ExpectJSONPath("$.name", "Red Flannel")

	// Subsequent CI StrictCache run now passes on the healed /v2/items cache with ZERO LLM calls!
	res3 := ciAgent.Act(ctx, goal)
	if !res3.FromCache {
		t.Fatalf("expected healed cache replay hit")
	}

	// 6. Export cached recording as pure deterministic Go E2E test code
	rec, ok, err := agent.Cache().Load(goal)
	if err != nil || !ok {
		t.Fatalf("Cache.Load: ok=%v err=%v", ok, err)
	}
	goCode := e2e.ExportGoTest("TestFlannelItemFlow", rec)
	if !strings.Contains(goCode, "func TestFlannelItemFlow") || !strings.Contains(goCode, `"/v2/items"`) {
		t.Fatalf("unexpected exported Go test code:\n%s", goCode)
	}

	// 7. Exploratory QA mode returns visited routes & generated tests
	exploreRep, err := agent.Explore(ctx, "verify items API")
	if err != nil || exploreRep.RoutesVisited < 1 || !strings.Contains(exploreRep.GeneratedTests, "func TestExploredFlow") {
		t.Fatalf("unexpected Explore report: %+v err=%v", exploreRep, err)
	}

	// 8. Agent-first E2E MCP server mounts cleanly over HTTP
	mcpSrv := e2e.NewMCPServer(suite, cacheDir)
	if mcpSrv == nil || mcpSrv.Handler(nil) == nil {
		t.Fatalf("expected valid MCP server from e2e.NewMCPServer")
	}
}

type itemsCtrl struct {
	mu    *sync.Mutex
	items map[string]string
	useV2 *bool
}

type createItemDTO struct {
	Name string `json:"name" validate:"required"`
}

func (c *itemsCtrl) Routes(r *forest.Router) {
	create := forest.Handle(func(ctx *forest.Ctx, req createItemDTO) (map[string]string, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if strings.HasPrefix(ctx.Path(), "/v1/") && *c.useV2 {
			return nil, forest.NotFound("v1 moved to v2")
		}
		id := "itm_1"
		c.items[id] = req.Name
		return map[string]string{"id": id, "name": req.Name}, nil
	})
	get := func(ctx *forest.Ctx) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		if strings.HasPrefix(ctx.Path(), "/v1/") && *c.useV2 {
			return forest.NotFound("v1 moved to v2")
		}
		id := ctx.Param("id")
		name, ok := c.items[id]
		if !ok {
			return forest.NotFound("item not found")
		}
		return ctx.OK(map[string]string{"id": id, "name": name})
	}

	r.POST("/v1/items", create)
	r.GET("/v1/items/:id", get)
	r.POST("/v2/items", create)
	r.GET("/v2/items/:id", get)
}
