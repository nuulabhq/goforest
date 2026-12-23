package workflowkit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/trace"
)

func create(t *testing.T, k *Kit, tenant string, d *Definition) *Definition {
	t.Helper()
	d.Enabled = true
	res, err := k.CreateWorkflow(context.Background(), tenant, d)
	if err != nil {
		var ve *ValidationError
		if errors.As(err, &ve) {
			t.Fatalf("create: %v %+v", err, ve.Issues)
		}
		t.Fatal(err)
	}
	return res.Workflow
}

func TestEventRunsBranchAndDelay(t *testing.T) {
	traces := trace.NewMemoryStore(100)
	k := testKit(t, Config{Recorder: traces})
	wf := create(t, k, "acme", branchDef())
	create(t, k, "other", branchDef()) // another tenant's workflow must not run

	res, err := k.SendEvent(context.Background(), "acme", Event{Name: "user.signup", Data: map[string]any{"email": "ada@example.com", "plan": "pro"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Runs) != 1 {
		t.Fatalf("runs = %v", res.Runs)
	}
	run := waitRun(t, k, res.Runs[0])
	if run.Status != RunCompleted {
		t.Fatalf("status %s: %s", run.Status, run.Error)
	}
	if run.WorkflowID != wf.ID || run.TenantID != "acme" || run.Workflow == nil {
		t.Fatalf("run metadata: %+v", run)
	}
	for _, id := range []string{"welcome", "is_pro", "tag", "wait", "final"} {
		if run.Nodes[id].Status != NodeCompleted {
			t.Errorf("node %s = %s (%s)", id, run.Nodes[id].Status, run.Nodes[id].Error)
		}
	}
	if run.Nodes["is_pro"].Branch != "true" {
		t.Errorf("branch = %q", run.Nodes["is_pro"].Branch)
	}
	var in map[string]any
	_ = json.Unmarshal(run.Nodes["final"].Input, &in)
	if in["subject"] != "msg msg-welcome" || in["to"] != "ada@example.com" {
		t.Errorf("final input = %v", in)
	}

	// Free plan: the true branch is skipped.
	res2, _ := k.SendEvent(context.Background(), "acme", Event{Name: "user.signup", Data: map[string]any{"email": "bo@example.com", "plan": "free"}})
	run2 := waitRun(t, k, res2.Runs[0])
	if run2.Status != RunCompleted || run2.Nodes["tag"].Status != NodeSkipped || run2.Nodes["wait"].Status != NodeSkipped {
		t.Fatalf("free run: %s tag=%s wait=%s", run2.Status, run2.Nodes["tag"].Status, run2.Nodes["wait"].Status)
	}

	// Trace: a workflow span with workflow_kit attrs, step spans with node ids.
	spans, ok := traces.Trace(run.TraceID)
	if !ok {
		t.Fatalf("no trace %q", run.TraceID)
	}
	var root, step bool
	for _, s := range spans {
		if s.Kind == trace.KindWorkflow && s.Attrs[AttrKitRunID] == run.ID && s.Attrs[AttrKitTenant] == "acme" && s.Attrs[trace.AttrRunID] == run.ID {
			root = true
		}
		if s.Kind == trace.KindStep && s.Attrs[AttrKitNodeID] == "tag" && s.Attrs[AttrKitRunID] == run.ID {
			step = true
		}
	}
	if !root || !step {
		t.Fatalf("trace spans missing kit attrs (root=%v step=%v): %+v", root, step, spans)
	}
	hits := traces.Search(trace.Query{Attr: map[string]string{AttrKitRunID: run.ID}})
	if len(hits) == 0 {
		t.Fatal("trace not searchable by workflow_kit.run_id")
	}
}

func TestFilterAndWildcardTriggers(t *testing.T) {
	k := testKit(t, Config{})
	d := branchDef()
	d.Trigger = Trigger{Type: TriggerEvent, Event: "user.*", Filter: &Condition{Rules: []Rule{{Left: "{{event.data.seats}}", Op: "gte", Right: 5}}}}
	create(t, k, "acme", d)
	res, _ := k.SendEvent(context.Background(), "acme", Event{Name: "user.signup", Data: map[string]any{"email": "a@b.co", "seats": 2}})
	if len(res.Runs) != 0 {
		t.Fatal("filter should reject seats=2")
	}
	res, _ = k.SendEvent(context.Background(), "acme", Event{ID: "evt-1", Name: "user.upgraded", Data: map[string]any{"email": "a@b.co", "seats": 9}})
	if len(res.Runs) != 1 {
		t.Fatal("wildcard + filter should start a run")
	}
	dup, _ := k.SendEvent(context.Background(), "acme", Event{ID: "evt-1", Name: "user.upgraded", Data: map[string]any{"email": "a@b.co", "seats": 9}})
	if !dup.Duplicate || len(dup.Runs) != 1 || dup.Runs[0] != res.Runs[0] {
		t.Fatalf("duplicate event id should not start another run: %+v", dup)
	}
	waitRun(t, k, res.Runs[0])
}

func TestParallelRetriesAndOnError(t *testing.T) {
	k := testKit(t, Config{})
	d := &Definition{
		Name:    "Fanout",
		Trigger: Trigger{Type: TriggerManual},
		Nodes: []Node{
			{ID: "p", Type: NodeParallel},
			{ID: "a", Type: NodeAction, Action: "flaky", Inputs: map[string]any{"fail_times": 2, "key": "a"}, Retry: &RetryConfig{Attempts: 3, Backoff: "1ms"}},
			{ID: "b", Type: NodeAction, Action: "flaky", Inputs: map[string]any{"fail_times": 9, "key": "b"}, Retry: &RetryConfig{Attempts: 2, Backoff: "1ms"}, OnError: "continue"},
			{ID: "c", Type: NodeAction, Action: "slow", Inputs: map[string]any{"ms": 200}, StepTimeout: "20ms", Retry: &RetryConfig{Attempts: 1}, OnError: "continue"},
			{ID: "join", Type: NodeAction, Action: "add_tag", Inputs: map[string]any{"tag": "a={{steps.a.output.attempt}} b={{steps.b.output.error}}"}},
		},
		Edges: []Edge{
			{From: TriggerSource, To: "p"}, {From: "p", To: "a"}, {From: "p", To: "b"}, {From: "p", To: "c"},
			{From: "a", To: "join"}, {From: "b", To: "join"}, {From: "c", To: "join"},
		},
	}
	wf := create(t, k, "acme", d)
	run, err := k.RunWorkflow(context.Background(), "acme", wf.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	run = waitRun(t, k, run.ID)
	if run.Status != RunCompleted {
		t.Fatalf("status %s: %s", run.Status, run.Error)
	}
	if n := run.Nodes["a"]; n.Status != NodeCompleted || n.Attempts != 3 {
		t.Errorf("a: %s attempts=%d", n.Status, n.Attempts)
	}
	if n := run.Nodes["b"]; n.Status != NodeFailed || n.Attempts != 2 || n.Error != "transient failure" {
		t.Errorf("b: %+v", n)
	}
	if n := run.Nodes["c"]; n.Status != NodeFailed || n.Error != "timed out after 20ms" {
		t.Errorf("c: %+v", n)
	}
	var out map[string]any
	_ = json.Unmarshal(run.Nodes["join"].Output, &out)
	if tags := out["tags"].([]any); tags[0] != "a=3 b=transient failure" {
		t.Errorf("join output = %v", out)
	}
}

func TestFailureAndRetryFromFailedNode(t *testing.T) {
	k := testKit(t, Config{Store: mustFileStore(t)})
	d := &Definition{
		Name:    "Retry me",
		Trigger: Trigger{Type: TriggerManual},
		Nodes: []Node{
			{ID: "first", Type: NodeAction, Action: "send_email", Inputs: map[string]any{"to": "a@b.co", "subject": "hi"}},
			{ID: "boom", Type: NodeAction, Action: "flaky", Inputs: map[string]any{"fail_times": 1, "key": "retry-test"}, Retry: &RetryConfig{Attempts: 1}},
			{ID: "last", Type: NodeAction, Action: "add_tag", Inputs: map[string]any{"tag": "{{steps.first.output.message_id}}"}},
		},
		Edges: []Edge{{From: TriggerSource, To: "first"}, {From: "first", To: "boom"}, {From: "boom", To: "last"}},
	}
	wf := create(t, k, "acme", d)
	before := sentEmails.Load()
	run, _ := k.RunWorkflow(context.Background(), "acme", wf.ID, nil)
	run = waitRun(t, k, run.ID)
	if run.Status != RunFailed || run.FailedNode != "boom" || run.Nodes["last"].Status != NodeSkipped {
		t.Fatalf("failed run: %+v", run)
	}
	retry, err := k.RetryRun(context.Background(), "acme", run.ID, RetryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	retry = waitRun(t, k, retry.ID)
	if retry.Status != RunCompleted || retry.RetryOf != run.ID {
		t.Fatalf("retry: %s %s", retry.Status, retry.Error)
	}
	if !retry.Nodes["first"].Memoized {
		t.Error("first should be memoized, not re-run")
	}
	if got := sentEmails.Load() - before; got != 1 {
		t.Errorf("email sent %d times, want 1", got)
	}
	if _, err := k.RetryRun(context.Background(), "other", run.ID, RetryOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("other tenant retry: %v", err)
	}
}

func TestWaitForEventAndTimeout(t *testing.T) {
	k := testKit(t, Config{})
	d := &Definition{
		Name:    "Wait",
		Trigger: Trigger{Type: TriggerEvent, Event: "order.created"},
		Nodes: []Node{
			{ID: "w", Type: NodeWait, Event: "order.paid", Timeout: "2s", Match: &Condition{Rules: []Rule{{Left: "{{incoming.data.order}}", Op: "eq", Right: "{{event.data.order}}"}}}},
			{ID: "tag", Type: NodeAction, Action: "add_tag", Inputs: map[string]any{"tag": "paid={{steps.w.output.received}}"}},
		},
		Edges: []Edge{{From: TriggerSource, To: "w"}, {From: "w", To: "tag"}},
	}
	create(t, k, "acme", d)
	res, _ := k.SendEvent(context.Background(), "acme", Event{Name: "order.created", Data: map[string]any{"order": "o1"}})
	runID := res.Runs[0]
	waitFor(t, "run waiting", func() bool {
		r, _ := k.GetRun(context.Background(), "", runID)
		return r.Status == RunWaiting && r.Nodes["w"].Status == NodeWaiting
	})
	// Wrong order id and wrong tenant don't resume it.
	if r, _ := k.SendEvent(context.Background(), "acme", Event{Name: "order.paid", Data: map[string]any{"order": "o2"}}); r.Resumed != 0 {
		t.Fatal("non-matching event resumed the run")
	}
	if r, _ := k.SendEvent(context.Background(), "other", Event{Name: "order.paid", Data: map[string]any{"order": "o1"}}); r.Resumed != 0 {
		t.Fatal("another tenant's event resumed the run")
	}
	if r, _ := k.SendEvent(context.Background(), "acme", Event{Name: "order.paid", Data: map[string]any{"order": "o1"}}); r.Resumed != 1 {
		t.Fatalf("matching event: %+v", r)
	}
	run := waitRun(t, k, runID)
	var out map[string]any
	_ = json.Unmarshal(run.Nodes["tag"].Output, &out)
	if run.Status != RunCompleted || out["tags"].([]any)[0] != "paid=true" {
		t.Fatalf("after event: %s %v", run.Status, out)
	}

	// Timeout path.
	d2 := *d
	d2.Nodes = append([]Node(nil), d.Nodes...)
	d2.Nodes[0].Timeout = "30ms"
	d2.Trigger.Event = "order.created2"
	create(t, k, "acme", &d2)
	res, _ = k.SendEvent(context.Background(), "acme", Event{Name: "order.created2", Data: map[string]any{"order": "o9"}})
	run = waitRun(t, k, res.Runs[0])
	_ = json.Unmarshal(run.Nodes["tag"].Output, &out)
	if out["tags"].([]any)[0] != "paid=false" {
		t.Fatalf("timeout output: %v", out)
	}
}

func TestCancelRun(t *testing.T) {
	k := testKit(t, Config{})
	d := &Definition{Name: "Sleepy", Trigger: Trigger{Type: TriggerManual},
		Nodes: []Node{{ID: "z", Type: NodeDelay, Delay: "1h"}},
		Edges: []Edge{{From: TriggerSource, To: "z"}}}
	wf := create(t, k, "acme", d)
	run, _ := k.RunWorkflow(context.Background(), "acme", wf.ID, nil)
	waitFor(t, "sleeping", func() bool {
		r, _ := k.GetRun(context.Background(), "", run.ID)
		return r.Nodes["z"].Status == NodeSleeping
	})
	if _, err := k.CancelRun(context.Background(), "other", run.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel by other tenant: %v", err)
	}
	r, err := k.CancelRun(context.Background(), "acme", run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != RunCancelled || r.Nodes["z"].Status != NodeCancelled {
		t.Fatalf("cancelled run: %s / %s", r.Status, r.Nodes["z"].Status)
	}
}

func mustFileStore(t *testing.T) *FileStore {
	t.Helper()
	fs, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func TestResumeAfterRestart(t *testing.T) {
	dir := t.TempDir()
	fs1, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	k1, _ := New(Config{Store: fs1})
	registerTestActions(t, k1)
	if err := k1.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	d := &Definition{Name: "Durable", Trigger: Trigger{Type: TriggerManual},
		Nodes: []Node{
			{ID: "first", Type: NodeAction, Action: "send_email", Inputs: map[string]any{"to": "a@b.co", "subject": "1"}},
			{ID: "nap", Type: NodeDelay, Delay: "400ms"},
			{ID: "last", Type: NodeAction, Action: "add_tag", Inputs: map[string]any{"tag": "{{steps.first.output.message_id}}"}},
		},
		Edges: []Edge{{From: TriggerSource, To: "first"}, {From: "first", To: "nap"}, {From: "nap", To: "last"}}}
	wf := create(t, k1, "acme", d)
	before := sentEmails.Load()
	run, _ := k1.RunWorkflow(context.Background(), "acme", wf.ID, nil)
	waitFor(t, "sleeping", func() bool {
		r, _ := k1.GetRun(context.Background(), "", run.ID)
		return r.Nodes["nap"].Status == NodeSleeping
	})
	_ = k1.Close() // "crash" mid-sleep

	r, _ := fs1.GetRun(context.Background(), run.ID)
	if r.Terminal() {
		t.Fatalf("interrupted run marked %s", r.Status)
	}
	// AppleDouble junk must be ignored on reopen.
	_ = os.WriteFile(filepath.Join(dir, "runs", "._"+run.ID+".json"), []byte{0, 5, 22}, 0o644)

	fs2, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	k2, _ := New(Config{Store: fs2})
	registerTestActions(t, k2)
	if err := k2.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer k2.Close()
	final := waitRun(t, k2, run.ID)
	if final.Status != RunCompleted {
		t.Fatalf("resumed run: %s %s", final.Status, final.Error)
	}
	if got := sentEmails.Load() - before; got != 1 {
		t.Fatalf("first step ran %d times across the restart", got)
	}
	var out map[string]any
	_ = json.Unmarshal(final.Nodes["last"].Output, &out)
	if out["tags"].([]any)[0] != "msg-first" {
		t.Fatalf("last output after resume: %v", out)
	}
}

func TestSaveRulesAndVersions(t *testing.T) {
	k := testKit(t, Config{})
	ctx := context.Background()
	draft := &Definition{Name: "Draft", Trigger: Trigger{Type: TriggerEvent}, Nodes: []Node{{ID: "a", Type: NodeAction, Action: "nope"}}}
	res, err := k.CreateWorkflow(ctx, "acme", draft)
	if err != nil {
		t.Fatalf("drafts with errors must save: %v", err)
	}
	if res.Workflow.Enabled || !HasErrors(res.Issues) {
		t.Fatal("draft should be disabled with issues")
	}
	if _, err := k.SetEnabled(ctx, "acme", res.Workflow.ID, true); err == nil {
		t.Fatal("enabling an invalid workflow must fail")
	}
	good := create(t, k, "acme", branchDef())
	stale := *good
	good.Name = "Renamed"
	upd, err := k.UpdateWorkflow(ctx, "acme", good)
	if err != nil || upd.Workflow.Version != 2 {
		t.Fatalf("update: %v", err)
	}
	if _, err := k.UpdateWorkflow(ctx, "acme", &stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale update: %v", err)
	}
	broken := *upd.Workflow
	broken.Nodes = append([]Node(nil), broken.Nodes...)
	broken.Nodes[0].Action = "nope"
	if _, err := k.UpdateWorkflow(ctx, "acme", &broken); err == nil {
		t.Fatal("live workflow saved with errors")
	}
	if _, err := k.GetWorkflow(ctx, "other", good.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("other tenant can read workflow")
	}
	dup, err := k.DuplicateWorkflow(ctx, "acme", good.ID)
	if err != nil || dup.Workflow.ID == good.ID || dup.Workflow.Enabled {
		t.Fatalf("duplicate: %v %+v", err, dup)
	}
	hook := create(t, k, "acme", &Definition{Name: "Hook", Trigger: Trigger{Type: TriggerWebhook, WebhookToken: "chosen-by-client"},
		Nodes: []Node{{ID: "a", Type: NodeAction, Action: "add_tag", Inputs: map[string]any{"tag": "{{event.data.x}}"}}},
		Edges: []Edge{{From: TriggerSource, To: "a"}}})
	if tok := hook.Trigger.WebhookToken; len(tok) < 32 || tok == "chosen-by-client" {
		t.Fatalf("webhook token %q", tok)
	}
	run, err := k.TriggerWebhook(ctx, hook.Trigger.WebhookToken, map[string]any{"x": "hooked"})
	if err != nil {
		t.Fatal(err)
	}
	if r := waitRun(t, k, run.ID); r.Status != RunCompleted || r.Trigger != TriggerWebhook {
		t.Fatalf("webhook run: %+v", r)
	}
}

func TestCronTrigger(t *testing.T) {
	k := testKit(t, Config{})
	d := &Definition{Name: "Every", Trigger: Trigger{Type: TriggerCron, Cron: "@every 1s"},
		Nodes: []Node{{ID: "a", Type: NodeAction, Action: "add_tag", Inputs: map[string]any{"tag": "tick"}}},
		Edges: []Edge{{From: TriggerSource, To: "a"}}}
	wf := create(t, k, "acme", d)
	waitFor(t, "cron run", func() bool {
		runs, _ := k.ListRuns(context.Background(), RunFilter{WorkflowID: wf.ID})
		return len(runs) > 0 && runs[0].Status == RunCompleted && runs[0].Trigger == TriggerCron
	})
	if _, err := k.SetEnabled(context.Background(), "acme", wf.ID, false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	runs, _ := k.ListRuns(context.Background(), RunFilter{WorkflowID: wf.ID})
	n := len(runs)
	time.Sleep(1500 * time.Millisecond)
	runs, _ = k.ListRuns(context.Background(), RunFilter{WorkflowID: wf.ID})
	if len(runs) != n {
		t.Fatalf("disabled cron workflow still runs (%d → %d)", n, len(runs))
	}
}

func TestTestRunSkipsDelaysAndCapsPayloads(t *testing.T) {
	k := testKit(t, Config{MaxPayloadBytes: 64})
	d := branchDef()
	d.Nodes[3].Delay = "1h"
	d.Nodes[0].Inputs["body"] = "{{event.data.pad}}"
	big := make([]byte, 500)
	for i := range big {
		big[i] = 'x'
	}
	run, err := k.TestRun(context.Background(), "acme", d, &Event{Data: map[string]any{"email": "a@b.co", "plan": "pro", "pad": string(big)}}, TestOptions{SkipDelays: true})
	if err != nil {
		t.Fatal(err)
	}
	run = waitRun(t, k, run.ID)
	if run.Status != RunCompleted || !run.Test {
		t.Fatalf("test run: %s %s", run.Status, run.Error)
	}
	var in map[string]any
	_ = json.Unmarshal(run.Nodes["welcome"].Input, &in)
	if in["_truncated"] != true || len(run.Nodes["welcome"].Input) > 64+200 {
		t.Errorf("input not capped: %s", run.Nodes["welcome"].Input)
	}
}
