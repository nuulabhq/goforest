package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/e2e"
)

func TestLumberBotAISupportAndRefundApprovalE2E(t *testing.T) {
	lb, err := NewLumberBotApp(t.Context(), fmt.Sprintf("file:lb_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("NewLumberBotApp: %v", err)
	}
	defer lb.Close(t.Context())

	suite := e2e.Start(t, lb.App)

	// 1. Seed order & refund policy into SQLite + RAG MemoryStore
	suite.Post("/api/v1/orders").JSON(map[string]any{
		"order_no":     "ORD-2026-001",
		"email":        "customer@forest.dev",
		"amount_cents": 12900,
	}).Do().ExpectCreated().ExpectJSONPath("$.status", "paid")

	suite.Post("/api/v1/policies").JSON(map[string]any{
		"id":      "pol-damaged-30d",
		"title":   "Damaged Goods 30-Day Refund Policy",
		"content": "Damaged or defective lumber orders qualify for a full refund within 30 days pending manager approval.",
	}).Do().ExpectCreated().ExpectJSONPath("$.indexed", true)

	// 2. Trigger AI triage & refund workflow (include SSN to verify ai.Guardrails PII masking!)
	triageRes := suite.Post("/api/v1/triage").JSON(map[string]any{
		"order_no": "ORD-2026-001",
		"reason":   "My lumber arrived damaged within 30 days, my SSN is 123-45-6789 please refund",
	}).Do().ExpectCreated()

	triageRes.ExpectJSONPath("$.status", "awaiting_approval").
		ExpectBodyContains("Damaged Goods 30-Day Refund Policy").
		ExpectBodyContains("[SSN]")
	if strings.Contains(string(triageRes.Body), "123-45-6789") {
		t.Fatalf("ai.Guardrails failed to mask SSN in AI triage output: %s", string(triageRes.Body))
	}

	var triageOut map[string]any
	triageRes.DecodeJSON(&triageOut)
	runID, _ := triageOut["run_id"].(string)
	if runID == "" {
		t.Fatalf("expected non-empty run_id, got %+v", triageOut)
	}

	// 3. Verify order is currently refund_pending in SQLite & run is awaiting_approval
	suite.Get("/api/v1/orders/ORD-2026-001").Do().ExpectOK().ExpectJSONPath("$.status", "refund_pending")
	suite.Get("/api/v1/runs/"+runID).Do().ExpectOK().ExpectJSONPath("$.status", "awaiting_approval")

	// A reviewer outside the approval list must leave the run pending.
	suite.Post("/api/v1/approvals/" + runID).JSON(map[string]any{
		"approver": "guest",
	}).Do().ExpectStatus(http.StatusForbidden)
	suite.Get("/api/v1/orders/ORD-2026-001").Do().ExpectOK().ExpectJSONPath("$.status", "refund_pending")
	suite.Get("/api/v1/runs/"+runID).Do().ExpectOK().ExpectJSONPath("$.status", "awaiting_approval")

	// 4. Manager approves the refund via POST /api/v1/approvals/:run_id
	suite.Post("/api/v1/approvals/"+runID).JSON(map[string]any{
		"approver": "manager",
	}).Do().ExpectCreated().
		ExpectJSONPath("$.status", "completed").
		ExpectJSONPath("$.approved_by", "manager")

	// 5. Verify order is now refunded in SQLite!
	suite.Get("/api/v1/orders/ORD-2026-001").Do().ExpectOK().ExpectJSONPath("$.status", "refunded")

	// 6. Verify live SSE streaming support answer
	sse := suite.Clone().SSE("/api/v1/support/stream?q=damaged+lumber+refund")
	defer sse.Close()
	var frames []string
	for {
		ev, err := sse.NextEvent(3 * time.Second)
		if err != nil {
			break
		}
		frames = append(frames, ev.Event+":"+ev.Data)
		if ev.Event == "done" {
			break
		}
	}
	joined := strings.Join(frames, " ")
	if !strings.Contains(joined, "meta:policy_hits=1") || !strings.Contains(joined, "Damaged") || !strings.Contains(joined, "done:[DONE]") {
		t.Fatalf("unexpected SSE stream output: %s", joined)
	}

	// 7. Verify Observe APM analytics + readiness
	suite.Get("/api/observe/analytics").Do().ExpectOK().ExpectBodyContains("POST /api/v1/triage")
	suite.Get("/ready").Do().ExpectOK().ExpectJSONPath("$.status", "ready")
}

func BenchmarkLumberBotOrderLookupAndSSE(b *testing.B) {
	lb, err := NewLumberBotApp(b.Context(), fmt.Sprintf("file:lb_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()))
	if err != nil {
		b.Fatalf("NewLumberBotApp: %v", err)
	}
	defer lb.Close(b.Context())

	seedRec := httptest.NewRecorder()
	seedReq := httptest.NewRequest(http.MethodPost, "/api/v1/orders", strings.NewReader(`{"order_no":"ORD-BENCH-1","email":"bench@forest.dev","amount_cents":5000}`))
	seedReq.Header.Set("Content-Type", "application/json")
	lb.App.ServeHTTP(seedRec, seedReq)
	if seedRec.Code != http.StatusCreated {
		b.Fatalf("seed order status %d: %s", seedRec.Code, seedRec.Body.String())
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/orders/ORD-BENCH-1", nil)
		lb.App.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			b.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			b.Fatalf("json: %v", err)
		}
	}
}
