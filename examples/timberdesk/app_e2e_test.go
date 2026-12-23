package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
	"github.com/nuulabhq/goforest/webhook"
)

func mustReadWSReply(t *testing.T, ws *e2e.WSClient) forest.WSReply {
	t.Helper()
	txt, err := ws.ReadText(3 * time.Second)
	if err != nil {
		t.Fatalf("ws ReadText: %v", err)
	}
	var rep forest.WSReply
	if err := json.Unmarshal([]byte(txt), &rep); err != nil {
		t.Fatalf("unmarshal WSReply %q: %v", txt, err)
	}
	return rep
}

func jsonString(t *testing.T, resp *e2e.Response, path string) string {
	t.Helper()
	var root any
	resp.DecodeJSON(&root)
	v, ok := e2e.EvalJSONPath(root, path)
	if !ok || v == nil {
		t.Fatalf("JSONPath %q not found in %s", path, string(resp.Body))
	}
	if f, ok := v.(float64); ok {
		return fmt.Sprintf("%.0f", f)
	}
	return fmt.Sprint(v)
}

func TestTimberDeskFullRealWorldE2E(t *testing.T) {
	td, err := NewTimberDeskApp(t.Context(), AppConfig{
		SQLiteDSN:  fmt.Sprintf("file:td_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		StorageDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewTimberDeskApp: %v", err)
	}
	defer td.Close(t.Context())

	suite := e2e.Start(t, td.App)

	// 1. Register Tenant A (acme) & Tenant B (globex)
	regA := suite.Post("/api/v1/auth/register").JSON(map[string]any{
		"tenant_name": "Acme Corp",
		"tenant_slug": "acme",
		"name":        "Alice Admin",
		"email":       "alice@acme.io",
		"password":    "TimberPass!2026",
	}).Do().ExpectCreated()

	if strings.Contains(string(regA.Body), "password_hash") {
		t.Fatalf("password_hash leaked in registration response!")
	}
	tokenA := jsonString(t, regA, "$.access_token")
	refreshA := jsonString(t, regA, "$.refresh_token")
	apiKeyA := jsonString(t, regA, "$.api_key")
	verifyURL := jsonString(t, regA, "$.verify_url")
	tenantAID := jsonString(t, regA, "$.tenant.id")

	regB := suite.Post("/api/v1/auth/register").JSON(map[string]any{
		"tenant_name": "Globex Inc",
		"tenant_slug": "globex",
		"name":        "Bob Ops",
		"email":       "bob@globex.io",
		"password":    "GlobexPass!2026",
	}).Do().ExpectCreated()
	tokenB := jsonString(t, regB, "$.access_token")
	tenantBID := jsonString(t, regB, "$.tenant.id")

	// 2. Verify email via SignedURL + reject tampered link
	if !td.FakeMail.HasSentTo("alice@acme.io", "Verify") {
		t.Fatalf("expected verification email sent to alice@acme.io")
	}
	suite.Get(verifyURL).Do().ExpectOK().ExpectJSONPath("$.verified", true)
	suite.Get(verifyURL + "tampered").Do().ExpectStatus(403)

	// 3. Passport LocalStrategy login + Refresh Token rotation + Stolen-Token reuse detection
	loginRes := suite.Post("/api/v1/auth/login").JSON(map[string]any{
		"email":    "alice@acme.io",
		"password": "TimberPass!2026",
	}).Do().ExpectOK()
	if jsonString(t, loginRes, "$.access_token") == "" {
		t.Fatalf("expected access_token from LocalStrategy login")
	}

	rot1 := suite.Post("/api/v1/auth/refresh").JSON(map[string]any{
		"refresh_token": refreshA,
	}).Do().ExpectCreated()
	refreshA2 := jsonString(t, rot1, "$.refresh_token")
	// Replay old refreshA -> reuse detection (401) + family revocation!
	suite.Post("/api/v1/auth/refresh").JSON(map[string]any{
		"refresh_token": refreshA,
	}).Do().ExpectStatus(401)
	// Newly rotated refreshA2 is now also revoked because the family was compromised!
	suite.Post("/api/v1/auth/refresh").JSON(map[string]any{
		"refresh_token": refreshA2,
	}).Do().ExpectStatus(401)

	// 4. Multi-strategy /auth/me (JWT + API Key) + i18n Spanish localization
	alice := suite.AsBearer(tokenA)
	bob := suite.AsBearer(tokenB)

	alice.Get("/api/v1/auth/me").
		Header("Accept-Language", "es-MX, en;q=0.5").
		Do().
		ExpectOK().
		ExpectJSONPath("$.strategy", "jwt").
		ExpectJSONPath("$.greeting", "¡Bienvenido de nuevo, Alice Admin!")

	suite.AsAPIKey(apiKeyA).Get("/api/v1/auth/me").
		Do().
		ExpectOK().
		ExpectJSONPath("$.strategy", "api-key")

	// 5. Connect Realtime WebSocket client for Tenant A & test presence room auth
	ws := suite.WebSocket("/ws?token=" + tokenA)
	defer ws.Close()

	// Joining Tenant B's presence room must be rejected!
	ws.SendJSON(forest.WSMessage{Event: "join", Room: "presence-tenant:" + tenantBID, AckID: "deny-b"})
	denyRep := mustReadWSReply(t, ws)
	if denyRep.Event != "error" {
		t.Fatalf("expected error joining another tenant's presence room, got %+v", denyRep)
	}

	// Joining Tenant A's presence room succeeds!
	ws.SendJSON(forest.WSMessage{Event: "join", Room: "presence-tenant:" + tenantAID, AckID: "join-a"})
	j1 := mustReadWSReply(t, ws)
	j2 := mustReadWSReply(t, ws)
	if j1.Event != "presence:join" && j2.Event != "presence:join" {
		t.Fatalf("expected presence:join event, got %+v and %+v", j1, j2)
	}

	// 6. Create Ticket via CQRS Command -> SQLite -> Saga -> Mail + DB Inbox + Realtime WS push!
	tkRes := alice.Post("/api/v1/tickets").JSON(map[string]any{
		"title":    "Production database outage",
		"body":     "Primary cluster is down and returning 503",
		"priority": "high",
		"tags":     []string{"prod", "db"},
	}).Do().ExpectCreated()
	ticketID := jsonString(t, tkRes, "$.id")

	// Receive live realtime notification pushed by Saga -> notify.RealtimeChannel -> WSGateway!
	wsNotif := mustReadWSReply(t, ws)
	if wsNotif.Event != "notification" || !strings.Contains(fmt.Sprint(wsNotif.Data), "Production database outage") {
		t.Fatalf("expected live realtime notification on WS, got %+v", wsNotif)
	}

	// Verify in-app database inbox & notification email
	alice.Get("/api/v1/notifications").Do().ExpectOK().ExpectJSONPath("$.unread", float64(1))
	if !td.FakeMail.HasSentTo("alice@acme.io", "New Ticket") {
		t.Fatalf("expected ticket creation email from Saga")
	}

	// Strict multi-tenant isolation: Tenant B cannot see Tenant A's ticket
	bob.Get("/api/v1/tickets/" + ticketID).Do().ExpectStatus(404)

	// 7. Add Comment + Preload + Cache HIT verification
	alice.Post("/api/v1/tickets/" + ticketID + "/comments").JSON(map[string]any{
		"body": "Investigating root cause now",
	}).Do().ExpectCreated()

	alice.Get("/api/v1/tickets/" + ticketID).Do().
		ExpectOK().
		ExpectBodyContains("Investigating root cause now").
		ExpectBodyContains("Alice Admin")

	alice.Get("/api/v1/tickets/" + ticketID).Do().
		ExpectOK().
		ExpectHeader("X-Cache", "HIT")

	// 8. Optimistic locking update (version 1 -> 2, stale version 1 -> 409)
	alice.Patch("/api/v1/tickets/" + ticketID).JSON(map[string]any{
		"status":  "in_progress",
		"version": 1,
	}).Do().ExpectOK().ExpectJSONPath("$.version", float64(2))

	alice.Patch("/api/v1/tickets/" + ticketID).JSON(map[string]any{
		"status":  "resolved",
		"version": 1,
	}).Do().ExpectStatus(409)

	// 9. Multipart upload with SniffMIME (rejects spoofed HTML, accepts real text log) + Signed Download Stream
	uploadFile := func(filename, claimedCT, content string) *http.Response {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		hdr := make(textproto.MIMEHeader)
		hdr.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, filename))
		hdr.Set("Content-Type", claimedCT)
		pw, _ := mw.CreatePart(hdr)
		_, _ = pw.Write([]byte(content))
		_ = mw.Close()
		req, _ := http.NewRequest(http.MethodPost, suite.BaseURL()+"/api/v1/tickets/"+ticketID+"/attachments", &buf)
		req.Header.Set("Authorization", "Bearer "+tokenA)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("upload HTTP err: %v", err)
		}
		return resp
	}

	spoofResp := uploadFile("evil.txt", "text/plain", "<html><script>alert(1)</script></html>")
	_ = spoofResp.Body.Close()
	if spoofResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 rejecting spoofed HTML upload, got %d", spoofResp.StatusCode)
	}

	okUpload := uploadFile("error.log", "application/octet-stream", "ERROR: connection refused on port 5432")
	upBody, _ := io.ReadAll(okUpload.Body)
	_ = okUpload.Body.Close()
	if okUpload.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for valid attachment, got %d %s", okUpload.StatusCode, string(upBody))
	}
	var upJSON map[string]any
	_ = json.Unmarshal(upBody, &upJSON)
	dlURL, _ := upJSON["download_url"].(string)
	dlRes := suite.Get(dlURL).Do().ExpectOK()
	if string(dlRes.Body) != "ERROR: connection refused on port 5432" {
		t.Fatalf("unexpected downloaded attachment content: %q", string(dlRes.Body))
	}

	// 10. NDJSON zero-buffer streaming export via ORM iter.Seq2 Stream()
	alice.Get("/api/v1/tickets/export").Do().
		ExpectOK().
		ExpectHeaderContains("Content-Type", "application/x-ndjson").
		ExpectBodyContains("Production database outage")

	// 11. Feature Flag disabled on free plan -> Signed Billing Webhook upgrades plan & unlocks flag!
	alice.Post("/api/v1/tickets/" + ticketID + "/triage").Do().ExpectStatus(404)

	disp := webhook.NewDispatcher(webhook.DispatcherConfig{Secret: td.WebhookSec, MaxRetries: 1})
	billRec, err := disp.Dispatch(t.Context(), webhook.OutgoingWebhook{
		ID:    "wh_inv_001",
		URL:   suite.BaseURL() + "/webhooks/billing",
		Event: "invoice.paid",
		Payload: BillingWebhookPayload{
			TenantSlug:  "acme",
			ExternalID:  "in_stripe_999",
			AmountCents: 4900,
			Plan:        "pro",
		},
	})
	if err != nil || !billRec.Delivered || billRec.StatusCode != 201 {
		t.Fatalf("billing webhook delivery failed: rec=%+v err=%v", billRec, err)
	}
	// Duplicate replay of same webhook-id must be rejected with 409 Conflict!
	dupRec, _ := disp.Dispatch(t.Context(), webhook.OutgoingWebhook{
		ID:    "wh_inv_001",
		URL:   suite.BaseURL() + "/webhooks/billing",
		Event: "invoice.paid",
		Payload: BillingWebhookPayload{
			TenantSlug:  "acme",
			ExternalID:  "in_stripe_999",
			AmountCents: 4900,
			Plan:        "pro",
		},
	})
	if dupRec.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate webhook replay, got %d", dupRec.StatusCode)
	}

	// Now ai-triage feature flag is unlocked for Tenant A!
	alice.Post("/api/v1/tickets/" + ticketID + "/triage").Do().
		ExpectOK().
		ExpectJSONPath("$.suggested_priority", "urgent")

	alice.Get("/api/v1/billing/invoices").Do().ExpectOK().ExpectBodyContains("in_stripe_999")

	// 12. GraphQL API (Mutation + Query + DataLoader authorName + TimingPlugin)
	alice.GraphQL(`mutation { createTicket(title: "GQL Ticket", body: "Created via GraphQL", priority: "low") { id title status } }`).
		Do().ExpectNoErrors()
	gqlQ := alice.GraphQL(`query { tickets { id title authorName } }`).Do().ExpectNoErrors()
	if !strings.Contains(string(gqlQ.HTTP.Body), "Alice Admin") || !strings.Contains(string(gqlQ.HTTP.Body), "GQL Ticket") {
		t.Fatalf("GraphQL query/DataLoader failed: %s", string(gqlQ.HTTP.Body))
	}

	// 13. Soft delete removes ticket from normal list
	alice.Delete("/api/v1/tickets/" + ticketID).Do().ExpectNoContent()
	listAfter := alice.Get("/api/v1/tickets").Do().ExpectOK()
	if strings.Contains(string(listAfter.Body), "Production database outage") {
		t.Fatalf("soft-deleted ticket still appeared in list: %s", string(listAfter.Body))
	}

	// 14. Observability: /ready, /metrics, /api/observe/analytics, /api/observe/graph, /observe, /docs, OpenAPI 3.1
	suite.AssertOpenAPIValid()
	suite.Get("/ready").Do().ExpectOK().ExpectJSONPath("$.status", "ready")
	suite.Get("/metrics").Do().ExpectOK().ExpectBodyContains("http_requests_total")
	suite.Get("/api/observe/analytics").Do().ExpectOK().ExpectBodyContains("operations")
	suite.Get("/api/observe/graph").Do().ExpectOK().ExpectBodyContains("TimberDesk")
	suite.Get("/observe").Do().ExpectOK().ExpectBodyContains("Forest Observe")
	suite.Get("/docs").Do().ExpectOK().ExpectBodyContains("Send Request")

	// 15. Live-TCP Concurrent Load Test Benchmark (real loopback sockets + full middleware stack)
	loadRes := alice.LoadTest(e2e.LoadConfig{
		Requests:    200,
		Concurrency: 16,
		MaxErrorPct: 0,
	}, func(_, _ int) error {
		resp, err := alice.Get("/api/v1/tickets").DoErr()
		if err != nil {
			return err
		}
		if resp.Status != http.StatusOK {
			return fmt.Errorf("unexpected status %d", resp.Status)
		}
		return nil
	})
	t.Logf("TimberDesk Live-TCP LoadTest (GET /api/v1/tickets w/ SQLite+JWT+Preload): %d reqs, %.0f RPS, errors=%d, P50=%v, P95=%v, P99=%v",
		loadRes.TotalRequests, loadRes.RPS, loadRes.Failed, loadRes.P50, loadRes.P95, loadRes.P99)
}

/* ───────────────────────── Real-World Go Benchmarks (In-Process ServeHTTP) ───────────────────────── */

func setupBenchTimberDesk(b *testing.B) (*TimberDeskApp, string, string) {
	b.Helper()
	td, err := NewTimberDeskApp(b.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:td_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		b.Fatalf("NewTimberDeskApp: %v", err)
	}
	b.Cleanup(func() { _ = td.Close(b.Context()) })

	regRec := httptest.NewRecorder()
	regReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", strings.NewReader(`{
		"tenant_name":"Bench Corp","tenant_slug":"bench","name":"Bench User","email":"bench@forest.dev","password":"Password!123"
	}`))
	regReq.Header.Set("Content-Type", "application/json")
	td.App.ServeHTTP(regRec, regReq)
	var regOut map[string]any
	_ = json.Unmarshal(regRec.Body.Bytes(), &regOut)
	tok, _ := regOut["access_token"].(string)

	var firstID string
	for i := 0; i < 10; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/tickets", strings.NewReader(
			fmt.Sprintf(`{"title":"Bench Ticket %d","body":"Benchmark payload body","priority":"medium"}`, i+1),
		))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		td.App.ServeHTTP(rec, req)
		if i == 0 {
			var out map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &out)
			firstID = fmt.Sprintf("%.0f", out["id"].(float64))
		}
	}
	return td, tok, firstID
}

func BenchmarkTimberDeskHealthJSON(b *testing.B) {
	td, _, _ := setupBenchTimberDesk(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		td.App.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
		if rec.Code != 200 {
			b.Fatalf("status %d", rec.Code)
		}
	}
}

func BenchmarkTimberDeskAuthCachedTicketGET(b *testing.B) {
	td, tok, ticketID := setupBenchTimberDesk(b)
	warm := httptest.NewRecorder()
	wReq := httptest.NewRequest(http.MethodGet, "/api/v1/tickets/"+ticketID, nil)
	wReq.Header.Set("Authorization", "Bearer "+tok)
	td.App.ServeHTTP(warm, wReq)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/tickets/"+ticketID, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		td.App.ServeHTTP(rec, req)
		if rec.Code != 200 {
			b.Fatalf("status %d", rec.Code)
		}
	}
}

func BenchmarkTimberDeskSQLiteListTicketsPreload(b *testing.B) {
	td, tok, _ := setupBenchTimberDesk(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/tickets?page=1&per_page=10", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		td.App.ServeHTTP(rec, req)
		if rec.Code != 200 {
			b.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	}
}

func BenchmarkTimberDeskGraphQLDataLoaderQuery(b *testing.B) {
	td, tok, _ := setupBenchTimberDesk(b)
	gqlBody := `{"query":"query { tickets { id title status authorName } }"}`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(gqlBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		td.App.ServeHTTP(rec, req)
		if rec.Code != 200 {
			b.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	}
}
