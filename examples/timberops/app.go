package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/metrics"
	"github.com/nuulabhq/goforest/microservice"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/queue"
	"github.com/nuulabhq/goforest/rag"
	"github.com/nuulabhq/goforest/schedule"
	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/workflow"
)

/* ───────────────────────── Entities & Microservice Contracts ───────────────────────── */

type KnowledgeEntry struct {
	orm.Model
	TenantID  string     `orm:"notNull,index" json:"tenant_id"`
	Title     string     `orm:"notNull" json:"title"`
	Content   string     `orm:"notNull" json:"content"`
	Embedding orm.Vector `orm:"vector:8" json:"embedding"`
}

func (KnowledgeEntry) TableName() string { return "knowledge_entries" }

type QuotaCheckReq struct {
	TenantID string `json:"tenant_id"`
	Cost     int    `json:"cost"`
}

type QuotaCheckRes struct {
	Allowed   bool `json:"allowed"`
	Remaining int  `json:"remaining"`
}

type AuditEvent struct {
	TenantID string `json:"tenant_id"`
	Action   string `json:"action"`
	Question string `json:"question"`
	Hits     int    `json:"hits"`
}

/* ───────────────────────── Deterministic Local Embedder & Grounded LLM ───────────────────────── */

// localEmbedder turns text into a deterministic normalized 8-dim vector using word hashing
// so RAG cosine search works offline with zero API keys while matching real overlapping terms.
func embedText(text string) []float32 {
	vec := make([]float32, 8)
	for _, tok := range strings.Fields(strings.ToLower(text)) {
		tok = strings.Trim(tok, ".,!?;:\"'()[]{}")
		if len(tok) < 2 {
			continue
		}
		h := fnv.New32a()
		_, _ = h.Write([]byte(tok))
		idx := int(h.Sum32() % 8)
		vec[idx] += 1.0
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

// groundedMockLLM implements core.LLM cleanly for deterministic, zero-network AI workflow execution.
type groundedMockLLM struct{}

func (groundedMockLLM) Generate(_ context.Context, prompt string, _ ...core.Option) (string, error) {
	answer := "Based on Forest Knowledge Base: "
	for _, line := range strings.Split(prompt, "\n") {
		if strings.HasPrefix(line, "- [") {
			answer += strings.TrimPrefix(line, "- ")
			break
		}
	}
	if answer == "Based on Forest Knowledge Base: " {
		answer += "No matching documents found."
	}
	return answer, nil
}

func (groundedMockLLM) GenerateChat(ctx context.Context, msgs []core.Message, opts ...core.Option) (string, error) {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(m.Content)
		b.WriteByte('\n')
	}
	return (groundedMockLLM{}).Generate(ctx, b.String(), opts...)
}

func (groundedMockLLM) Stream(ctx context.Context, prompt string, opts ...core.Option) (<-chan string, error) {
	res, err := (groundedMockLLM{}).Generate(ctx, prompt, opts...)
	if err != nil {
		return nil, err
	}
	ch := make(chan string, 16)
	go func() {
		defer close(ch)
		for _, word := range strings.Fields(res) {
			select {
			case <-ctx.Done():
				return
			case ch <- word + " ":
			}
		}
	}()
	return ch, nil
}

func (groundedMockLLM) StreamChat(ctx context.Context, msgs []core.Message, opts ...core.Option) (<-chan string, error) {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(m.Content)
		b.WriteByte('\n')
	}
	return (groundedMockLLM{}).Stream(ctx, b.String(), opts...)
}

/* ───────────────────────── Standalone Quota & Audit TCP Microservice ───────────────────────── */

type QuotaAuditService struct {
	Server    *microservice.Server
	Transport *microservice.TCPServerTransport

	mu          sync.Mutex
	quotas      map[string]int
	auditEvents []AuditEvent
}

func StartQuotaAuditMicroservice(ctx context.Context, addr string) (*QuotaAuditService, error) {
	tr := microservice.NewTCPServer(addr)
	srv := microservice.NewServer(tr)
	svc := &QuotaAuditService{
		Server:    srv,
		Transport: tr,
		quotas: map[string]int{
			"acme":    100,
			"limited": 1,
		},
	}

	microservice.Handle(srv, "quota.check", func(_ *microservice.MessageContext, req QuotaCheckReq) (QuotaCheckRes, error) {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		rem, ok := svc.quotas[req.TenantID]
		if !ok {
			rem = 10
		}
		cost := req.Cost
		if cost <= 0 {
			cost = 1
		}
		if rem < cost {
			return QuotaCheckRes{Allowed: false, Remaining: rem}, nil
		}
		rem -= cost
		svc.quotas[req.TenantID] = rem
		return QuotaCheckRes{Allowed: true, Remaining: rem}, nil
	})

	microservice.OnEvent(srv, "audit.*", func(_ *microservice.MessageContext, evt AuditEvent) error {
		svc.mu.Lock()
		svc.auditEvents = append(svc.auditEvents, evt)
		svc.mu.Unlock()
		return nil
	})

	if err := srv.Start(ctx); err != nil {
		return nil, err
	}
	return svc, nil
}

func (s *QuotaAuditService) AuditCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.auditEvents)
}

func (s *QuotaAuditService) Close(ctx context.Context) error {
	return s.Server.Close(ctx)
}

/* ───────────────────────── Main TimberOps Gateway / AI / Workflow / MCP App ───────────────────────── */

type TimberOpsApp struct {
	App         *forest.App
	Engine      *orm.Engine
	SQLDB       *sql.DB
	QuotaSvc    *QuotaAuditService
	MSClient    *microservice.Client
	Queue       queue.Queue
	Scheduler   *schedule.Scheduler
	RollupRuns  *atomic.Int64
	QueueDone   *atomic.Int64
	ContractDir string
}

type IngestDocReq struct {
	TenantID string `json:"tenant_id" validate:"required"`
	Title    string `json:"title" validate:"required,min=2"`
	Content  string `json:"content" validate:"required,min=5"`
}

type AskReq struct {
	TenantID string `json:"tenant_id" validate:"required"`
	Question string `json:"question" validate:"required,min=3"`
}

func NewTimberOpsApp(ctx context.Context, sqliteDSN, contractDir string) (*TimberOpsApp, error) {
	if sqliteDSN == "" {
		sqliteDSN = fmt.Sprintf("file:timberops_%d?mode=memory&cache=shared", time.Now().UnixNano())
	}

	// 1. Start live multiplexed TCP Quota & Audit Microservice
	quotaSvc, err := StartQuotaAuditMicroservice(ctx, "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("start quota microservice: %w", err)
	}
	msClient := microservice.NewClient(microservice.NewTCPClient(quotaSvc.Transport.Addr()))

	// 2. Real SQLite ORM + AutoMigrate + Live VerifyModels
	sqlDB, err := sql.Open("sqlite", sqliteDSN)
	if err != nil {
		_ = quotaSvc.Close(ctx)
		return nil, err
	}
	sqlDB.SetMaxOpenConns(1)
	engine := orm.NewSQL(sqlDB, orm.SQLiteDialect{})
	if err := engine.AutoMigrate(ctx, KnowledgeEntry{}); err != nil {
		_ = sqlDB.Close()
		_ = quotaSvc.Close(ctx)
		return nil, err
	}
	if rep, err := engine.VerifyModels(ctx, KnowledgeEntry{}); err != nil || rep.Err() != nil {
		_ = sqlDB.Close()
		_ = quotaSvc.Close(ctx)
		if err != nil {
			return nil, err
		}
		return nil, rep.Err()
	}

	kbRepo := orm.NewRepository[KnowledgeEntry](engine)
	vecStore := rag.NewMemoryStore()
	memQueue := queue.NewMemoryQueue(queue.DefaultConfig())
	wfEngine := workflow.NewEngine(nil)
	sched := schedule.New()
	var rollupRuns atomic.Int64
	var queueDone atomic.Int64

	// Register scheduled interval rollup task
	_ = sched.Every("rollup_metrics", time.Hour, func(_ context.Context) error {
		rollupRuns.Add(1)
		return nil
	}, schedule.WithoutOverlapping())

	// Register Durable Multi-Step AI RAG Workflow!
	askWorkflow := workflow.New("rag_ask_pipeline").
		Step("check_quota", func(sCtx context.Context, st *workflow.State) (any, error) {
			rawTID, _ := st.Get("tenant_id")
			tid := fmt.Sprint(rawTID)
			res, err := microservice.Send[QuotaCheckReq, QuotaCheckRes](sCtx, msClient, "quota.check", QuotaCheckReq{
				TenantID: tid,
				Cost:     1,
			})
			if err != nil {
				return nil, err
			}
			if !res.Allowed {
				return nil, forest.NewHTTPError(http.StatusTooManyRequests, "QUOTA_EXCEEDED", "AI quota exhausted for tenant "+tid)
			}
			st.Set("remaining_quota", res.Remaining)
			return res, nil
		}).Then().
		Step("retrieve_rag", func(sCtx context.Context, st *workflow.State) (any, error) {
			rawTID, _ := st.Get("tenant_id")
			rawQ, _ := st.Get("question")
			tid := fmt.Sprint(rawTID)
			q := fmt.Sprint(rawQ)
			hits, err := vecStore.Search(sCtx, embedText(q), map[string]string{"tenant_id": tid}, 3)
			if err != nil {
				return nil, err
			}
			st.Set("hits", hits)
			return len(hits), nil
		}).Then().
		Step("generate_answer", func(sCtx context.Context, st *workflow.State) (any, error) {
			rawQ, _ := st.Get("question")
			q := fmt.Sprint(rawQ)
			rawHits, _ := st.Get("hits")
			hits, _ := rawHits.([]rag.Hit)
			var ctxBuf strings.Builder
			ctxBuf.WriteString("Question: " + q + "\nContext:\n")
			for _, h := range hits {
				fmt.Fprintf(&ctxBuf, "- [%s] %s\n", h.Metadata["title"], h.Text)
			}
			res, err := ai.GenerateText(sCtx, ai.GenerateTextRequest{
				Model:  groundedMockLLM{},
				Prompt: ctxBuf.String(),
			})
			if err != nil {
				return nil, err
			}
			st.Set("answer", res.Text)
			return res.Text, nil
		}).Then().
		Step("emit_audit_and_enqueue", func(sCtx context.Context, st *workflow.State) (any, error) {
			rawTID, _ := st.Get("tenant_id")
			rawQ, _ := st.Get("question")
			tid := fmt.Sprint(rawTID)
			q := fmt.Sprint(rawQ)
			rawHits, _ := st.Get("hits")
			hits, _ := rawHits.([]rag.Hit)
			_ = msClient.Emit(sCtx, "audit.ai_query", AuditEvent{
				TenantID: tid,
				Action:   "ask",
				Question: q,
				Hits:     len(hits),
			})
			payload, _ := json.Marshal(map[string]any{"tenant_id": tid, "question": q})
			_ = memQueue.Enqueue(sCtx, &queue.Job{Type: "analytics.record", Payload: payload})
			return "recorded", nil
		}).Then().
		Build()
	wfEngine.Register(askWorkflow)

	// Start a real background queue worker consuming analytics.record jobs
	workerCtx, workerCancel := context.WithCancel(ctx)
	go func() {
		for {
			job, err := memQueue.Dequeue(workerCtx, 50*time.Millisecond)
			if err != nil {
				if workerCtx.Err() != nil {
					return
				}
				continue
			}
			if job != nil {
				queueDone.Add(1)
			}
		}
	}()

	// Streamable HTTP MCP Server exposing typed knowledge search tool
	mcpSrv := mcp.NewServer("timberops-mcp", "1.0.0", &mcp.ServerOptions{
		Instructions: "Search the TimberOps multi-tenant knowledge base.",
	})
	type mcpSearchIn struct {
		TenantID string `json:"tenant_id" jsonschema:"Tenant identifier"`
		Query    string `json:"query" jsonschema:"Search query text"`
	}
	type mcpSearchOut struct {
		Count int      `json:"count"`
		Titles []string `json:"titles"`
	}
	mcp.AddTool(mcpSrv, "search_knowledge", "Search indexed knowledge base entries via vector similarity",
		func(tCtx context.Context, in mcpSearchIn) (mcpSearchOut, error) {
			hits, err := vecStore.Search(tCtx, embedText(in.Query), map[string]string{"tenant_id": in.TenantID}, 5)
			if err != nil {
				return mcpSearchOut{}, err
			}
			titles := make([]string, 0, len(hits))
			for _, h := range hits {
				titles = append(titles, h.Metadata["title"])
			}
			return mcpSearchOut{Count: len(titles), Titles: titles}, nil
		},
	)

	// API Controller
	apiCtrl := forest.ControllerFunc(func(r *forest.Router) {
		r.POST("/knowledge", forest.Handle(func(c *forest.Ctx, req IngestDocReq) (KnowledgeEntry, error) {
			vec := embedText(req.Title + " " + req.Content)
			entry := KnowledgeEntry{
				TenantID:  req.TenantID,
				Title:     req.Title,
				Content:   req.Content,
				Embedding: orm.Vector(vec),
			}
			if err := kbRepo.Create(c.Context(), &entry); err != nil {
				return KnowledgeEntry{}, err
			}
			docID := fmt.Sprintf("doc_%d", entry.ID)
			if err := vecStore.Upsert(c.Context(), docID, []rag.VectorRecord{{
				Hit: rag.Hit{
					Document: rag.Document{
						ID:       docID,
						Text:     req.Content,
						Metadata: map[string]string{"tenant_id": req.TenantID, "title": req.Title},
					},
				},
				Vector: vec,
			}}); err != nil {
				return KnowledgeEntry{}, err
			}
			return entry, nil
		})).Summary("Ingest knowledge document into SQLite + RAG VectorStore").Tags("Knowledge")

		r.POST("/ask", forest.Handle(func(c *forest.Ctx, req AskReq) (map[string]any, error) {
			st, err := wfEngine.Execute(c.Context(), askWorkflow, map[string]any{
				"tenant_id": req.TenantID,
				"question":  req.Question,
			})
			if err != nil {
				return nil, err
			}
			ans, _ := st.Get("answer")
			rem, _ := st.Get("remaining_quota")
			return map[string]any{
				"run_id":          st.ID,
				"status":          st.Status,
				"answer":          ans,
				"remaining_quota": rem,
			}, nil
		})).Summary("Execute durable RAG + Microservice RPC workflow").Tags("AI")

		r.GET("/ask/stream", func(c *forest.Ctx) error {
			tid := c.QueryDefault("tenant_id", "acme")
			q := c.QueryDefault("q", "forest")
			lastID := c.LastEventID()

			hits, _ := vecStore.Search(c.Context(), embedText(q), map[string]string{"tenant_id": tid}, 2)
			stream, err := c.SSE()
			if err != nil {
				return err
			}
			ch := make(chan forest.SSEEvent, 8)
			go func() {
				defer close(ch)
				ch <- forest.SSEEvent{ID: "1", Event: "meta", Data: fmt.Sprintf("hits=%d last=%s", len(hits), lastID), Retry: 2 * time.Second}
				for i, h := range hits {
					ch <- forest.SSEEvent{ID: fmt.Sprintf("%d", i+2), Event: "chunk", Data: h.Metadata["title"] + ": " + h.Text}
				}
				ch <- forest.SSEEvent{ID: "done", Event: "done", Data: "[DONE]"}
			}()
			return stream.StreamChannel(c.Context(), ch)
		}).Summary("Stream grounded RAG answer via SSE").Tags("AI")

		r.GET("/jobs", func(c *forest.Ctx) error {
			return c.OK(map[string]any{
				"scheduled":   sched.List(),
				"rollup_runs": rollupRuns.Load(),
				"queue_done":  queueDone.Load(),
			})
		}).Summary("Inspect scheduled and background queue stats").Tags("Ops")
	})

	reg := metrics.NewMetrics()
	traceStore := trace.NewMemoryStore(500)
	obs := observe.NewCollector(traceStore)
	trace.SetRecorder(obs)
	setGlobalFalse := false

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		queue.Module(memQueue),
		workflow.Module(wfEngine),
		schedule.Module(func(s *schedule.Scheduler) error {
			sched = s
			return s.Every("rollup_metrics", time.Hour, func(_ context.Context) error {
				rollupRuns.Add(1)
				return nil
			}, schedule.WithoutOverlapping())
		}),
		mcp.Module(mcpSrv, "/mcp"),
		trace.Module(trace.ModuleOptions{Store: traceStore, MountAPI: true, SetGlobal: false}),
		metrics.Module(reg),
		observe.Module(observe.ModuleOptions{Collector: obs, SetGlobal: &setGlobalFalse}),
		forest.NewModule("timberops").
			OnDestroy(func(_ context.Context, _ *forest.Container) error {
				workerCancel()
				return nil
			}).
			Controllers(apiCtrl),
	},
		forest.WithName("TimberOps"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api/v1"),
		forest.WithOpenAPI(forest.OpenAPIConfig{Title: "TimberOps AI & Workflow API"}),
		forest.WithHealthChecks(observe.ORMHealthCheck("sqlite", engine)),
	)

	app.Use(forest.Recover(app.Logger()), forest.RequestID(), forest.Helmet())
	app.UseInterceptors(trace.Interceptor(), metrics.Interceptor(reg))

	if err := app.Init(ctx); err != nil {
		workerCancel()
		_ = sqlDB.Close()
		_ = quotaSvc.Close(ctx)
		return nil, err
	}
	sched = forest.MustResolve[*schedule.Scheduler](app.Container())

	return &TimberOpsApp{
		App:         app,
		Engine:      engine,
		SQLDB:       sqlDB,
		QuotaSvc:    quotaSvc,
		MSClient:    msClient,
		Queue:       memQueue,
		Scheduler:   sched,
		RollupRuns:  &rollupRuns,
		QueueDone:   &queueDone,
		ContractDir: contractDir,
	}, nil
}

func (to *TimberOpsApp) Close(ctx context.Context) error {
	_ = to.App.Close(ctx)
	_ = to.MSClient.Close()
	_ = to.QuotaSvc.Close(ctx)
	return to.SQLDB.Close()
}
