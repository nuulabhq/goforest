package workflow

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/trace"
)

type spanTree struct {
	spans []trace.SpanData
}

func treeOf(t *testing.T, store *trace.MemoryStore, traceID string) spanTree {
	t.Helper()
	spans, ok := store.Trace(traceID)
	if !ok {
		t.Fatalf("trace %s missing", traceID)
	}
	return spanTree{spans}
}

func (st spanTree) named(t *testing.T, kind trace.Kind, name string) trace.SpanData {
	t.Helper()
	for _, s := range st.spans {
		if s.Kind == kind && s.Name == name {
			return s
		}
	}
	t.Fatalf("no %s span %q in %d spans", kind, name, len(st.spans))
	return trace.SpanData{}
}

func (st spanTree) all(kind trace.Kind, name string) []trace.SpanData {
	var out []trace.SpanData
	for _, s := range st.spans {
		if s.Kind == kind && s.Name == name {
			out = append(out, s)
		}
	}
	return out
}

func hasEvent(s trace.SpanData, name string) bool {
	for _, e := range s.Events {
		if e.Name == name {
			return true
		}
	}
	return false
}

func TestTrace_WorkflowTree(t *testing.T) {
	store := trace.NewMemoryStore(20)
	ctx := trace.WithRecorder(context.Background(), store)
	ctx, parent := trace.Start(ctx, trace.KindJob, "run_onboarding")

	var calls int32
	wf := New("onboarding").
		Step("charge", func(ctx context.Context, s *State) (any, error) {
			if atomic.AddInt32(&calls, 1) == 1 {
				return nil, errors.New("card declined")
			}
			_, tool := trace.Start(ctx, trace.KindTool, "stripe.charge")
			tool.End(nil)
			return "paid", nil
		}).Retry(NewRetryPolicy().Attempts(3).Exponential(time.Millisecond, time.Millisecond)).Then().
		If("vip", func(s *State) bool { return false }).
		Then(Action("gift", func(context.Context, *State) (any, error) { return nil, nil })).
		Else(Action("thanks", func(context.Context, *State) (any, error) { return "sent", nil })).End().
		Parallel("fanout",
			Action("a", func(context.Context, *State) (any, error) { return 1, nil }),
			Action("b", func(context.Context, *State) (any, error) { return 2, nil })).Then().
		Loop("poll").MaxIterations(2).Do(Action("tick", func(context.Context, *State) (any, error) { return nil, nil })).End().
		AwaitSignal("wait_ok", "ok").Timeout(5 * time.Second).Then().
		Build()

	e := NewEngine(nil)
	e.Register(wf)
	rh, err := e.StartRun(ctx, "onboarding", map[string]any{"user": "u1"})
	if err != nil {
		t.Fatal(err)
	}
	for e.SendSignalTo(ctx, rh.ID, "ok", "go") != nil {
		time.Sleep(time.Millisecond)
	}
	snap, err := rh.Wait(context.Background())
	if err != nil || snap.Status != StatusCompleted {
		t.Fatalf("run: %v %v %v", err, snap.Status, snap.Errors)
	}
	parent.End(nil)
	if snap.TraceID != parent.TraceID || snap.SpanID == "" {
		t.Fatal("trace ids not kept on the run state")
	}

	tree := treeOf(t, store, parent.TraceID)
	run := tree.named(t, trace.KindWorkflow, "onboarding")
	if run.ParentID != parent.SpanID || run.Attrs[trace.AttrRunID] != rh.ID || run.Attrs["status"] != "completed" || run.Status != trace.StatusOK {
		t.Fatalf("run span = %+v", run)
	}
	charge := tree.named(t, trace.KindStep, "charge")
	if charge.ParentID != run.SpanID || charge.Attrs[trace.AttrStepIndex] != 0 || charge.Attrs["attempts"] != 2 ||
		!hasEvent(charge, "retry") || charge.Output != "paid" {
		t.Fatalf("charge = %+v", charge)
	}
	if tool := tree.named(t, trace.KindTool, "stripe.charge"); tool.ParentID != charge.SpanID {
		t.Fatal("tool not under its step")
	}
	vip := tree.named(t, trace.KindStep, "vip")
	if vip.Attrs["branch"] != "else" || tree.named(t, trace.KindStep, "thanks").ParentID != vip.SpanID || len(tree.all(trace.KindStep, "gift")) != 0 {
		t.Fatal("condition branch not traced")
	}
	fan := tree.named(t, trace.KindStep, "fanout")
	if tree.named(t, trace.KindStep, "a").ParentID != fan.SpanID || tree.named(t, trace.KindStep, "b").ParentID != fan.SpanID {
		t.Fatal("parallel branches not nested")
	}
	poll := tree.named(t, trace.KindStep, "poll")
	if poll.Attrs["iterations"] != 2 || len(tree.all(trace.KindStep, "tick")) != 2 {
		t.Fatalf("loop = %+v", poll.Attrs)
	}
	wait := tree.named(t, trace.KindStep, "wait_ok")
	if wait.Attrs["signal"] != "ok" || !hasEvent(wait, "await.signal") || !hasEvent(wait, "signal.received") || wait.Attrs[trace.AttrStepType] != "await" {
		t.Fatalf("await = %+v", wait)
	}
	if !hasEvent(tree.named(t, trace.KindJob, "run_onboarding"), "signal.sent") {
		t.Fatal("sender span has no signal.sent event")
	}
}

func TestTrace_CompensationApprovalPause(t *testing.T) {
	store := trace.NewMemoryStore(20)
	ctx := trace.WithRecorder(context.Background(), store)

	wf := New("saga").
		Step("reserve", func(context.Context, *State) (any, error) { return "r1", nil }).
		Compensate(func(context.Context, *State) error { return nil }).Then().
		AwaitApproval("approve", []string{"alice"}).Then().
		Step("ship", func(context.Context, *State) (any, error) { return nil, errors.New("no stock") }).Then().
		Build()
	e := NewEngine(nil)
	e.Register(wf)
	rh, _ := e.StartRun(ctx, "saga", nil)
	for e.Approve(ctx, rh.ID, "alice") != nil {
		time.Sleep(time.Millisecond)
	}
	snap, _ := rh.Wait(context.Background())
	if snap.Status != StatusCompensated {
		t.Fatalf("status = %s", snap.Status)
	}

	tree := treeOf(t, store, snap.TraceID)
	run := tree.named(t, trace.KindWorkflow, "saga")
	if run.Status != trace.StatusError || run.Attrs["status"] != "compensated" || !hasEvent(run, "compensated") {
		t.Fatalf("run = %+v", run)
	}
	comp := tree.named(t, trace.KindStep, "compensate reserve")
	if comp.ParentID != run.SpanID || comp.Attrs[trace.AttrStepType] != "compensation" || comp.Status != trace.StatusOK {
		t.Fatalf("compensation = %+v", comp)
	}
	appr := tree.named(t, trace.KindStep, "approve")
	if !hasEvent(appr, "await.approval") || !hasEvent(appr, "approval.granted") {
		t.Fatalf("approval events = %+v", appr.Events)
	}
	if tree.named(t, trace.KindStep, "ship").Status != trace.StatusError {
		t.Fatal("failed step not marked")
	}

	// Pause / unpause become events on the run span.
	gate := make(chan struct{})
	pw := New("pausable").
		Step("first", func(context.Context, *State) (any, error) { <-gate; return nil, nil }).Then().
		Step("second", func(context.Context, *State) (any, error) { return nil, nil }).Then().
		Build()
	e.Register(pw)
	ph, _ := e.StartRun(ctx, "pausable", nil)
	for e.Pause(ph.ID) != nil {
		time.Sleep(time.Millisecond)
	}
	close(gate)
	for {
		if st, ok := e.GetState(ph.ID); ok && st.GetStatus() == StatusPaused {
			break
		}
		time.Sleep(time.Millisecond)
	}
	_ = e.Unpause(ph.ID)
	psnap, _ := ph.Wait(context.Background())
	prun := treeOf(t, store, psnap.TraceID).named(t, trace.KindWorkflow, "pausable")
	if !hasEvent(prun, "paused") || !hasEvent(prun, "unpaused") {
		t.Fatalf("pause events = %+v", prun.Events)
	}
}

func TestTrace_ResumedRunContinuesTrace(t *testing.T) {
	store := trace.NewMemoryStore(20)
	ctx := trace.WithRecorder(context.Background(), store)
	p := NewMemoryPersistence()

	var fail atomic.Bool
	fail.Store(true)
	wf := New("durable").WithPersistence(p).
		Step("one", func(context.Context, *State) (any, error) { return 1, nil }).Then().
		Step("two", func(context.Context, *State) (any, error) {
			if fail.Load() {
				return nil, errors.New("transient")
			}
			return 2, nil
		}).Then().Build()
	e := NewEngine(nil)
	e.Register(wf)
	rh, _ := e.StartRun(ctx, "durable", nil)
	first, _ := rh.Wait(context.Background())
	if first.Status != StatusFailed {
		t.Fatalf("status = %s", first.Status)
	}

	// A different engine (a restarted process) resumes it from persistence.
	fail.Store(false)
	e2 := NewEngine(nil)
	e2.Register(wf)
	h2, err := e2.ResumeRun(trace.WithRecorder(context.Background(), store), rh.ID)
	if err != nil {
		t.Fatal(err)
	}
	second, _ := h2.Wait(context.Background())
	if second.Status != StatusCompleted || second.TraceID != first.TraceID {
		t.Fatalf("resume: %s trace %s vs %s", second.Status, second.TraceID, first.TraceID)
	}
	runs := treeOf(t, store, first.TraceID).all(trace.KindWorkflow, "durable")
	if len(runs) != 2 {
		t.Fatalf("want 2 workflow spans in one trace, got %d", len(runs))
	}
	resumed := runs[1]
	if resumed.ParentID != first.SpanID || resumed.Attrs["resumed"] != true || resumed.Attrs["resumed_from_step"] != 1 {
		t.Fatalf("resumed span = %+v", resumed)
	}
}

func TestTrace_CronTrigger(t *testing.T) {
	store := trace.NewMemoryStore(20)
	ctx := trace.WithRecorder(context.Background(), store)
	done := make(chan struct{}, 1)
	e := NewEngine(nil)
	e.Register(New("nightly").Step("x", func(context.Context, *State) (any, error) {
		done <- struct{}{}
		return nil, nil
	}).Then().Build())
	c := NewCron(e)
	if err := c.Add("s1", "nightly", Every(time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Add("s2", "missing", Every(time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	c.checkSchedules(ctx, time.Now().Add(2*time.Hour))
	<-done

	var run, failed []trace.Summary
	for i := 0; i < 200 && (len(run) == 0 || len(failed) == 0); i++ {
		run = store.Search(trace.Query{Kind: trace.KindWorkflow, Status: trace.StatusOK, Attr: map[string]string{"cron_schedule_id": "s1"}})
		failed = store.Search(trace.Query{Kind: trace.KindInternal, Attr: map[string]string{"cron_schedule_id": "s2"}})
		time.Sleep(5 * time.Millisecond)
	}
	if len(run) != 1 || run[0].Root.Attrs["trigger"] != "cron" {
		t.Fatalf("cron run = %+v", run)
	}
	if len(failed) != 1 || failed[0].Root.Status != trace.StatusError {
		t.Fatalf("failed trigger = %+v", failed)
	}
}

func TestTrace_DisabledHasNoIDs(t *testing.T) {
	trace.SetRecorder(nil)
	wf := New("plain").Step("x", func(context.Context, *State) (any, error) { return nil, nil }).Then().Build()
	st, err := NewEngine(nil).Execute(context.Background(), wf, nil)
	if err != nil || st.TraceID != "" {
		t.Fatalf("tracing off: err=%v trace=%q", err, st.TraceID)
	}
}
