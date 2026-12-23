package workflow_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/workflow"
)

func TestRetryPolicy_FatalAndRetryableError(t *testing.T) {
	var fatalAttempts int32
	policy := workflow.NewRetryPolicy().Attempts(5).Exponential(5*time.Millisecond, 20*time.Millisecond)
	_, err := policy.Execute(context.Background(), func() (any, error) {
		atomic.AddInt32(&fatalAttempts, 1)
		return nil, workflow.NewFatalError("invalid input")
	})
	if !workflow.IsFatal(err) || atomic.LoadInt32(&fatalAttempts) != 1 {
		t.Fatalf("expected FatalError to stop after 1 attempt, got attempts=%d err=%v", fatalAttempts, err)
	}

	var retryAttempts int32
	start := time.Now()
	_, err = policy.Execute(context.Background(), func() (any, error) {
		n := atomic.AddInt32(&retryAttempts, 1)
		if n < 2 {
			return nil, workflow.NewRetryableError("rate limited", 25*time.Millisecond)
		}
		return "ok", nil
	})
	if err != nil || atomic.LoadInt32(&retryAttempts) != 2 || time.Since(start) < 20*time.Millisecond {
		t.Fatalf("expected RetryableError to honor RetryAfter, attempts=%d elapsed=%v err=%v", retryAttempts, time.Since(start), err)
	}
}

func TestDefineHook_AndWebhookHTTPHandler(t *testing.T) {
	engine := workflow.NewEngine(nil)

	type Approval struct {
		Approved bool   `json:"approved"`
		By       string `json:"by"`
	}
	approvalHook := workflow.DefineHook[Approval]("approval")
	hook := approvalHook.Create(engine)

	done := make(chan Approval, 1)
	go func() {
		res, err := hook.Await(context.Background())
		if err != nil {
			t.Errorf("hook Await failed: %v", err)
			return
		}
		done <- res
	}()

	time.Sleep(15 * time.Millisecond)
	if err := approvalHook.Resume(engine, hook.Token, Approval{Approved: true, By: "alice"}); err != nil {
		t.Fatalf("hook Resume failed: %v", err)
	}

	got := <-done
	if !got.Approved || got.By != "alice" {
		t.Fatalf("unexpected hook payload: %+v", got)
	}

	// Test durable Webhook (createWebhook + /.well-known/workflow/v1/webhook/:token)
	wh := engine.CreateWebhook("https://example.com")
	whDone := make(chan *workflow.WebhookRequest, 1)
	go func() {
		req, err := wh.Await(context.Background())
		if err != nil {
			t.Errorf("webhook Await failed: %v", err)
			return
		}
		whDone <- req
	}()

	time.Sleep(15 * time.Millisecond)
	httpReq := httptest.NewRequest(http.MethodPost, "/.well-known/workflow/v1/webhook/"+wh.Token, bytes.NewBufferString(`{"event":"paid"}`))
	rec := httptest.NewRecorder()
	engine.WebhookHTTPHandler().ServeHTTP(rec, httpReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on webhook endpoint, got %d: %s", rec.Code, rec.Body.String())
	}

	captured := <-whDone
	var payload map[string]string
	if err := captured.JSON(&payload); err != nil || payload["event"] != "paid" {
		t.Fatalf("unexpected webhook payload: %+v err=%v", payload, err)
	}
}

func TestEngine_StartRunAndAwaitApproval(t *testing.T) {
	engine := workflow.NewEngine(nil)
	wf := workflow.New("deploy").
		AwaitApproval("prod-gate", []string{"admin"}).Then().
		Step("ship", func(ctx context.Context, st *workflow.State) (any, error) {
			return "shipped", nil
		}).Then().
		Build()
	engine.Register(wf)

	run, err := engine.StartRun(context.Background(), "deploy", nil)
	if err != nil {
		t.Fatalf("StartRun failed: %v", err)
	}

	// Wait briefly until AwaitApproval registers pending approval
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if err := engine.Approve(context.Background(), run.ID, "admin"); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	snap, err := engine.GetRun(run.ID).Wait(ctx)
	if err != nil {
		t.Fatalf("Wait failed: %v", err)
	}
	if snap.Status != workflow.StatusCompleted || snap.StepResults["ship"] != "shipped" {
		t.Fatalf("unexpected run snapshot: %+v", snap)
	}
}

func TestEngine_WritableStepStreams(t *testing.T) {
	engine := workflow.NewEngine(nil)
	wf := workflow.New("stream-wf").
		Step("emit", func(ctx context.Context, st *workflow.State) (any, error) {
			w := workflow.GetWritable(st)
			w.Write("emit", "chunk-1")
			w.Write("emit", "chunk-2")
			return "done", nil
		}).Then().
		Build()
	engine.Register(wf)

	run, err := engine.StartRun(context.Background(), "stream-wf", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = run.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	ch := run.Readable()
	c1 := <-ch
	c2 := <-ch
	if c1.Data != "chunk-1" || c2.Data != "chunk-2" {
		t.Fatalf("unexpected stream chunks: %+v %+v", c1, c2)
	}
}
