package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/workflow"
)

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func statusOf(e *workflow.Engine, id string) workflow.Status {
	snap, err := e.GetRun(id).Snapshot(context.Background())
	if err != nil {
		return ""
	}
	return snap.Status
}

// ---------- Bugs 1 & 2: compensation persistence and terminal status ----------

func sagaWorkflow(name string, compensated *int32, compErr error) *workflow.Workflow {
	return workflow.New(name).
		Step("reserve", func(ctx context.Context, s *workflow.State) (any, error) {
			return "reserved", nil
		}).
		Compensate(func(ctx context.Context, s *workflow.State) error {
			atomic.AddInt32(compensated, 1)
			return compErr
		}).Then().
		Step("charge", func(ctx context.Context, s *workflow.State) (any, error) {
			if v, _ := s.Get("fail"); v == true {
				return nil, errors.New("card declined")
			}
			return "charged", nil
		}).Then().
		Build()
}

func TestCompensation_PersistedAndTerminal(t *testing.T) {
	p := workflow.NewMemoryPersistence()
	engine := workflow.NewEngine(p)
	var compensated int32
	wf := sagaWorkflow("saga", &compensated, nil)

	state, err := engine.Execute(context.Background(), wf, map[string]any{"fail": true})
	if err == nil || errors.Is(err, workflow.ErrPersistence) {
		t.Fatalf("expected run error only, got %v", err)
	}
	if state.Status != workflow.StatusCompensated || atomic.LoadInt32(&compensated) != 1 {
		t.Fatalf("status=%s compensated=%d", state.Status, compensated)
	}

	loaded, err := p.Load(context.Background(), state.ID)
	if err != nil {
		t.Fatalf("run with compensations was not persisted: %v", err)
	}
	if loaded.Status != workflow.StatusCompensated || len(loaded.Compensations) != 1 || loaded.Compensations[0].StepName != "reserve" {
		t.Fatalf("unexpected persisted state: status=%s comps=%+v", loaded.Status, loaded.Compensations)
	}
	if !loaded.Status.IsTerminal() {
		t.Fatal("compensated must be terminal")
	}
}

func TestCompensation_FailureEndsFailed(t *testing.T) {
	engine := workflow.NewEngine(nil)
	var compensated int32
	wf := sagaWorkflow("saga-fail", &compensated, errors.New("refund API down"))
	state, err := engine.Execute(context.Background(), wf, map[string]any{"fail": true})
	if err == nil || state.Status != workflow.StatusFailed {
		t.Fatalf("status=%s err=%v", state.Status, err)
	}
	joined := strings.Join(state.Errors, "\n")
	if !strings.Contains(joined, "compensation 'reserve' failed: refund API down") {
		t.Fatalf("compensation error not recorded: %v", state.Errors)
	}
}

func TestCompensation_HandlersRebuiltOnResume(t *testing.T) {
	p := workflow.NewMemoryPersistence()
	engine := workflow.NewEngine(p)
	var compensated int32
	wf := sagaWorkflow("saga-resume", &compensated, nil)
	engine.Register(wf)

	// A run persisted after "reserve" completed, as a crashed process leaves it.
	st := &workflow.State{
		ID:            "saga-resume-run",
		WorkflowName:  wf.Name,
		WorkflowID:    wf.ID,
		CurrentStep:   1,
		Status:        workflow.StatusRunning,
		Data:          map[string]any{"fail": true},
		StepResults:   map[string]any{"reserve": "reserved"},
		Compensations: []workflow.Compensation{{StepName: "reserve"}},
	}
	if err := p.Save(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	if err := engine.Resume(context.Background(), st.ID); err != nil {
		t.Fatal(err)
	}
	snap, err := engine.GetRun(st.ID).Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap.Status != workflow.StatusCompensated || atomic.LoadInt32(&compensated) != 1 {
		t.Fatalf("status=%s compensated=%d errors=%v", snap.Status, compensated, snap.Errors)
	}
}

func TestPersistence_SaveErrorsReturned(t *testing.T) {
	engine := workflow.NewEngine(workflow.NewMemoryPersistence())
	wf := workflow.New("unencodable").
		Step("a", func(ctx context.Context, s *workflow.State) (any, error) { return "ok", nil }).Then().
		Build()
	state, err := engine.Execute(context.Background(), wf, map[string]any{"ch": make(chan int)})
	if !errors.Is(err, workflow.ErrPersistence) {
		t.Fatalf("expected ErrPersistence, got %v", err)
	}
	if state.Status != workflow.StatusCompleted {
		t.Fatalf("status = %s", state.Status)
	}
	if len(state.Errors) == 0 || !strings.Contains(state.Errors[0], "persistence") {
		t.Fatalf("checkpoint save error not recorded: %v", state.Errors)
	}
}

// ---------- Bug 3: WithPersistence ----------

func TestBuilderWithPersistence_Honored(t *testing.T) {
	p := workflow.NewMemoryPersistence()
	engine := workflow.NewEngine(nil)
	wf := workflow.New("wf-persist").
		WithPersistence(p).
		Step("a", func(ctx context.Context, s *workflow.State) (any, error) { return 1, nil }).Then().
		Build()
	engine.Register(wf)

	run, err := engine.StartRun(context.Background(), "wf-persist", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	snap, err := p.Load(context.Background(), run.ID)
	if err != nil || snap.Status != workflow.StatusCompleted {
		t.Fatalf("workflow persistence ignored: %v %+v", err, snap)
	}
	if !engine.RunExists(context.Background(), run.ID) {
		t.Fatal("RunExists should be true")
	}
}

// ---------- Bug 5: run-scoped signals ----------

func signalWorkflow(name string) *workflow.Workflow {
	return workflow.New(name).
		Sleep("warmup", 30*time.Millisecond).
		AwaitSignal("wait", "go").Timeout(2 * time.Second).Then().
		Build()
}

func TestSendSignalTo_BufferedAndScoped(t *testing.T) {
	engine := workflow.NewEngine(nil)
	engine.Register(signalWorkflow("sig"))

	a, _ := engine.StartRun(context.Background(), "sig", nil)
	b, _ := engine.StartRun(context.Background(), "sig", nil)

	// Sent before the run reaches the await step: buffered, not lost.
	if err := engine.SendSignalTo(context.Background(), a.ID, "go", "for-a"); err != nil {
		t.Fatal(err)
	}
	snap, err := a.Wait(context.Background())
	if err != nil || snap.Status != workflow.StatusCompleted || snap.StepResults["wait"] != "for-a" {
		t.Fatalf("run a: %+v %v", snap, err)
	}

	// b did not receive a's signal.
	waitFor(t, "b awaiting", func() bool { return statusOf(engine, b.ID) == workflow.StatusAwaitingSignal })
	if err := engine.SendSignalTo(context.Background(), b.ID, "go", "for-b"); err != nil {
		t.Fatal(err)
	}
	snap, _ = b.Wait(context.Background())
	if snap.StepResults["wait"] != "for-b" {
		t.Fatalf("run b got %v", snap.StepResults["wait"])
	}

	if err := engine.SendSignalTo(context.Background(), "nope", "go", nil); !errors.Is(err, workflow.ErrRunNotFound) {
		t.Fatalf("unknown run: %v", err)
	}
	if err := engine.SendSignalTo(context.Background(), a.ID, "go", nil); !errors.Is(err, workflow.ErrRunNotActive) {
		t.Fatalf("finished run: %v", err)
	}
}

func TestSendSignal_BroadcastStillWorks(t *testing.T) {
	engine := workflow.NewEngine(nil)
	engine.Register(signalWorkflow("sig-bc"))
	a, _ := engine.StartRun(context.Background(), "sig-bc", nil)
	b, _ := engine.StartRun(context.Background(), "sig-bc", nil)
	waitFor(t, "both awaiting", func() bool {
		return statusOf(engine, a.ID) == workflow.StatusAwaitingSignal && statusOf(engine, b.ID) == workflow.StatusAwaitingSignal
	})
	engine.SendSignal(context.Background(), "go", "all")
	for _, r := range []*workflow.RunHandle{a, b} {
		snap, _ := r.Wait(context.Background())
		if snap.StepResults["wait"] != "all" {
			t.Fatalf("broadcast not received: %+v", snap)
		}
	}
}

// ---------- Bug 6: sub-workflows use the parent engine ----------

func TestSubWorkflow_UsesParentEngine(t *testing.T) {
	engine := workflow.NewEngine(nil)
	child := workflow.New("child").
		AwaitSignal("wait", "child-go").Timeout(2 * time.Second).Then().
		Build()
	parent := workflow.New("parent").SubWorkflow("sub", child).Then().Build()
	engine.Register(parent)

	run, _ := engine.StartRun(context.Background(), "parent", nil)
	childID := workflow.SubWorkflow("sub", child).ChildRunID(run.ID)
	waitFor(t, "child awaiting", func() bool { return statusOf(engine, childID) == workflow.StatusAwaitingSignal })
	if err := engine.SendSignalTo(context.Background(), childID, "child-go", 42); err != nil {
		t.Fatal(err)
	}
	snap, _ := run.Wait(context.Background())
	sub, _ := snap.StepResults["sub"].(map[string]any)
	if snap.Status != workflow.StatusCompleted || sub["wait"] != 42 {
		t.Fatalf("parent: %+v", snap)
	}
}

// ---------- Bug 7: Resume registers Done ----------

func TestResume_WaitBlocksUntilDone(t *testing.T) {
	p := workflow.NewMemoryPersistence()
	engine := workflow.NewEngine(p)
	var ran int32
	wf := workflow.New("resumable").
		Step("one", func(ctx context.Context, s *workflow.State) (any, error) { return 1, nil }).Then().
		Step("two", func(ctx context.Context, s *workflow.State) (any, error) {
			time.Sleep(50 * time.Millisecond)
			atomic.AddInt32(&ran, 1)
			return 2, nil
		}).Then().
		Build()
	engine.Register(wf)
	st := &workflow.State{ID: "resume-me", WorkflowName: wf.Name, CurrentStep: 1, Status: workflow.StatusRunning}
	if err := p.Save(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	if err := engine.Resume(context.Background(), st.ID); err != nil {
		t.Fatal(err)
	}
	snap, err := engine.GetRun(st.ID).Wait(context.Background())
	if err != nil || snap.Status != workflow.StatusCompleted || atomic.LoadInt32(&ran) != 1 {
		t.Fatalf("Wait returned early: %+v %v", snap, err)
	}
	if err := engine.Resume(context.Background(), st.ID); !errors.Is(err, workflow.ErrRunFinished) {
		t.Fatalf("resuming completed run: %v", err)
	}
}

// ---------- Bug 8: streams ----------

func TestStreams_CloseHistoryAndUnsubscribe(t *testing.T) {
	engine := workflow.NewEngine(nil)
	wf := workflow.New("streamer").
		Step("emit", func(ctx context.Context, s *workflow.State) (any, error) {
			w := workflow.GetWritable(s)
			for i := 0; i < 100; i++ {
				w.Write("emit", i)
			}
			return nil, nil
		}).Then().
		Build()
	gate := make(chan struct{})
	wf.Steps = append([]workflow.Step{workflow.Action("gate", func(ctx context.Context, s *workflow.State) (any, error) {
		<-gate
		return nil, nil
	})}, wf.Steps...)
	engine.Register(wf)
	run, _ := engine.StartRun(context.Background(), "streamer", nil)
	live := run.Readable() // subscribed before any chunk; 100 chunks overflow its buffer
	close(gate)
	_, _ = run.Wait(context.Background())

	count := 0
	for c := range live { // terminates: closed when the run ends
		if c.Data != count {
			t.Fatalf("live chunk %d = %v (out of order)", count, c.Data)
		}
		count++
	}
	if count != 100 {
		t.Fatalf("live subscriber got %d chunks", count)
	}
	late := 0
	for c := range run.Readable() {
		if c.Data != late {
			t.Fatalf("late chunk %d = %v", late, c.Data)
		}
		late++
	}
	if late != 100 {
		t.Fatalf("late subscriber got %d chunks, want full history", late)
	}

	// Unknown runs close immediately.
	select {
	case _, ok := <-engine.GetRun("nope").Readable():
		if ok {
			t.Fatal("unexpected chunk")
		}
	case <-time.After(time.Second):
		t.Fatal("unknown run stream not closed")
	}
	if engine.RunExists(context.Background(), "nope") {
		t.Fatal("RunExists(nope)")
	}
	if _, err := engine.LookupRun(context.Background(), "nope"); !errors.Is(err, workflow.ErrRunNotFound) {
		t.Fatalf("LookupRun: %v", err)
	}
}

func TestStreams_HistoryCapAndContextCancel(t *testing.T) {
	engine := workflow.NewEngine(nil)
	engine.SetStreamLimits(5, 0)
	wf := workflow.New("capped").
		Step("emit", func(ctx context.Context, s *workflow.State) (any, error) {
			w := workflow.GetWritable(s)
			for i := 0; i < 20; i++ {
				w.Write("emit", i)
			}
			return nil, nil
		}).Then().
		AwaitSignal("hold", "release").Timeout(2 * time.Second).Then().
		Build()
	engine.Register(wf)
	run, _ := engine.StartRun(context.Background(), "capped", nil)
	waitFor(t, "awaiting", func() bool { return statusOf(engine, run.ID) == workflow.StatusAwaitingSignal })

	ctx, cancel := context.WithCancel(context.Background())
	ch := run.ReadableContext(ctx)
	var got []any
	for i := 0; i < 5; i++ {
		got = append(got, (<-ch).Data)
	}
	if fmt.Sprint(got) != "[15 16 17 18 19]" {
		t.Fatalf("history not capped to last 5: %v", got)
	}
	cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("unexpected chunk after cancel")
		}
	case <-time.After(time.Second):
		t.Fatal("ReadableContext channel not closed on cancel")
	}
	_ = engine.SendSignalTo(context.Background(), run.ID, "release", nil)
	_, _ = run.Wait(context.Background())
}

// ---------- Bug 9: hook resume by token validates ----------

type payment struct {
	Amount int `json:"amount"`
}

func TestResumeHook_RunsValidator(t *testing.T) {
	engine := workflow.NewEngine(nil)
	def := workflow.DefineHook[payment]("payment", func(p payment) error {
		if p.Amount <= 0 {
			return errors.New("amount must be positive")
		}
		return nil
	})
	h := def.Create(engine)

	if err := engine.ResumeHookJSON(h.Token, []byte(`{"amount":0}`)); !errors.Is(err, workflow.ErrHookValidation) {
		t.Fatalf("expected validation error, got %v", err)
	}
	if err := engine.ResumeHook(h.Token, map[string]any{"amount": -1}); !errors.Is(err, workflow.ErrHookValidation) {
		t.Fatalf("expected validation error, got %v", err)
	}
	if err := engine.ResumeHookJSON(h.Token, []byte(`{nope`)); !errors.Is(err, workflow.ErrHookValidation) {
		t.Fatalf("expected validation error for bad JSON, got %v", err)
	}
	if !engine.HookExists(h.Token) {
		t.Fatal("token must stay open after a rejected payload")
	}
	if err := engine.ResumeHookJSON(h.Token, []byte(`{"amount":5}`)); err != nil {
		t.Fatal(err)
	}
	got, err := h.Await(context.Background())
	if err != nil || got.Amount != 5 {
		t.Fatalf("Await = %+v, %v", got, err)
	}
	if err := engine.ResumeHook(h.Token, nil); !errors.Is(err, workflow.ErrHookNotFound) {
		t.Fatalf("expected not found, got %v", err)
	}

	wh := engine.CreateWebhook()
	if err := engine.ResumeHook(wh.Token, map[string]any{"x": 1}); !errors.Is(err, workflow.ErrHookValidation) {
		t.Fatalf("webhook token resumed with arbitrary payload: %v", err)
	}
}

// ---------- Bug 10: RetryPolicy with MaxAttempts <= 0 ----------

func TestRetryPolicy_NonPositiveAttempts(t *testing.T) {
	base := errors.New("boom")
	for _, n := range []int{0, -3} {
		var calls int32
		p := &workflow.RetryPolicy{MaxAttempts: n}
		_, err := p.Execute(context.Background(), func() (any, error) {
			atomic.AddInt32(&calls, 1)
			return nil, base
		})
		if calls != 1 || !errors.Is(err, base) || strings.Contains(err.Error(), "%!") {
			t.Fatalf("MaxAttempts=%d: calls=%d err=%v", n, calls, err)
		}
	}
	res, err := (&workflow.RetryPolicy{}).Execute(context.Background(), func() (any, error) { return "ok", nil })
	if err != nil || res != "ok" {
		t.Fatalf("zero policy: %v %v", res, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = workflow.NewRetryPolicy().Execute(ctx, func() (any, error) { return nil, base })
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, base) {
		t.Fatalf("aborted retry should wrap ctx error and last error: %v", err)
	}
}

// ---------- Bug 11: exported step constructors ----------

func TestStepConstructors_Nested(t *testing.T) {
	engine := workflow.NewEngine(nil)
	var attempts, comps int32
	flaky := workflow.Action("flaky", func(ctx context.Context, s *workflow.State) (any, error) {
		if atomic.AddInt32(&attempts, 1) < 2 {
			return nil, errors.New("transient")
		}
		return "ok", nil
	}).Retry(workflow.NewRetryPolicy().Attempts(3).Exponential(time.Millisecond, time.Millisecond)).
		Timeout(time.Second).
		Compensate(func(ctx context.Context, s *workflow.State) error { atomic.AddInt32(&comps, 1); return nil })

	wf := workflow.New("nested").
		If("big", func(s *workflow.State) bool { v, _ := s.Get("n"); return v.(int) > 1 }).
		Then(flaky, workflow.Sleep("nap", time.Millisecond)).
		Else(workflow.Action("small", func(ctx context.Context, s *workflow.State) (any, error) { return "small", nil })).
		End().
		Add(workflow.Loop("sum").ForEach("items").Do(
			workflow.Action("acc", func(ctx context.Context, s *workflow.State) (any, error) {
				item, _ := s.Get("_item")
				s.Update(func(d map[string]any) {
					total, _ := d["total"].(int)
					d["total"] = total + item.(int)
				})
				return nil, nil
			}))).
		Add(workflow.Parallel("fan",
			workflow.Action("p1", func(ctx context.Context, s *workflow.State) (any, error) { return 1, nil }),
			workflow.Action("p2", func(ctx context.Context, s *workflow.State) (any, error) { return 2, nil }),
		).WaitFor(workflow.WaitAll)).
		Add(workflow.Checkpoint("cp")).
		Step("fail", func(ctx context.Context, s *workflow.State) (any, error) { return nil, errors.New("late failure") }).Then().
		Build()

	state, err := engine.Execute(context.Background(), wf, map[string]any{"n": 2, "items": []any{1, 2, 3}})
	if err == nil {
		t.Fatal("expected failure")
	}
	if r, _ := state.GetResult("flaky"); r != "ok" || atomic.LoadInt32(&attempts) != 2 {
		t.Fatalf("flaky result=%v attempts=%d", r, attempts)
	}
	if v, _ := state.Get("total"); v != 6 {
		t.Fatalf("loop total = %v", v)
	}
	if r1, _ := state.GetResult("p1"); r1 != 1 {
		t.Fatalf("parallel results: %v", state.ResultsCopy())
	}
	if _, ok := state.Checkpoints["cp"]; !ok {
		t.Fatal("checkpoint missing")
	}
	if state.Status != workflow.StatusCompensated || atomic.LoadInt32(&comps) != 1 {
		t.Fatalf("nested compensation: status=%s comps=%d", state.Status, comps)
	}
}

// ---------- Bug 12: State accessors and race-free Parallel ----------

func TestParallel_RaceFreeState(t *testing.T) {
	const n = 32
	steps := make([]workflow.Step, n)
	for i := range steps {
		i := i
		steps[i] = workflow.Action(fmt.Sprintf("b%d", i), func(ctx context.Context, s *workflow.State) (any, error) {
			s.Set(fmt.Sprintf("k%d", i), i)
			s.Update(func(d map[string]any) {
				c, _ := d["count"].(int)
				d["count"] = c + 1
			})
			_ = s.Snapshot()
			return i, nil
		})
	}
	engine := workflow.NewEngine(nil)
	wf := workflow.New("race").Parallel("fan", steps...).Then().Build()

	var wg sync.WaitGroup
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			state, err := engine.Execute(context.Background(), wf, nil)
			if err != nil {
				t.Error(err)
				return
			}
			if v, _ := state.Get("count"); v != n {
				t.Errorf("count = %v", v)
			}
			if len(state.ResultsCopy()) != n {
				t.Errorf("results = %d", len(state.ResultsCopy()))
			}
		}()
	}
	wg.Wait()
}

func TestParallel_WaitAnyWaitsForCancelledBranches(t *testing.T) {
	var finished int32
	slow := func(name string) workflow.Step {
		return workflow.Action(name, func(ctx context.Context, s *workflow.State) (any, error) {
			<-ctx.Done()
			time.Sleep(10 * time.Millisecond)
			s.Set(name, "late write")
			atomic.AddInt32(&finished, 1)
			return nil, ctx.Err()
		})
	}
	fast := workflow.Action("fast", func(ctx context.Context, s *workflow.State) (any, error) { return "won", nil })
	wf := workflow.New("any").Parallel("race", slow("s1"), fast, slow("s2")).WaitFor(workflow.WaitAny).Then().Build()
	state, err := workflow.NewEngine(nil).Execute(context.Background(), wf, nil)
	if err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&finished) != 2 {
		t.Fatalf("parallel step returned before cancelled branches finished (%d/2)", finished)
	}
	if r, _ := state.GetResult("fast"); r != "won" {
		t.Fatalf("fast result %v", r)
	}
}

// ---------- Bug 13: cooperative pause ----------

func TestPauseUnpause(t *testing.T) {
	engine := workflow.NewEngine(nil)
	gate := make(chan struct{})
	var second int32
	wf := workflow.New("pausable").
		Step("one", func(ctx context.Context, s *workflow.State) (any, error) { <-gate; return 1, nil }).Then().
		Step("two", func(ctx context.Context, s *workflow.State) (any, error) { atomic.AddInt32(&second, 1); return 2, nil }).Then().
		Build()
	engine.Register(wf)
	run, _ := engine.StartRun(context.Background(), "pausable", nil)

	if err := engine.Pause(run.ID); err != nil {
		t.Fatal(err)
	}
	if !engine.IsPaused(run.ID) {
		t.Fatal("IsPaused")
	}
	close(gate)
	waitFor(t, "paused", func() bool { return statusOf(engine, run.ID) == workflow.StatusPaused })
	time.Sleep(20 * time.Millisecond)
	if atomic.LoadInt32(&second) != 0 {
		t.Fatal("step two ran while paused")
	}

	// Resume on a live paused run unpauses it.
	if err := engine.Resume(context.Background(), run.ID); err != nil {
		t.Fatal(err)
	}
	snap, _ := run.Wait(context.Background())
	if snap.Status != workflow.StatusCompleted || atomic.LoadInt32(&second) != 1 {
		t.Fatalf("after unpause: %+v", snap)
	}

	if err := engine.Pause(run.ID); !errors.Is(err, workflow.ErrRunNotActive) {
		t.Fatalf("pause finished run: %v", err)
	}
	if err := engine.Unpause("nope"); !errors.Is(err, workflow.ErrRunNotFound) {
		t.Fatalf("unpause unknown run: %v", err)
	}
}

func TestPause_UnpauseMethod(t *testing.T) {
	engine := workflow.NewEngine(nil)
	gate := make(chan struct{})
	wf := workflow.New("pausable2").
		Step("one", func(ctx context.Context, s *workflow.State) (any, error) { <-gate; return 1, nil }).Then().
		Step("two", func(ctx context.Context, s *workflow.State) (any, error) { return 2, nil }).Then().
		Build()
	engine.Register(wf)
	run, _ := engine.StartRun(context.Background(), "pausable2", nil)
	_ = engine.Pause(run.ID)
	close(gate)
	waitFor(t, "paused", func() bool { return statusOf(engine, run.ID) == workflow.StatusPaused })
	if err := engine.Unpause(run.ID); err != nil {
		t.Fatal(err)
	}
	if snap, _ := run.Wait(context.Background()); snap.Status != workflow.StatusCompleted {
		t.Fatalf("status %s", snap.Status)
	}
}
