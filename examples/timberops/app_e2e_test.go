package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/e2e"
	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/microservice"
	"github.com/nuulabhq/goforest/orm"
)

func TestTimberOpsDistributedAIWorkflowMicroserviceAndMCPE2E(t *testing.T) {
	contractDir := t.TempDir()
	to, err := NewTimberOpsApp(t.Context(),
		fmt.Sprintf("file:to_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		contractDir,
	)
	if err != nil {
		t.Fatalf("NewTimberOpsApp: %v", err)
	}
	defer to.Close(t.Context())

	suite := e2e.Start(t, to.App)

	// 1. Export & Verify Prisma 8-style Data Contract JSON against live SQLite DB
	contractPath := filepath.Join(contractDir, "contract.json")
	contract, err := to.Engine.ExportContractJSON(contractPath, KnowledgeEntry{})
	if err != nil {
		t.Fatalf("ExportContractJSON: %v", err)
	}
	rawContract, _ := os.ReadFile(contractPath)
	parsedContract, err := orm.ParseContractJSON(rawContract)
	if err != nil || parsedContract.Hash != contract.Hash {
		t.Fatalf("ParseContractJSON failed: %v", err)
	}
	rep, err := to.Engine.VerifyContract(t.Context(), parsedContract)
	if err != nil || !rep.Valid {
		t.Fatalf("VerifyContract failed: %+v err=%v", rep, err)
	}

	// 2. Ingest knowledge documents into SQLite (with orm.Vector) + RAG MemoryStore
	suite.Post("/api/v1/knowledge").JSON(map[string]any{
		"tenant_id": "acme",
		"title":     "Forest Deployment Guide",
		"content":   "Deploy Forest binaries using systemd or Docker scratch images with zero runtime dependencies.",
	}).Do().ExpectCreated()

	suite.Post("/api/v1/knowledge").JSON(map[string]any{
		"tenant_id": "acme",
		"title":     "Billing FAQ",
		"content":   "Enterprise plans include SSO OIDC, dedicated read replicas, and priority support.",
	}).Do().ExpectCreated()

	// 3. Execute Durable Multi-Step AI Workflow (TCP Microservice Quota RPC -> RAG -> AI -> Audit Event -> Queue)
	askRes := suite.Post("/api/v1/ask").JSON(map[string]any{
		"tenant_id": "acme",
		"question":  "How do I deploy Forest binaries with Docker?",
	}).Do().ExpectCreated()
	askRes.ExpectJSONPath("$.status", "completed").
		ExpectBodyContains("Forest Deployment Guide").
		ExpectJSONPath("$.remaining_quota", float64(99))

	// Wait for async TCP microservice audit event + background queue worker to settle
	e2e.Eventually(t, 2*time.Second, 20*time.Millisecond, func() error {
		if to.QuotaSvc.AuditCount() < 1 {
			return fmt.Errorf("waiting for TCP audit event")
		}
		if to.QueueDone.Load() < 1 {
			return fmt.Errorf("waiting for queue worker completion")
		}
		return nil
	})

	// 4. Quota exhaustion enforced across live TCP Microservice RPC ("limited" tenant has quota=1)
	suite.Post("/api/v1/ask").JSON(map[string]any{
		"tenant_id": "limited",
		"question":  "First question uses quota",
	}).Do().ExpectCreated().ExpectJSONPath("$.remaining_quota", float64(0))

	suite.Post("/api/v1/ask").JSON(map[string]any{
		"tenant_id": "limited",
		"question":  "Second question exceeds quota",
	}).Do().ExpectStatus(http.StatusTooManyRequests)

	// 5. Real SSE Streaming with Last-Event-ID & structured SSEEvent frames
	sseClient := suite.Clone()
	sse := sseClient.SSE("/api/v1/ask/stream?tenant_id=acme&q=Docker+deploy")
	var sseEvents []string
	for {
		ev, err := sse.NextEvent(2 * time.Second)
		if err != nil {
			break
		}
		sseEvents = append(sseEvents, ev.Event+":"+ev.Data)
		if ev.Event == "done" {
			break
		}
	}
	joinedSSE := strings.Join(sseEvents, "\n")
	if !strings.Contains(joinedSSE, "meta:hits=") || !strings.Contains(joinedSSE, "Forest Deployment Guide") || !strings.Contains(joinedSSE, "done:[DONE]") {
		t.Fatalf("unexpected SSE stream output:\n%s", joinedSSE)
	}

	// 6. Streamable HTTP MCP Server: connect real MCP client & call `search_knowledge` tool!
	mcpClient, err := mcp.Connect(t.Context(), mcp.ServerConfig{
		Name: "timberops",
		URL:  suite.BaseURL() + "/mcp",
	})
	if err != nil {
		t.Fatalf("mcp.Connect: %v", err)
	}
	defer mcpClient.Close()

	tools, err := mcpClient.ListTools(t.Context(), false)
	if err != nil || len(tools) == 0 || tools[0].Name != "search_knowledge" {
		t.Fatalf("unexpected MCP tools: %+v err=%v", tools, err)
	}
	toolRes, err := mcpClient.CallTool(t.Context(), "search_knowledge", map[string]any{
		"tenant_id": "acme",
		"query":     "OIDC enterprise billing",
	})
	if err != nil || toolRes.IsError || !strings.Contains(string(toolRes.JSON()), "Billing FAQ") {
		t.Fatalf("MCP search_knowledge failed: res=%+v err=%v", toolRes, err)
	}

	// 7. Trigger Scheduler task immediately & verify /api/v1/jobs + Observe telemetry
	if err := to.Scheduler.RunNow(t.Context(), "rollup_metrics"); err != nil {
		t.Fatalf("Scheduler.RunNow: %v", err)
	}
	suite.Get("/api/v1/jobs").Do().ExpectOK().ExpectJSONPath("$.rollup_runs", float64(1))
	suite.Get("/api/observe/analytics").Do().ExpectOK().ExpectBodyContains("POST /api/v1/ask")
	suite.Get("/ready").Do().ExpectOK().ExpectJSONPath("$.status", "ready")
}

/* ───────────────────────── Benchmarks: Microservice TCP RPC & AI Workflow Pipeline ───────────────────────── */

func BenchmarkTimberOpsMicroserviceTCPRPC(b *testing.B) {
	svc, err := StartQuotaAuditMicroservice(b.Context(), "127.0.0.1:0")
	if err != nil {
		b.Fatalf("StartQuotaAuditMicroservice: %v", err)
	}
	defer svc.Close(b.Context())
	client := microservice.NewClient(microservice.NewTCPClient(svc.Transport.Addr()))
	defer client.Close()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := microservice.Send[QuotaCheckReq, QuotaCheckRes](b.Context(), client, "quota.check", QuotaCheckReq{
			TenantID: "bench",
			Cost:     0,
		})
		if err != nil {
			b.Fatalf("RPC error: %v", err)
		}
	}
}

func BenchmarkTimberOpsDurableWorkflowRAGAsk(b *testing.B) {
	to, err := NewTimberOpsApp(b.Context(),
		fmt.Sprintf("file:to_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		b.TempDir(),
	)
	if err != nil {
		b.Fatalf("NewTimberOpsApp: %v", err)
	}
	defer to.Close(b.Context())

	// Seed 1 document + give acme huge quota
	to.QuotaSvc.mu.Lock()
	to.QuotaSvc.quotas["acme"] = 1_000_000
	to.QuotaSvc.mu.Unlock()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/knowledge", strings.NewReader(`{
		"tenant_id":"acme","title":"Bench Doc","content":"Forest pure-Go framework handles microservices and AI workflows fast."
	}`))
	req.Header.Set("Content-Type", "application/json")
	to.App.ServeHTTP(rec, req)

	askBody := `{"tenant_id":"acme","question":"How fast is Forest?"}`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/ask", strings.NewReader(askBody))
		r.Header.Set("Content-Type", "application/json")
		to.App.ServeHTTP(w, r)
		if w.Code != http.StatusCreated {
			b.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
	}
}
