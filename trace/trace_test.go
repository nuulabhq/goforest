package trace

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestNoRecorderIsNoop(t *testing.T) {
	SetRecorder(nil)
	ctx, s := Start(context.Background(), KindJob, "x")
	if s != nil || FromContext(ctx) != nil {
		t.Fatal("without a recorder Start must return a nil span")
	}
	s.SetAttr("a", 1) // nil-safe
	s.AddEvent("e", nil)
	s.End(nil)
}

func TestWithAdditionalRecorder(t *testing.T) {
	defer SetRecorder(GlobalRecorder())
	SetRecorder(nil)
	ctx := t.Context()
	if WithAdditionalRecorder(ctx, nil) != ctx {
		t.Fatal("nil recorder changed context")
	}
	extra := NewMemoryStore(10)
	_, only := Start(WithAdditionalRecorder(ctx, extra), KindTool, "only")
	only.End(nil)
	if Enabled(ctx) || only == nil {
		t.Fatal("recorder should be installed only in the returned context")
	}
	global, local := NewMemoryStore(10), NewMemoryStore(10)
	SetRecorder(global)
	_, inherited := Start(WithAdditionalRecorder(ctx, extra), KindAgent, "inherited")
	inherited.End(nil)
	branch, parent := Start(WithRecorder(ctx, local), KindAgent, "local")
	_, child := Start(WithAdditionalRecorder(branch, extra), KindLLM, "child")
	child.End(nil)
	parent.End(nil)
	if child.ParentID != parent.SpanID || child.TraceID != parent.TraceID {
		t.Fatal("adding a recorder broke the parent link")
	}
	for _, tc := range []struct {
		store *MemoryStore
		id    string
		want  int
	}{
		{extra, only.TraceID, 1}, {global, inherited.TraceID, 1}, {extra, inherited.TraceID, 1},
		{local, parent.TraceID, 2}, {extra, parent.TraceID, 1}, {global, parent.TraceID, 0},
	} {
		spans, _ := tc.store.Trace(tc.id)
		if len(spans) != tc.want || (tc.want > 0 && spans[0].Status != StatusOK) {
			t.Fatalf("got %+v, want %d completed spans", spans, tc.want)
		}
	}
}

func TestTreeAndStore(t *testing.T) {
	store := NewMemoryStore(10)
	ctx := WithRecorder(context.Background(), store)

	ctx, job := Start(ctx, KindJob, "send_email", WithAttrs(map[string]any{"job_id": "j1"}), WithInput(map[string]any{"to": "a"}))
	sub, cancel := store.Subscribe(16)
	defer cancel()

	wctx, wf := Start(ctx, KindWorkflow, "onboarding")
	_, step := Start(wctx, KindStep, "charge")
	step.AddEvent("retry", map[string]any{"attempt": 2})
	step.End(errors.New("card declined"))
	wf.End(context.Canceled)
	job.SetOutput("done")
	job.End(nil)

	spans, ok := store.Trace(job.TraceID)
	if !ok || len(spans) != 3 {
		t.Fatalf("trace spans = %d", len(spans))
	}
	if spans[1].ParentID != job.SpanID || spans[2].ParentID != spans[1].SpanID {
		t.Fatal("parent links wrong")
	}
	if spans[2].Status != StatusError || spans[1].Status != StatusCancelled || spans[0].Status != StatusOK {
		t.Fatalf("statuses = %s %s %s", spans[0].Status, spans[1].Status, spans[2].Status)
	}
	if spans[0].Input != `{"to":"a"}` || spans[0].Output != "done" || len(spans[2].Events) != 1 {
		t.Fatalf("previews/events: %+v", spans[0])
	}

	res := store.Search(Query{Status: StatusError})
	if len(res) != 1 || res[0].Errors != 1 || res[0].Root.Name != "send_email" {
		t.Fatalf("search = %+v", res)
	}
	if len(store.Search(Query{Attr: map[string]string{"job_id": "j1"}})) != 1 || len(store.Search(Query{Text: "declined"})) != 1 {
		t.Fatal("attr/text search failed")
	}
	select {
	case <-sub:
	case <-time.After(time.Second):
		t.Fatal("subscriber got no updates")
	}
}

func TestRemoteParentAndEviction(t *testing.T) {
	store := NewMemoryStore(2)
	ctx := WithRecorder(context.Background(), store)
	_, s := Start(ctx, KindJob, "child", WithParent("aaaa", "bbbb"))
	if s.TraceID != "aaaa" || s.ParentID != "bbbb" {
		t.Fatal("remote parent ignored")
	}
	s.End(nil)
	for i := 0; i < 3; i++ {
		_, x := Start(ctx, KindJob, "j")
		x.End(nil)
	}
	if _, ok := store.Trace("aaaa"); ok {
		t.Fatal("oldest trace should be evicted")
	}
	s.End(errors.New("twice")) // idempotent
}
