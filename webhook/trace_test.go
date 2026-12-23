package webhook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/queue"
	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/workflow"
)

func TestTrace_InboundWebhook(t *testing.T) {
	store := trace.NewMemoryStore(10)
	base := trace.WithRecorder(context.Background(), store)
	q := queue.NewMemoryQueue(queue.Config{})
	e := workflow.NewEngine(nil)
	e.Register(workflow.New("onboard").Step("s", func(context.Context, *workflow.State) (any, error) { return nil, nil }).Then().Build())
	h := NewWebhookHandler(q, e)
	h.RegisterJobWebhook("/github", "gh_event")
	h.RegisterWorkflowWebhook("/signup", "onboard")

	// Standalone: the webhook span is the http span and continues the sender's trace.
	sender := "4bf92f3577b34da6a3ce929d0e0e4736"
	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(`{"action":"opened"}`)).WithContext(base)
	req.Header.Set("traceparent", "00-"+sender+"-00f067aa0ba902b7-01")
	req.Header.Set("X-GitHub-Event", "issues")
	rec := httptest.NewRecorder()
	h.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	spans, ok := store.Trace(sender)
	if !ok {
		t.Fatal("sender's trace not continued")
	}
	var hook, enq trace.SpanData
	for _, s := range spans {
		switch s.Name {
		case "webhook /github":
			hook = s
		case "enqueue gh_event":
			enq = s
		}
	}
	if hook.Kind != trace.KindHTTP || hook.ParentID != "00f067aa0ba902b7" || hook.Attrs["event"] != "issues" ||
		hook.Attrs[trace.AttrHTTPStatus] != 200 || hook.Attrs["job_id"] == nil || hook.Input != `{"action":"opened"}` {
		t.Fatalf("webhook span = %+v", hook)
	}
	if enq.ParentID != hook.SpanID {
		t.Fatal("enqueue not under the webhook span")
	}
	job, _ := q.Dequeue(context.Background(), 0)
	if tid, _, ok := trace.Extract(job.Metadata); !ok || tid != sender {
		t.Fatal("job does not carry the trace")
	}

	// Behind the API middleware: an internal span under the http span; the workflow nests under it.
	ctx, api := trace.Start(base, trace.KindHTTP, "POST /webhooks/")
	req = httptest.NewRequest(http.MethodPost, "/webhooks/signup", strings.NewReader(`{"email":"a@b.c"}`)).WithContext(ctx)
	rec = httptest.NewRecorder()
	h.Handler().ServeHTTP(rec, req)
	api.End(nil)
	runID := ""
	for _, s := range store.Search(trace.Query{Attr: map[string]string{"webhook_path": "/signup"}})[0:1] {
		spans, _ := store.Trace(s.TraceID)
		for _, sp := range spans {
			if sp.Name == "webhook /signup" {
				if sp.Kind != trace.KindInternal || sp.ParentID != api.SpanID {
					t.Fatalf("nested webhook span = %+v", sp)
				}
				runID, _ = sp.Attrs["workflow_state_id"].(string)
			}
		}
	}
	if runID == "" {
		t.Fatal("workflow run id not recorded on the webhook span")
	}
	rh := e.GetRun(runID)
	snap, _ := rh.Wait(context.Background())
	if snap.TraceID != api.TraceID {
		t.Fatal("workflow run not in the webhook's trace")
	}

	// Rejected requests are recorded too.
	req = httptest.NewRequest(http.MethodPost, "/webhooks/missing", nil).WithContext(base)
	h.Handler().ServeHTTP(httptest.NewRecorder(), req)
	if res := store.Search(trace.Query{Status: trace.StatusError, Attr: map[string]string{"webhook_path": "/missing"}}); len(res) != 1 {
		t.Fatalf("404 span = %+v", res)
	}
}
