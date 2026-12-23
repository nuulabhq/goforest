package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/e2e"
	"github.com/nuulabhq/goforest/webhook"
)

func TestBarkHookE2E(t *testing.T) {
	const stdInboundSecret = "whsec_YmFya2hvb2staW5ib3VuZC1zZWNyZXQ="
	const ghInboundSecret = "gh_secret_barkhook_2026"
	const targetSecret = "whsec_dGFyZ2V0LWVuZHBvaW50LXNlY3JldA=="

	bh, err := NewBarkHookApp(t.Context(), AppConfig{
		SQLiteDSN:      fmt.Sprintf("file:barkhook_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		InboundSecrets: []string{stdInboundSecret, ghInboundSecret},
		MaxRetries:     3,
		InitialDelay:   10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewBarkHookApp: %v", err)
	}
	defer bh.Close(t.Context())

	// Target endpoint that fails first attempt with 503, then succeeds 200 and verifies outbound signature!
	var (
		targetCalls atomic.Int64
		recMu       sync.Mutex
		recEvents   []string
	)
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := targetCalls.Add(1)
		raw, _ := io.ReadAll(r.Body)

		// Verify outbound Standard Webhooks signature signed with endpoint secret
		id := r.Header.Get("webhook-id")
		tsStr := r.Header.Get("webhook-timestamp")
		sig := r.Header.Get("webhook-signature")
		ts, parseErr := strconv.ParseInt(tsStr, 10, 64)
		if parseErr != nil || sig != webhook.SignStandard(targetSecret, id, ts, raw) {
			http.Error(w, "bad outbound signature", http.StatusUnauthorized)
			return
		}

		// Fail the very first delivery attempt with 503 to verify retry behavior
		if n == 1 {
			http.Error(w, "temporary outage", http.StatusServiceUnavailable)
			return
		}

		recMu.Lock()
		recEvents = append(recEvents, r.Header.Get("X-Webhook-Event")+":"+id)
		recMu.Unlock()

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"received":true}`))
	}))
	defer targetSrv.Close()

	suite := e2e.Start(t, bh.App)

	// 1. Register downstream endpoint
	suite.Post("/api/endpoints").JSON(map[string]any{
		"url":    targetSrv.URL,
		"secret": targetSecret,
	}).Do().ExpectCreated().ExpectJSONPath("$.active", true)

	// 2. Send Standard Webhooks signed inbound event -> target fails 503 once, relay retries and delivers 200!
	stdPayload := []byte(`{"event":"order.paid","order_id":"ord_42","amount":9900}`)
	stdMsgID := "msg_std_001"
	ts := time.Now().Unix()
	stdSig := webhook.SignStandard(stdInboundSecret, stdMsgID, ts, stdPayload)

	suite.Post("/ingest").
		Header("webhook-id", stdMsgID).
		Header("webhook-timestamp", strconv.FormatInt(ts, 10)).
		Header("webhook-signature", stdSig).
		Header("X-Webhook-Event", "order.paid").
		Body("application/json", stdPayload).
		Do().
		ExpectOK().
		ExpectJSONPath("$.msg_id", stdMsgID).
		ExpectJSONPath("$.delivered_count", float64(1)).
		ExpectJSONPath("$.deliveries[0].delivered", true).
		ExpectJSONPath("$.deliveries[0].status_code", float64(200)).
		ExpectJSONPath("$.deliveries[0].attempts", float64(2))

	// 3. Replay same Standard Webhooks message ID -> rejected with 409 Conflict by MemoryDedupeStore!
	suite.Post("/ingest").
		Header("webhook-id", stdMsgID).
		Header("webhook-timestamp", strconv.FormatInt(ts, 10)).
		Header("webhook-signature", stdSig).
		Header("X-Webhook-Event", "order.paid").
		Body("application/json", stdPayload).
		Do().
		ExpectStatus(http.StatusConflict)

	// 4. Send GitHub X-Hub-Signature-256 signed inbound event -> accepted and relayed!
	ghPayload := []byte(`{"action":"opened","repository":{"full_name":"nuulab/goforest"}}`)
	ghDeliveryID := "gh_deliv_9001"
	ghSig := webhook.SignHMAC(ghInboundSecret, ghPayload)

	suite.Post("/ingest").
		Header("X-Hub-Signature-256", ghSig).
		Header("X-GitHub-Delivery", ghDeliveryID).
		Header("X-GitHub-Event", "pull_request").
		Body("application/json", ghPayload).
		Do().
		ExpectOK().
		ExpectJSONPath("$.msg_id", ghDeliveryID).
		ExpectJSONPath("$.event", "pull_request").
		ExpectJSONPath("$.delivered_count", float64(1)).
		ExpectJSONPath("$.deliveries[0].delivered", true)

	// Duplicate GitHub delivery ID rejected with 409 Conflict
	suite.Post("/ingest").
		Header("X-Hub-Signature-256", ghSig).
		Header("X-GitHub-Delivery", ghDeliveryID).
		Header("X-GitHub-Event", "pull_request").
		Body("application/json", ghPayload).
		Do().
		ExpectStatus(http.StatusConflict)

	// Invalid signature rejected with 401 Unauthorized
	suite.Post("/ingest").
		Header("X-Hub-Signature-256", "sha256=deadbeef").
		Header("X-GitHub-Delivery", "gh_bad_sig").
		Body("application/json", ghPayload).
		Do().
		ExpectStatus(http.StatusUnauthorized)

	// 5. Verify delivery audit history persisted in SQLite
	var hist struct {
		Count int           `json:"count"`
		Items []DeliveryLog `json:"items"`
	}
	suite.Get("/api/deliveries").Do().ExpectOK().DecodeJSON(&hist)
	if hist.Count != 2 {
		t.Fatalf("expected 2 delivery logs in SQLite, got %d", hist.Count)
	}
	if hist.Items[0].MsgID != stdMsgID || hist.Items[0].Attempts != 2 || !hist.Items[0].Delivered {
		t.Fatalf("unexpected first delivery log: %+v", hist.Items[0])
	}
	if hist.Items[1].MsgID != ghDeliveryID || hist.Items[1].Attempts != 1 || !hist.Items[1].Delivered {
		t.Fatalf("unexpected second delivery log: %+v", hist.Items[1])
	}

	// Verify target received 3 total HTTP hits (1x 503 + 2x 200)
	if got := targetCalls.Load(); got != 3 {
		t.Fatalf("expected 3 HTTP hits on target endpoint (1 retry + 2 successes), got %d", got)
	}
	recMu.Lock()
	if len(recEvents) != 2 {
		recMu.Unlock()
		t.Fatalf("expected 2 successful target deliveries, got %v", recEvents)
	}
	recMu.Unlock()
}

func BenchmarkBarkHookSignedIngest(b *testing.B) {
	const secret = "bench-github-secret"
	bh, err := NewBarkHookApp(b.Context(), AppConfig{
		SQLiteDSN:      fmt.Sprintf("file:barkhook_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		InboundSecrets: []string{secret},
	})
	if err != nil {
		b.Fatalf("NewBarkHookApp: %v", err)
	}
	b.Cleanup(func() { _ = bh.Close(b.Context()) })

	payload := []byte(`{"event":"ping","ok":true}`)
	sig := webhook.SignHMAC(secret, payload)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/ingest", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hub-Signature-256", sig)
		req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("bench_msg_%d", i))
		req.Header.Set("X-GitHub-Event", "ping")
		bh.App.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	}
}
