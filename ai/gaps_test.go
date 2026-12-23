package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

func TestAIServiceRegistryResilienceFallbacksAndEmbeddings(t *testing.T) {
	ctx := context.Background()

	flaky := ai.NewFakeModel().
		RespondError(errors.New("transient 503 #1")).
		RespondText("recovered after retry", core.Usage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150})

	alwaysDown := ai.NewFakeModel().
		RespondError(errors.New("primary down"))

	backup := ai.NewFakeModel().
		RespondText("served by backup", core.Usage{InputTokens: 200, OutputTokens: 100, TotalTokens: 300})

	embDefault := ai.NewFakeEmbedder(16)
	embSearch := ai.NewFakeEmbedder(32)

	temp := 0.2
	app := forest.New([]*forest.Module{
		ai.ModuleWithConfig(ai.ModuleConfig{
			DefaultModel: "primary",
			Models: map[string]ai.ModelConfig{
				"primary": {
					Model:      alwaysDown,
					Fallback:   "backup",
					Pricing:    &ai.Pricing{InputPerMillion: 5, OutputPerMillion: 15},
					RetryDelay: time.Millisecond,
				},
				"flaky": {
					Model:      flaky,
					Retries:    2,
					RetryDelay: time.Millisecond,
					Pricing:    &ai.Pricing{InputPerMillion: 2, OutputPerMillion: 8},
				},
				"backup": {
					Model:   backup,
					Pricing: &ai.Pricing{InputPerMillion: 1, OutputPerMillion: 3},
				},
			},
			EmbeddingModels: map[string]core.Embedder{
				"default": embDefault,
				"search":  embSearch,
			},
			Defaults: ai.DefaultsConfig{
				Timeout:         5 * time.Second,
				MaxOutputTokens: 512,
				MaxSteps:        4,
				Temperature:     &temp,
			},
		}),
	})
	if err := app.Init(ctx); err != nil {
		t.Fatalf("app.Init: %v", err)
	}

	svc, err := forest.Resolve[*ai.Service](app.Container())
	if err != nil {
		t.Fatalf("Resolve *ai.Service: %v", err)
	}

	// 1. Primary fails -> automatically falls back to backup + computes cost + cascades options
	res, err := svc.GenerateText(ctx, ai.ServiceGenerateRequest{
		GenerateTextRequest: ai.GenerateTextRequest{Prompt: "hello"},
	})
	if err != nil {
		t.Fatalf("GenerateText fallback failed: %v", err)
	}
	if res.Text != "served by backup" {
		t.Fatalf("expected backup text, got %q", res.Text)
	}
	if res.CostUSD <= 0 {
		t.Fatalf("expected positive CostUSD, got %f", res.CostUSD)
	}
	if last := backup.LastCall(); last == nil || last.Options.MaxTokens != 512 || !last.Options.HasTemperature() {
		t.Fatalf("expected cascading module defaults on backup call, got %+v", last)
	}

	// 2. Named model retries transient error and succeeds on attempt 2
	res2, err := svc.GenerateText(ctx, ai.ServiceGenerateRequest{
		ModelName:           "flaky",
		GenerateTextRequest: ai.GenerateTextRequest{Prompt: "retry me"},
	})
	if err != nil {
		t.Fatalf("GenerateText retry failed: %v", err)
	}
	if res2.Text != "recovered after retry" || flaky.CallCount() != 2 {
		t.Fatalf("expected 2 calls and recovered text, got calls=%d text=%q", flaky.CallCount(), res2.Text)
	}

	// 3. Stats recorded fallbacks and totals
	stats := svc.Stats()
	if stats["primary"].Fallbacks < 1 || stats["primary"].Calls < 1 {
		t.Fatalf("expected primary fallback stats, got %+v", stats["primary"])
	}

	// 4. Named embedding models + deterministic cosine similarity
	e1, err := svc.Embed(ctx, "", "forest framework")
	if err != nil || len(e1.Embedding) != 16 {
		t.Fatalf("default Embed failed: err=%v len=%d", err, len(e1.Embedding))
	}
	e2, err := svc.EmbedMany(ctx, "search", []string{"pine", "pine", "oak"})
	if err != nil || len(e2.Embeddings) != 3 || len(e2.Embeddings[0]) != 32 {
		t.Fatalf("search EmbedMany failed: err=%v", err)
	}
	sim := ai.CosineSimilarity(e2.Embeddings[0], e2.Embeddings[1])
	if math.Abs(sim-1.0) > 1e-5 {
		t.Fatalf("expected cosine similarity 1.0 for identical inputs, got %f", sim)
	}

	// 5. Typed GenerateObjectWithService
	type TicketTriage struct {
		Priority string `json:"priority"`
		Category string `json:"category"`
	}
	backup.RespondJSON(TicketTriage{Priority: "high", Category: "billing"})
	objRes, err := ai.GenerateObjectWithService[TicketTriage](ctx, svc, "backup", ai.GenerateObjectRequest[TicketTriage]{
		Prompt: "Charge failed twice",
	})
	if err != nil || objRes.Object.Priority != "high" || objRes.Object.Category != "billing" {
		t.Fatalf("GenerateObjectWithService failed: err=%v res=%+v", err, objRes)
	}
}

func TestAIPricingAndBudgetEnforcement(t *testing.T) {
	ctx := context.Background()

	p := &ai.Pricing{
		InputPerMillion:       4.0,
		OutputPerMillion:      20.0,
		CachedInputPerMillion: 0.4,
		CacheWritePerMillion:  5.0,
	}
	// 1M total input where 500k cached read + 500k uncached = 0.5*4 + 0.5*0.4 = 2.20
	// + 100k output * 20 = 2.00 + 200k cache write * 5 = 1.00 => total $5.20
	cost := p.Calculate(core.Usage{
		InputTokens:      1_000_000,
		CacheReadTokens:  500_000,
		CacheWriteTokens: 200_000,
		OutputTokens:     100_000,
		TotalTokens:      1_100_000,
	})
	if math.Abs(cost-5.20) > 1e-6 {
		t.Fatalf("expected $5.20, got $%.6f", cost)
	}

	// Hard USD budget exceeded aborts cleanly with ErrBudgetExceeded
	fm := ai.NewFakeModel().
		RespondToolCall("tc_1", "noop", map[string]any{}, core.Usage{InputTokens: 500_000, OutputTokens: 50_000, TotalTokens: 550_000}).
		RespondText("should never reach")
	reg := tools.NewRegistry()
	reg.Register(&tools.Tool{
		Name: "noop",
		Execute: func(_ context.Context, _ string) (string, error) {
			return "ok", nil
		},
	})

	res, err := ai.GenerateText(ctx, ai.GenerateTextRequest{
		Model:   fm,
		Prompt:  "expensive task",
		Tools:   reg,
		Pricing: p,
		Budget:  &ai.Budget{MaxCostUSD: 1.00}, // step 1 costs $3.00 > $1.00
	})
	if !errors.Is(err, ai.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded, got %v", err)
	}
	if res == nil || res.StoppedBy != "budget" || res.CostUSD < 2.9 {
		t.Fatalf("unexpected budget result: %+v", res)
	}
	if fm.CallCount() != 1 {
		t.Fatalf("expected loop to halt after step 1, got %d calls", fm.CallCount())
	}

	// Soft MaxTokens stop condition
	fm2 := ai.NewFakeModel().
		RespondToolCall("tc_1", "noop", map[string]any{}, core.Usage{InputTokens: 600, OutputTokens: 500, TotalTokens: 1100}).
		RespondText("should not run")
	res2, err := ai.GenerateText(ctx, ai.GenerateTextRequest{
		Model:    fm2,
		Prompt:   "loop",
		Tools:    reg,
		StopWhen: []ai.StopCondition{ai.MaxTokens(1000)},
	})
	if err != nil {
		t.Fatalf("unexpected error with soft MaxTokens: %v", err)
	}
	if res2.StoppedBy != "stop_condition" || fm2.CallCount() != 1 {
		t.Fatalf("expected stop_condition after 1 step, got stoppedBy=%q calls=%d", res2.StoppedBy, fm2.CallCount())
	}
}

type refundInput struct {
	OrderID string `json:"order_id" description:"Order ID to refund"`
	Amount  int    `json:"amount" description:"Amount in cents"`
}

func (r refundInput) Validate() error {
	if r.Amount <= 0 {
		return errors.New("amount must be positive")
	}
	return nil
}

type adminUserGuard struct{}

func (adminUserGuard) CanActivate(c *forest.Ctx) (bool, error) {
	u, ok := c.Get("user")
	return ok && u == "admin", nil
}

func TestAgentFunctionGuardsValidationAndInterceptors(t *testing.T) {
	var audited []string
	refundTool := ai.AgentFunction("issue_refund", "Issue a refund",
		func(_ context.Context, in refundInput) (map[string]any, error) {
			return map[string]any{"refunded": in.OrderID, "cents": in.Amount}, nil
		},
		ai.WithToolGuards(adminUserGuard{}),
		ai.WithToolScopes("billing:refund"),
		ai.WithToolInterceptors(func(ctx context.Context, name, _ string, next func(context.Context) (any, error)) (any, error) {
			audited = append(audited, name)
			return next(ctx)
		}),
		ai.ToolDestructive(),
	)

	reg := tools.NewRegistry()
	ai.RegisterAgentTools(reg, refundTool)

	// 1. Missing scope -> ErrToolForbidden
	_, err := reg.Execute(ai.WithUser(context.Background(), "admin"), "issue_refund", `{"order_id":"ord_1","amount":500}`)
	if !errors.Is(err, ai.ErrToolForbidden) {
		t.Fatalf("expected ErrToolForbidden without scope, got %v", err)
	}

	// 2. Has scope, fails Forest Guard (non-admin user) -> ErrToolForbidden
	ctxNonAdmin := ai.WithScopes(ai.WithUser(context.Background(), "guest"), "billing:refund")
	_, err = reg.Execute(ctxNonAdmin, "issue_refund", `{"order_id":"ord_1","amount":500}`)
	if !errors.Is(err, ai.ErrToolForbidden) {
		t.Fatalf("expected ErrToolForbidden for non-admin, got %v", err)
	}

	// 3. Authorized admin + scope, invalid input -> Validate() fails
	ctxAdmin := ai.WithScopes(ai.WithUser(context.Background(), "admin"), "billing:refund")
	_, err = reg.Execute(ctxAdmin, "issue_refund", `{"order_id":"ord_1","amount":-10}`)
	if err == nil || !strings.Contains(err.Error(), "amount must be positive") {
		t.Fatalf("expected validation error, got %v", err)
	}

	// 4. Authorized admin + scope + valid input via ToolLoopAgent -> succeeds & runs interceptor
	fm := ai.NewFakeModel().
		RespondToolCall("call_1", "issue_refund", map[string]any{"order_id": "ord_9", "amount": 1200}).
		RespondText("Refunded $12.00 for ord_9.")
	res, err := ai.GenerateText(ctxAdmin, ai.GenerateTextRequest{
		Model:  fm,
		Prompt: "Refund ord_9",
		Tools:  reg,
	})
	if err != nil {
		t.Fatalf("GenerateText with AgentFunction: %v", err)
	}
	if !strings.Contains(res.Text, "ord_9") || len(audited) != 1 || audited[0] != "issue_refund" {
		t.Fatalf("unexpected result=%q audited=%v", res.Text, audited)
	}
}

func TestUIStreamHTTPAdapter(t *testing.T) {
	fm := ai.NewFakeModel().
		RespondReasoningAndText([]string{"thinking..."}, []string{"Hello ", "Forest!"}, core.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15})

	app := forest.New([]*forest.Module{
		forest.NewModule("chat").Controllers(forest.ControllerFunc(func(r *forest.Router) {
			r.GET("/chat/stream", func(c *forest.Ctx) error {
				stream, err := ai.StreamText(c.Context(), ai.GenerateTextRequest{
					Model:   fm,
					Prompt:  "Say hi",
					Pricing: &ai.Pricing{InputPerMillion: 10, OutputPerMillion: 20},
				})
				if err != nil {
					return err
				}
				return ai.PipeUIStream(c, stream)
			})
		})),
	})
	if err := app.Init(context.Background()); err != nil {
		t.Fatalf("app.Init: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/chat/stream", nil)
	app.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("X-Vercel-AI-UI-Message-Stream"); got != "v1" {
		t.Fatalf("missing UI stream header, got %q", got)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`"type":"start"`,
		`"type":"reasoning-start"`,
		`"type":"reasoning-delta"`,
		`"type":"text-start"`,
		`"delta":"Hello "`,
		`"delta":"Forest!"`,
		`"type":"finish"`,
		`"costUsd"`,
		"data: [DONE]",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected SSE body to contain %q, got:\n%s", want, body)
		}
	}
}

func TestDurableApprovalLedgerAcrossRestarts(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	executed := 0
	makeAgent := func(m core.LLM) *ai.ToolLoopAgent {
		reg := tools.NewRegistry()
		reg.Register(&tools.Tool{
			Name: "wire_transfer",
			Execute: func(_ context.Context, args string) (string, error) {
				executed++
				return `{"status":"sent","args":` + args + `}`, nil
			},
		})
		return ai.NewToolLoopAgent(ai.ToolLoopConfig{
			Model: m,
			Tools: reg,
		}).RequireApproval("wire_transfer")
	}

	// Phase 1: Agent proposes wire transfer -> persisted to FileApprovalStore
	store1, err := ai.NewFileApprovalStore(dir)
	if err != nil {
		t.Fatalf("NewFileApprovalStore: %v", err)
	}
	ledger1 := ai.NewApprovalLedger(store1)
	modelBeforeRestart := ai.NewFakeModel().
		RespondToolCall("call_wire_1", "wire_transfer", map[string]any{"to": "acme", "usd": 5000})

	pausedRes, rec, err := ledger1.RunOrPropose(ctx, makeAgent(modelBeforeRestart), "Send $5000 to acme", ai.ApprovalMeta{
		AgentName:   "treasury",
		RequestedBy: "usr_alice",
		TTL:         time.Hour,
	})
	if err != nil {
		t.Fatalf("RunOrPropose: %v", err)
	}
	if pausedRes.StoppedBy != "approval" || rec == nil || rec.Status != ai.ApprovalPending {
		t.Fatalf("expected pending approval record, got res=%+v rec=%+v", pausedRes, rec)
	}
	if executed != 0 {
		t.Fatalf("gated tool must not execute before human approval")
	}

	// Phase 2: Simulate server restart with brand-new FileApprovalStore + Ledger + Agent
	store2, err := ai.NewFileApprovalStore(dir)
	if err != nil {
		t.Fatalf("NewFileApprovalStore reload: %v", err)
	}
	ledger2 := ai.NewApprovalLedger(store2)

	pending, err := ledger2.Pending(ctx)
	if err != nil || len(pending) != 1 || pending[0].ID != rec.ID {
		t.Fatalf("expected 1 persisted pending record after restart, got err=%v pending=%+v", err, pending)
	}

	modelAfterRestart := ai.NewFakeModel().
		RespondText("Wire transfer of $5000 to acme completed.")
	decided, err := ledger2.Decide(ctx, rec.ID, makeAgent(modelAfterRestart), true, "cfo_bob", "verified invoice")
	if err != nil {
		t.Fatalf("Decide approve: %v", err)
	}
	if decided.Status != ai.ApprovalExecuted || executed != 1 || decided.FinalResult == nil || !strings.Contains(decided.FinalResult.Text, "$5000") {
		t.Fatalf("unexpected decided record: %+v executed=%d", decided, executed)
	}

	// Double-decision must fail with ErrApprovalResolved
	if _, err := ledger2.Decide(ctx, rec.ID, makeAgent(modelAfterRestart), true, "cfo_bob"); !errors.Is(err, ai.ErrApprovalResolved) {
		t.Fatalf("expected ErrApprovalResolved on second decision, got %v", err)
	}

	// Phase 3: Rejection flow on MemoryApprovalStore
	memLedger := ai.NewApprovalLedger(ai.NewMemoryApprovalStore())
	mRej := ai.NewFakeModel().
		RespondToolCall("call_wire_2", "wire_transfer", map[string]any{"to": "unknown", "usd": 99999}).
		RespondText("Understood, transfer was cancelled.")
	agentRej := makeAgent(mRej)
	_, rejRec, err := memLedger.RunOrPropose(ctx, agentRej, "Send $99999")
	if err != nil || rejRec == nil {
		t.Fatalf("RunOrPropose reject test: err=%v rec=%v", err, rejRec)
	}
	decidedRej, err := memLedger.Decide(ctx, rejRec.ID, agentRej, false, "cfo_bob", "suspicious")
	if err != nil {
		t.Fatalf("Decide reject: %v", err)
	}
	if decidedRej.Status != ai.ApprovalRejected || executed != 1 {
		t.Fatalf("expected rejected status and no tool execution, got status=%s executed=%d", decidedRej.Status, executed)
	}

	// Confirm serialized JSON includes audit fields cleanly
	b, err := json.Marshal(decidedRej)
	if err != nil || !strings.Contains(string(b), `"suspicious"`) {
		t.Fatalf("expected decision reason in JSON, got %s", string(b))
	}
}
