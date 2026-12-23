package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/queue"
	"github.com/nuulabhq/goforest/workflow"
)

func post(t *testing.T, h http.Handler, path, body string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func dequeue(t *testing.T, q *queue.MemoryQueue) *queue.Job {
	t.Helper()
	job, err := q.Dequeue(context.Background(), time.Second)
	if err != nil || job == nil {
		t.Fatalf("no job enqueued: %v", err)
	}
	return job
}

func TestThirdPartyJSONBodyBecomesPayload(t *testing.T) {
	q := queue.NewMemoryQueue(queue.Config{})
	wh := NewWebhookHandler(q, nil)
	wh.RegisterJobWebhook("/gh", "github_event")

	body := `{"action":"opened","pull_request":{"number":7},"data":"not-an-object"}`
	rec := post(t, wh.Handler(), "/webhooks/gh", body, map[string]string{"X-GitHub-Event": "pull_request"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	job := dequeue(t, q)
	if string(job.Payload) == "null" {
		t.Fatal("payload is null")
	}
	var got map[string]any
	if err := json.Unmarshal(job.Payload, &got); err != nil {
		t.Fatal(err)
	}
	if got["action"] != "opened" || got["pull_request"].(map[string]any)["number"].(float64) != 7 {
		t.Fatalf("payload=%s", job.Payload)
	}
	if job.Metadata["webhook_event"] != "pull_request" {
		t.Fatalf("event=%q", job.Metadata["webhook_event"])
	}
}

func TestStripeStyleBodyWithDataKeyIsNotEnvelope(t *testing.T) {
	q := queue.NewMemoryQueue(queue.Config{})
	wh := NewWebhookHandler(q, nil)
	wh.RegisterJobWebhook("/stripe", "stripe_event")
	body := `{"id":"evt_1","type":"invoice.paid","data":{"object":{"id":"in_1"}}}`
	if rec := post(t, wh.Handler(), "/webhooks/stripe", body, nil); rec.Code != 200 {
		t.Fatalf("status=%d", rec.Code)
	}
	job := dequeue(t, q)
	var got map[string]any
	json.Unmarshal(job.Payload, &got)
	if got["id"] != "evt_1" || got["data"] == nil {
		t.Fatalf("payload=%s", job.Payload)
	}
	if job.Metadata["webhook_event"] != "invoice.paid" {
		t.Fatalf("event=%q", job.Metadata["webhook_event"])
	}
}

func TestEnvelopeStillSupported(t *testing.T) {
	q := queue.NewMemoryQueue(queue.Config{})
	wh := NewWebhookHandler(q, nil)
	wh.RegisterJobWebhook("/orders", "order")
	body := `{"event":"order.created","data":{"order_id":"o1"},"source":"shop"}`
	if rec := post(t, wh.Handler(), "/webhooks/orders", body, nil); rec.Code != 200 {
		t.Fatalf("status=%d", rec.Code)
	}
	job := dequeue(t, q)
	if string(job.Payload) != `{"order_id":"o1"}` || job.Metadata["webhook_event"] != "order.created" {
		t.Fatalf("payload=%s meta=%v", job.Payload, job.Metadata)
	}
}

func TestNonObjectBodies(t *testing.T) {
	p := ParsePayload([]byte(`[1,2]`), nil)
	if b, ok := p.Data["body"].([]any); !ok || len(b) != 2 {
		t.Fatalf("array body: %v", p.Data)
	}
	p = ParsePayload([]byte(`a=b&c=d`), nil)
	if p.Data["raw"] != "a=b&c=d" {
		t.Fatalf("raw body: %v", p.Data)
	}
}

func TestTransformReceivesRawBody(t *testing.T) {
	q := queue.NewMemoryQueue(queue.Config{})
	wh := NewWebhookHandler(q, nil)
	body := `{"zeta": 1,   "alpha": "x"}`
	var seen []byte
	wh.Register(&WebhookConfig{
		ID: "t", Path: "/t", Action: ActionEnqueueJob, JobType: "t",
		Transform: func(b []byte) any {
			seen = append([]byte(nil), b...)
			return map[string]any{"len": len(b)}
		},
	})
	if rec := post(t, wh.Handler(), "/webhooks/t", body, nil); rec.Code != 200 {
		t.Fatalf("status=%d", rec.Code)
	}
	if string(seen) != body {
		t.Fatalf("transform got %q, want raw body %q", seen, body)
	}
	job := dequeue(t, q)
	if string(job.Payload) != `{"len":27}` {
		t.Fatalf("payload=%s", job.Payload)
	}
}

func TestSignatureStillVerifiedOnRawBody(t *testing.T) {
	q := queue.NewMemoryQueue(queue.Config{})
	wh := NewWebhookHandler(q, nil)
	wh.SetGlobalSecret("s3cret")
	wh.RegisterJobWebhook("/x", "x")
	body := `{"a":1}`
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write([]byte(body))
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if rec := post(t, wh.Handler(), "/webhooks/x", body, map[string]string{"X-Webhook-Signature": sig}); rec.Code != 200 {
		t.Fatalf("status=%d", rec.Code)
	}
	if rec := post(t, wh.Handler(), "/webhooks/x", body, map[string]string{"X-Webhook-Signature": "sha256=00"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad sig status=%d", rec.Code)
	}
}

func TestConcurrentRegisterAndServe(t *testing.T) {
	q := queue.NewMemoryQueue(queue.Config{})
	wh := NewWebhookHandler(q, nil)
	wh.RegisterJobWebhook("/a", "a")
	h := wh.Handler()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); post(t, h, "/webhooks/a", `{}`, nil) }()
		go func() {
			defer wg.Done()
			wh.Disable("/a")
			wh.Enable("/a")
			wh.RegisterJobWebhook("/b", "b")
			_ = wh.List()
		}()
	}
	wg.Wait()
}

func TestWorkflowTransformNonMapIsErrorNotPanic(t *testing.T) {
	wh := NewWebhookHandler(nil, workflow.NewEngine(nil))
	wh.Register(&WebhookConfig{
		ID: "w", Path: "/w", Action: ActionStartWorkflow, WorkflowID: "nope",
		Transform: func(b []byte) any { return "not a map" },
	})
	rec := post(t, wh.Handler(), "/webhooks/w", `{}`, nil)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "map[string]any") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
}
