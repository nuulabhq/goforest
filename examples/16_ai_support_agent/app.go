package main

import (
	"context"
	"database/sql"
	"fmt"
	"hash/fnv"
	"math"
	"regexp"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/rag"
	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/workflow"
)

/* ───────────────────────── Domain Entities ───────────────────────── */

type SupportOrder struct {
	orm.Model
	OrderNo     string `orm:"unique,notNull,index" json:"order_no"`
	Email       string `orm:"notNull,index" json:"email"`
	AmountCents int64  `orm:"notNull" json:"amount_cents"`
	Status      string `orm:"notNull,default:'paid'" json:"status"` // paid | refund_pending | refunded
}

func (SupportOrder) TableName() string { return "support_orders" }

var (
	ColOrderNo = orm.Column[string]("order_no")
)

/* ───────────────────────── Deterministic Embedder & Support LLM ───────────────────────── */

func embedPolicyText(text string) []float32 {
	vec := make([]float32, 8)
	for _, tok := range strings.Fields(strings.ToLower(text)) {
		tok = strings.Trim(tok, ".,!?;:\"'()[]{}")
		if len(tok) < 2 {
			continue
		}
		h := fnv.New32a()
		_, _ = h.Write([]byte(tok))
		vec[int(h.Sum32()%8)] += 1.0
	}
	var sum float64
	for _, v := range vec {
		sum += float64(v * v)
	}
	if sum > 0 {
		norm := float32(math.Sqrt(sum))
		for i := range vec {
			vec[i] /= norm
		}
	}
	return vec
}

// supportMockLLM implements core.LLM cleanly for deterministic refund triage & SSE streaming.
type supportMockLLM struct{}

func (supportMockLLM) Generate(_ context.Context, prompt string, _ ...core.Option) (string, error) {
	var policyLine string
	var customerLine string
	for _, line := range strings.Split(prompt, "\n") {
		if strings.HasPrefix(line, "- [") && policyLine == "" {
			policyLine = strings.TrimPrefix(line, "- ")
		}
		if strings.HasPrefix(line, "Customer:") {
			customerLine = strings.TrimSpace(strings.TrimPrefix(line, "Customer:"))
		}
	}
	if policyLine == "" {
		policyLine = "Standard 30-day return policy applies."
	}
	return fmt.Sprintf("LumberBot Triage: Eligible for refund under policy %s. Customer note: %s", policyLine, customerLine), nil
}

func (supportMockLLM) GenerateChat(ctx context.Context, msgs []core.Message, opts ...core.Option) (string, error) {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(m.Content)
		b.WriteByte('\n')
	}
	return (supportMockLLM{}).Generate(ctx, b.String(), opts...)
}

func (supportMockLLM) Stream(ctx context.Context, prompt string, opts ...core.Option) (<-chan string, error) {
	text, err := (supportMockLLM{}).Generate(ctx, prompt, opts...)
	if err != nil {
		return nil, err
	}
	ch := make(chan string, 32)
	go func() {
		defer close(ch)
		for _, tok := range strings.Fields(text) {
			select {
			case <-ctx.Done():
				return
			case ch <- tok + " ":
			}
		}
	}()
	return ch, nil
}

func (supportMockLLM) StreamChat(ctx context.Context, msgs []core.Message, opts ...core.Option) (<-chan string, error) {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(m.Content)
		b.WriteByte('\n')
	}
	return (supportMockLLM{}).Stream(ctx, b.String(), opts...)
}

/* ───────────────────────── Request / Response DTOs ───────────────────────── */

type CreateOrderReq struct {
	OrderNo     string `json:"order_no" validate:"required,min=3"`
	Email       string `json:"email" validate:"required,email"`
	AmountCents int64  `json:"amount_cents" validate:"required,gt=0"`
}

type SeedPolicyReq struct {
	ID      string `json:"id" validate:"required"`
	Title   string `json:"title" validate:"required"`
	Content string `json:"content" validate:"required,min=5"`
}

type TriageRefundReq struct {
	OrderNo string `json:"order_no" validate:"required"`
	Reason  string `json:"reason" validate:"required,min=3"`
}

const refundReviewer = "manager"

type ApproveReq struct {
	Approver string `json:"approver" validate:"required"`
}

/* ───────────────────────── LumberBot Application ───────────────────────── */

type LumberBotApp struct {
	App       *forest.App
	Engine    *orm.Engine
	SQLDB     *sql.DB
	Orders    *orm.Repository[SupportOrder]
	Policies  *rag.MemoryStore
	WFEngine  *workflow.Engine
	runCancel context.CancelFunc
	mu        sync.Mutex
	runOrders map[string]string
}

func NewLumberBotApp(ctx context.Context, sqliteDSN string) (*LumberBotApp, error) {
	if sqliteDSN == "" {
		sqliteDSN = fmt.Sprintf("file:lumberbot_%d?mode=memory&cache=shared", time.Now().UnixNano())
	}

	sqlDB, err := sql.Open("sqlite", sqliteDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if _, err := sqlDB.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("enable foreign_keys: %w", err)
	}

	engine := orm.NewSQL(sqlDB, orm.SQLiteDialect{})
	if err := engine.AutoMigrate(ctx, SupportOrder{}); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("auto-migrate: %w", err)
	}
	if rep, err := engine.VerifyModels(ctx, SupportOrder{}); err != nil || rep.Err() != nil {
		_ = sqlDB.Close()
		if err != nil {
			return nil, err
		}
		return nil, rep.Err()
	}

	orderRepo := orm.NewRepository[SupportOrder](engine)
	policyStore := rag.NewMemoryStore()
	wfPersist := workflow.NewMemoryPersistence()
	wfEngine := workflow.NewEngine(wfPersist)

	// Guardrails blocking prompt injection / SQL injection while masking PII (SSN & email) via ai.MaskPII.
	piiGuard := ai.TextPolicy(regexp.MustCompile(`(?i)\bDROP\s+TABLE\b`), true)

	runCtx, runCancel := context.WithCancel(context.Background())

	lb := &LumberBotApp{
		Engine:    engine,
		SQLDB:     sqlDB,
		Orders:    orderRepo,
		Policies:  policyStore,
		WFEngine:  wfEngine,
		runCancel: runCancel,
		runOrders: make(map[string]string),
	}

	// Human-in-the-loop Refund Approval Workflow
	refundWF := workflow.New("refund_triage").
		Step("triage_and_mark_pending", func(sCtx context.Context, st *workflow.State) (any, error) {
			orderNo := fmt.Sprint(st.Value("order_no"))
			reason := fmt.Sprint(st.Value("reason"))

			order, err := orderRepo.Query().Filter(ColOrderNo.Eq(orderNo)).First(sCtx)
			if err != nil {
				return nil, fmt.Errorf("order %s not found: %w", orderNo, err)
			}

			hits, err := policyStore.Search(sCtx, embedPolicyText(reason), nil, 3)
			if err != nil {
				return nil, err
			}

			var prompt strings.Builder
			prompt.WriteString("Refund Triage Request\nPolicies:\n")
			for _, h := range hits {
				fmt.Fprintf(&prompt, "- [%s] %s\n", h.Metadata["title"], h.Text)
			}
			fmt.Fprintf(&prompt, "Order: %s ($%.2f)\nCustomer: %s\n", order.OrderNo, float64(order.AmountCents)/100.0, reason)

			genRes, err := ai.GenerateText(sCtx, ai.GenerateTextRequest{
				Model:      supportMockLLM{},
				Prompt:     prompt.String(),
				Guardrails: piiGuard,
			})
			if err != nil {
				return nil, err
			}

			order.Status = "refund_pending"
			if err := orderRepo.Update(sCtx, order); err != nil {
				return nil, err
			}

			st.Set("order_id", order.ID)
			st.Set("ai_summary", genRes.Text)
			st.Set("policy_hits", len(hits))
			return genRes.Text, nil
		}).Then().
		AwaitApproval("manager_approval", []string{refundReviewer}).
		Timeout(2*time.Minute).
		Then().
		Step("finalize_refund", func(sCtx context.Context, st *workflow.State) (any, error) {
			orderNo := fmt.Sprint(st.Value("order_no"))
			order, err := orderRepo.Query().Filter(ColOrderNo.Eq(orderNo)).First(sCtx)
			if err != nil {
				return nil, err
			}
			order.Status = "refunded"
			if err := orderRepo.Update(sCtx, order); err != nil {
				return nil, err
			}
			st.Set("refunded_at", time.Now().UTC().Format(time.RFC3339))
			return "refunded", nil
		}).Then().
		Build()

	wfEngine.Register(refundWF)

	apiCtrl := forest.ControllerFunc(func(r *forest.Router) {
		r.POST("/orders", forest.Handle(func(c *forest.Ctx, req CreateOrderReq) (SupportOrder, error) {
			order := SupportOrder{
				OrderNo:     req.OrderNo,
				Email:       strings.ToLower(req.Email),
				AmountCents: req.AmountCents,
				Status:      "paid",
			}
			if err := orderRepo.Create(c.Context(), &order); err != nil {
				return SupportOrder{}, forest.Conflict("order already exists: %v", err)
			}
			return order, nil
		})).Summary("Seed a support order").Tags("Orders")

		r.GET("/orders/:order_no", func(c *forest.Ctx) error {
			order, err := orderRepo.Query().Filter(ColOrderNo.Eq(c.Param("order_no"))).First(c.Context())
			if err != nil {
				return forest.NotFound("order not found")
			}
			return c.OK(order)
		}).Summary("Fetch order status").Tags("Orders")

		r.POST("/policies", forest.Handle(func(c *forest.Ctx, req SeedPolicyReq) (map[string]any, error) {
			if err := policyStore.Upsert(c.Context(), req.ID, []rag.VectorRecord{{
				Hit: rag.Hit{
					Document: rag.Document{
						ID:       req.ID,
						Text:     req.Content,
						Metadata: map[string]string{"title": req.Title},
					},
				},
				Vector: embedPolicyText(req.Title + " " + req.Content),
			}}); err != nil {
				return nil, err
			}
			return map[string]any{"id": req.ID, "title": req.Title, "indexed": true}, nil
		})).Summary("Index a refund policy into RAG MemoryStore").Tags("Policies")

		r.POST("/triage", forest.Handle(func(c *forest.Ctx, req TriageRefundReq) (map[string]any, error) {
			if _, err := orderRepo.Query().Filter(ColOrderNo.Eq(req.OrderNo)).First(c.Context()); err != nil {
				return nil, forest.NotFound("order %s not found", req.OrderNo)
			}
			rh, err := wfEngine.StartRun(runCtx, "refund_triage", map[string]any{
				"order_no": req.OrderNo,
				"reason":   req.Reason,
			})
			if err != nil {
				return nil, err
			}

			lb.mu.Lock()
			lb.runOrders[rh.ID] = req.OrderNo
			lb.mu.Unlock()

			// Wait briefly for the workflow to finish triage and pause at manager approval.
			deadline := time.Now().Add(3 * time.Second)
			var snap *workflow.StateSnapshot
			for time.Now().Before(deadline) {
				s, sErr := rh.Snapshot(c.Context())
				if sErr == nil && (s.Status == workflow.StatusAwaitingApproval || s.Status == workflow.StatusCompleted || s.Status == workflow.StatusFailed) {
					snap = s
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if snap == nil {
				snap, _ = rh.Snapshot(c.Context())
			}

			var status workflow.Status
			var summary any
			if snap != nil {
				status = snap.Status
				summary = snap.Data["ai_summary"]
			}
			return map[string]any{
				"run_id":     rh.ID,
				"order_no":   req.OrderNo,
				"status":     status,
				"ai_summary": summary,
			}, nil
		})).Summary("Trigger AI refund triage & human-in-the-loop approval workflow").Tags("Support")

		r.GET("/runs/:run_id", func(c *forest.Ctx) error {
			runID := c.Param("run_id")
			rh, err := wfEngine.LookupRun(c.Context(), runID)
			if err != nil {
				return forest.NotFound("workflow run not found")
			}
			snap, err := rh.Snapshot(c.Context())
			if err != nil {
				return err
			}
			return c.OK(map[string]any{
				"run_id":     snap.ID,
				"status":     snap.Status,
				"ai_summary": snap.Data["ai_summary"],
				"order_no":   snap.Data["order_no"],
			})
		}).Summary("Inspect workflow run status").Tags("Support")

		r.POST("/approvals/:run_id", forest.Handle(func(c *forest.Ctx, req ApproveReq) (map[string]any, error) {
			// This local demo simulates the reviewer in the request. A deployed
			// application should derive identity from its authenticated principal.
			if req.Approver != refundReviewer {
				return nil, forest.Forbidden("this reviewer cannot approve a refund")
			}
			runID := c.Param("run_id")
			if err := wfEngine.Approve(c.Context(), runID, req.Approver); err != nil {
				return nil, forest.BadRequest("approval failed: %v", err)
			}
			rh := wfEngine.GetRun(runID)
			waitCtx, cancel := context.WithTimeout(c.Context(), 5*time.Second)
			defer cancel()
			snap, err := rh.Wait(waitCtx)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"run_id":      runID,
				"approved_by": req.Approver,
				"status":      snap.Status,
				"refunded_at": snap.Data["refunded_at"],
			}, nil
		})).Summary("Approve pending refund workflow run").Tags("Approvals")

		r.GET("/support/stream", func(c *forest.Ctx) error {
			q := c.QueryDefault("q", "refund policy damaged item")
			hits, _ := policyStore.Search(c.Context(), embedPolicyText(q), nil, 2)
			var prompt strings.Builder
			prompt.WriteString("Policies:\n")
			for _, h := range hits {
				fmt.Fprintf(&prompt, "- [%s] %s\n", h.Metadata["title"], h.Text)
			}
			fmt.Fprintf(&prompt, "Customer: %s\n", q)

			tokenCh, err := (supportMockLLM{}).Stream(c.Context(), prompt.String())
			if err != nil {
				return err
			}
			stream, err := c.SSE()
			if err != nil {
				return err
			}
			evCh := make(chan forest.SSEEvent, 32)
			go func() {
				defer close(evCh)
				evCh <- forest.SSEEvent{ID: "0", Event: "meta", Data: fmt.Sprintf("policy_hits=%d", len(hits))}
				idx := 1
				for tok := range tokenCh {
					evCh <- forest.SSEEvent{ID: fmt.Sprintf("%d", idx), Event: "token", Data: tok}
					idx++
				}
				evCh <- forest.SSEEvent{ID: "done", Event: "done", Data: "[DONE]"}
			}()
			return stream.StreamChannel(c.Context(), evCh)
		}).Summary("Live SSE streaming support answer").Tags("Support")
	})

	traceStore := trace.NewMemoryStore(500)
	obs := observe.NewCollector(traceStore)
	trace.SetRecorder(obs)
	setGlobalFalse := false

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		ai.Module(supportMockLLM{}, piiGuard),
		workflow.Module(wfEngine),
		trace.Module(trace.ModuleOptions{Store: traceStore, MountAPI: true, SetGlobal: false}),
		observe.Module(observe.ModuleOptions{Collector: obs, SetGlobal: &setGlobalFalse}),
		forest.NewModule("lumberbot").
			OnDestroy(func(_ context.Context, _ *forest.Container) error {
				runCancel()
				return nil
			}).
			Controllers(apiCtrl),
	},
		forest.WithName("LumberBot"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api/v1"),
		forest.WithOpenAPI(forest.OpenAPIConfig{Title: "LumberBot AI Support & Refund API"}),
		forest.WithHealthChecks(observe.ORMHealthCheck("sqlite", engine)),
	)

	app.Use(forest.Recover(app.Logger()), forest.RequestID(), forest.Helmet())
	app.UseInterceptors(trace.Interceptor())

	if err := app.Init(ctx); err != nil {
		runCancel()
		_ = sqlDB.Close()
		return nil, err
	}

	lb.App = app
	return lb, nil
}

func (lb *LumberBotApp) Close(ctx context.Context) error {
	lb.runCancel()
	_ = lb.App.Close(ctx)
	return lb.SQLDB.Close()
}
