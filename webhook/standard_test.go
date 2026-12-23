package webhook_test

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/webhook"
)

func TestWebhookVerifyGuardAndOutgoingDispatcher(t *testing.T) {
	secret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("super-secret-signing-key-32bytes"))
	oldSecret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("rotated-previous-signing-key-32b"))
	dedupe := webhook.NewMemoryDedupeStore()

	var attempts atomic.Int32
	var receivedRaw []byte

	type evtPayload struct {
		OrderID string `json:"order_id"`
	}

	mod := forest.NewModule("hooks").Controllers(forest.ControllerFunc(func(r *forest.Router) {
		r.POST("/inbound", forest.Handle(func(c *forest.Ctx, req evtPayload) (map[string]any, error) {
			receivedRaw = c.RawBody()
			return map[string]any{"ok": true, "order_id": req.OrderID}, nil
		})).
			Use(forest.RawBody(1 << 20)).
			Guards(webhook.VerifyGuard(webhook.VerifyConfig{
				Secrets:   []string{secret, oldSecret},
				Tolerance: 5 * time.Minute,
				Dedupe:    dedupe,
			}))

		r.POST("/flaky", func(c *forest.Ctx) error {
			if attempts.Add(1) == 1 {
				return forest.NewHTTPError(http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "temporary outage")
			}
			return c.OK(map[string]bool{"accepted": true})
		}).
			Use(forest.RawBody()).
			Interceptors(webhook.VerifyInterceptor(webhook.VerifyConfig{
				Secrets: []string{secret},
				Dedupe:  dedupe,
			}))
	}))

	app := forest.New([]*forest.Module{mod})
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	srv := httptest.NewServer(app)
	defer srv.Close()

	// 1. Outgoing Dispatcher -> retries on 503 -> succeeds on attempt 2 with valid Standard Webhooks signature
	disp := webhook.NewDispatcher(webhook.DispatcherConfig{
		Secret:       secret,
		MaxRetries:   2,
		InitialDelay: 10 * time.Millisecond,
	})
	rec, err := disp.Dispatch(t.Context(), webhook.OutgoingWebhook{
		ID:      "msg_retry_1",
		URL:     srv.URL + "/flaky",
		Event:   "order.created",
		Payload: evtPayload{OrderID: "ord_123"},
	})
	if err != nil || !rec.Delivered || rec.Attempts != 2 || rec.StatusCode != 200 {
		t.Fatalf("expected successful retry delivery, got rec=%+v err=%v", rec, err)
	}
	if len(disp.History()) != 1 {
		t.Fatalf("expected 1 delivery in history, got %d", len(disp.History()))
	}

	// 2. Rotated oldSecret accepted on /inbound + RawBody preserved alongside typed DTO binding
	rec2, err := disp.Dispatch(t.Context(), webhook.OutgoingWebhook{
		ID:      "msg_inbound_1",
		URL:     srv.URL + "/inbound",
		Event:   "order.paid",
		Secret:  oldSecret,
		Payload: evtPayload{OrderID: "ord_999"},
	})
	if err != nil || !rec2.Delivered || len(receivedRaw) == 0 {
		t.Fatalf("expected rotated secret delivery to succeed, rec=%+v err=%v rawLen=%d", rec2, err, len(receivedRaw))
	}

	// 3. Replaying same webhook-id rejected as 409 Conflict (deduplication)
	recDup, err := disp.Dispatch(t.Context(), webhook.OutgoingWebhook{
		ID:      "msg_inbound_1",
		URL:     srv.URL + "/inbound",
		Secret:  secret,
		Payload: evtPayload{OrderID: "ord_999"},
	})
	if err == nil || recDup.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on duplicate delivery, got rec=%+v err=%v", recDup, err)
	}

	// 4. Expired timestamp rejected with 401
	oldTS := time.Now().Add(-15 * time.Minute).Unix()
	body := []byte(`{"order_id":"ord_old"}`)
	req := httptest.NewRequest(http.MethodPost, "/inbound", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("webhook-id", "msg_expired")
	req.Header.Set("webhook-timestamp", strconv.FormatInt(oldTS, 10))
	req.Header.Set("webhook-signature", webhook.SignStandard(secret, "msg_expired", oldTS, body))
	w := httptest.NewRecorder()
	app.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired webhook timestamp, got %d %s", w.Code, w.Body.String())
	}

	// 5. Generic HMAC-SHA256 (X-Hub-Signature-256) also works
	ghBody := []byte(`{"order_id":"ord_gh"}`)
	ghReq := httptest.NewRequest(http.MethodPost, "/inbound", bytes.NewReader(ghBody))
	ghReq.Header.Set("Content-Type", "application/json")
	ghReq.Header.Set("X-Hub-Signature-256", webhook.SignHMAC(secret, ghBody))
	ghReq.Header.Set("X-GitHub-Delivery", "gh_deliv_1")
	ghW := httptest.NewRecorder()
	app.ServeHTTP(ghW, ghReq)
	if ghW.Code != http.StatusCreated {
		t.Fatalf("expected 201 for valid X-Hub-Signature-256, got %d %s", ghW.Code, ghW.Body.String())
	}
}
