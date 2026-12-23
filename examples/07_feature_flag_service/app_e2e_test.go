package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/e2e"
	"github.com/nuulabhq/goforest/webhook"
)

type receivedWebhook struct {
	ID        string
	Event     string
	Signature string
	ValidSig  bool
	Body      string
}

func TestCanopyFlagsE2E(t *testing.T) {
	const webhookSecret = "whsec_Y2Fub3B5ZmxhZ3MtdGVzdC1zZWNyZXQ="
	const serviceAPIKey = "cf_test_api_key_123"

	cf, err := NewCanopyFlagsApp(t.Context(), AppConfig{
		SQLiteDSN:     fmt.Sprintf("file:canopyflags_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		WebhookSecret: webhookSecret,
		APIKeys: map[string]string{
			serviceAPIKey: "release-bot",
		},
	})
	if err != nil {
		t.Fatalf("NewCanopyFlagsApp: %v", err)
	}
	defer cf.Close(t.Context())

	// 1. Mock outbound webhook receiver validating Standard Webhooks signatures
	var (
		mu       sync.Mutex
		received []receivedWebhook
	)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		id := r.Header.Get("webhook-id")
		tsStr := r.Header.Get("webhook-timestamp")
		sig := r.Header.Get("webhook-signature")
		ev := r.Header.Get("X-Webhook-Event")

		ts, err := strconv.ParseInt(tsStr, 10, 64)
		valid := err == nil && id != "" && sig == webhook.SignStandard(webhookSecret, id, ts, raw)

		mu.Lock()
		received = append(received, receivedWebhook{
			ID:        id,
			Event:     ev,
			Signature: sig,
			ValidSig:  valid,
			Body:      string(raw),
		})
		mu.Unlock()

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer listener.Close()

	suite := e2e.Start(t, cf.App)

	// 2. VersionNeutral health & status endpoints work regardless of X-API-Version
	suite.Get("/api/status").Header("X-API-Version", "99").Do().
		ExpectOK().
		ExpectJSONPath("$.service", "CanopyFlags").
		ExpectJSONPath("$.status", "ok")
	suite.Get("/health").Do().ExpectOK()

	// 3. Unauthenticated request rejected with 401
	suite.Post("/api/flags").Header("X-API-Version", "1").JSON(map[string]any{
		"key":     "dark-mode",
		"enabled": true,
	}).Do().ExpectStatus(http.StatusUnauthorized)

	// 4. Create JWT persona + API-Key persona (Passport multi-strategy AuthGuard)
	jwtClient := suite.AsJWT(cf.JWT, auth.Claims{Subject: "alice@canopy.dev"})
	apiKeyClient := suite.AsAPIKey(serviceAPIKey)

	// Register outbound webhook subscriber
	jwtClient.Post("/api/webhooks/subscribers").JSON(map[string]any{
		"url": listener.URL,
	}).Do().ExpectCreated().ExpectJSONPath("$.subscribers", float64(1))

	// 5. Create flag via v1 header-versioned endpoint (JWT auth)
	jwtClient.Post("/api/flags").Header("X-API-Version", "1").JSON(map[string]any{
		"key":         "new-checkout",
		"enabled":     false,
		"rollout_pct": 50,
		"allow_keys":  []string{"vip-user"},
		"deny_keys":   []string{"blocked-user"},
	}).Do().ExpectCreated().
		ExpectJSONPath("$.api_version", "1").
		ExpectJSONPath("$.key", "new-checkout").
		ExpectJSONPath("$.rollout_pct", float64(50)).
		ExpectJSONPath("$.notified", float64(1))

	// 6. Update flag via v2 header-versioned endpoint (API-Key auth)
	apiKeyClient.Put("/api/flags/new-checkout").Header("X-API-Version", "2").JSON(map[string]any{
		"enabled":     false,
		"rollout_pct": 50,
		"allow_keys":  []string{"vip-user", "beta-user"},
		"deny_keys":   []string{"blocked-user"},
	}).Do().ExpectOK().
		ExpectJSONPath("$.api_version", "2").
		ExpectJSONPath("$.rule.key", "new-checkout").
		ExpectJSONPath("$.audit.actor", "release-bot").
		ExpectJSONPath("$.webhooks.notified", float64(1))

	// 7. Evaluate flag for AllowKeys, DenyKeys, RolloutPct, and dynamic resolver rule
	jwtClient.Post("/api/flags/new-checkout/evaluate").Header("X-API-Version", "1").JSON(map[string]any{
		"subject_key": "vip-user",
	}).Do().ExpectOK().
		ExpectJSONPath("$.api_version", "1").
		ExpectJSONPath("$.active", true)

	apiKeyClient.Post("/api/flags/new-checkout/evaluate").Header("X-API-Version", "2").JSON(map[string]any{
		"subject_key": "blocked-user",
	}).Do().ExpectOK().
		ExpectJSONPath("$.api_version", "2").
		ExpectJSONPath("$.active", false)

	// Verify deterministic 50% rollout splits subjects into both active and inactive buckets
	trueCount, falseCount := 0, 0
	for i := 0; i < 30; i++ {
		var evalResp struct {
			Active bool `json:"active"`
		}
		jwtClient.Post("/api/flags/new-checkout/evaluate").Header("X-API-Version", "1").JSON(map[string]any{
			"subject_key": fmt.Sprintf("user-%d", i),
		}).Do().ExpectOK().DecodeJSON(&evalResp)
		if evalResp.Active {
			trueCount++
		} else {
			falseCount++
		}
	}
	if trueCount == 0 || falseCount == 0 {
		t.Fatalf("expected 50%% rollout to produce both active and inactive subjects, got true=%d false=%d", trueCount, falseCount)
	}

	// Verify dynamic Resolver flag (enterprise plan attribute)
	jwtClient.Post("/api/flags/enterprise-ai-copilot/evaluate").Header("X-API-Version", "2").JSON(map[string]any{
		"subject_key": "acct-1",
		"attributes":  map[string]any{"plan": "enterprise"},
	}).Do().ExpectOK().ExpectJSONPath("$.active", true)

	jwtClient.Post("/api/flags/enterprise-ai-copilot/evaluate").Header("X-API-Version", "2").JSON(map[string]any{
		"subject_key": "acct-2",
		"attributes":  map[string]any{"plan": "starter"},
	}).Do().ExpectOK().ExpectJSONPath("$.active", false)

	// 8. Verify signed outbound webhooks were received with valid Standard Webhooks signatures
	mu.Lock()
	gotHooks := append([]receivedWebhook(nil), received...)
	mu.Unlock()
	if len(gotHooks) != 2 {
		t.Fatalf("expected 2 outbound flag webhooks, got %d", len(gotHooks))
	}
	for i, h := range gotHooks {
		if !h.ValidSig {
			t.Fatalf("webhook %d had invalid Standard Webhooks signature: %+v", i, h)
		}
	}
	if gotHooks[0].Event != "flag.created" || gotHooks[1].Event != "flag.updated" {
		t.Fatalf("unexpected webhook events: %+v", gotHooks)
	}

	// 9. Verify SQLite audit log recorded both JWT and API-Key mutations
	var auditResp struct {
		Count int         `json:"count"`
		Items []FlagAudit `json:"items"`
	}
	jwtClient.Get("/api/audits?flag_key=new-checkout").Do().ExpectOK().DecodeJSON(&auditResp)
	if auditResp.Count != 2 {
		t.Fatalf("expected 2 audit records in SQLite, got %d", auditResp.Count)
	}
	if auditResp.Items[0].Actor != "alice@canopy.dev" || auditResp.Items[0].Action != "created" {
		t.Fatalf("unexpected first audit entry: %+v", auditResp.Items[0])
	}
	if auditResp.Items[1].Actor != "release-bot" || auditResp.Items[1].Action != "updated" {
		t.Fatalf("unexpected second audit entry: %+v", auditResp.Items[1])
	}
}

func BenchmarkCanopyFlagsEvaluate(b *testing.B) {
	cf, err := NewCanopyFlagsApp(b.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:canopyflags_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		APIKeys:   map[string]string{"bench-key": "bench-svc"},
	})
	if err != nil {
		b.Fatalf("NewCanopyFlagsApp: %v", err)
	}
	b.Cleanup(func() { _ = cf.Close(b.Context()) })

	createReq := httptest.NewRequest(http.MethodPost, "/api/flags", strings.NewReader(`{"key":"bench-flag","rollout_pct":50,"allow_keys":["vip"]}`))
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set("X-API-Key", "bench-key")
	createReq.Header.Set("X-API-Version", "1")
	createRec := httptest.NewRecorder()
	cf.App.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		b.Fatalf("seed flag failed: %d %s", createRec.Code, createRec.Body.String())
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/flags/bench-flag/evaluate", strings.NewReader(`{"subject_key":"vip"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", "bench-key")
		req.Header.Set("X-API-Version", "1")
		cf.App.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	}
}
