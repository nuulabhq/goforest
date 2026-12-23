package workflowkit

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testKit returns a started kit with a few actions registered.
func testKit(t *testing.T, cfg Config) *Kit {
	t.Helper()
	k, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	registerTestActions(t, k)
	if err := k.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k.Close() })
	return k
}

type flaky struct {
	mu    sync.Mutex
	fails map[string]int
}

var sentEmails atomic.Int64

func registerTestActions(t *testing.T, k *Kit) {
	t.Helper()
	f := &flaky{fails: map[string]int{}}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(k.RegisterAction(Action{
		Kind: "send_email", Name: "Send email", Category: "Messaging", Icon: "mail",
		Input: Schema{"type": "object", "required": []any{"to", "subject"}, "properties": map[string]any{
			"to":      map[string]any{"type": "string", "format": "email", "title": "To"},
			"subject": map[string]any{"type": "string", "minLength": 1},
			"body":    map[string]any{"type": "string", "x-widget": "textarea"},
		}},
		Output: Schema{"type": "object", "properties": map[string]any{"message_id": map[string]any{"type": "string"}}},
		Handler: func(ctx context.Context, c *Call) (any, error) {
			sentEmails.Add(1)
			return map[string]any{"message_id": "msg-" + c.Run.NodeID, "to": c.Input["to"]}, nil
		},
	}))
	must(k.RegisterAction(Action{
		Kind: "add_tag", Name: "Add tag", Category: "CRM",
		Input: Schema{"type": "object", "required": []any{"tag"}, "properties": map[string]any{
			"tag":   map[string]any{"type": "string"},
			"score": map[string]any{"type": "number", "minimum": 0},
		}},
		Output: Schema{"type": "object", "properties": map[string]any{"tags": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}},
		Handler: HandlerFunc(func(ctx context.Context, in map[string]any) (any, error) {
			return map[string]any{"tags": []string{in["tag"].(string)}}, nil
		}),
	}))
	must(k.RegisterAction(Action{
		Kind: "flaky", Name: "Flaky",
		Input: Schema{"type": "object", "properties": map[string]any{"fail_times": map[string]any{"type": "integer"}, "key": map[string]any{"type": "string"}}},
		Handler: func(ctx context.Context, c *Call) (any, error) {
			n, _ := c.Input["fail_times"].(float64)
			key, _ := c.Input["key"].(string)
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.fails[key] < int(n) {
				f.fails[key]++
				return nil, errors.New("transient failure")
			}
			return map[string]any{"attempt": c.Run.Attempt}, nil
		},
	}))
	must(k.RegisterAction(Action{
		Kind: "slow", Name: "Slow",
		Input: Schema{"type": "object", "properties": map[string]any{"ms": map[string]any{"type": "integer"}}},
		Handler: func(ctx context.Context, c *Call) (any, error) {
			ms, _ := c.Input["ms"].(float64)
			select {
			case <-time.After(time.Duration(ms) * time.Millisecond):
				return map[string]any{"ok": true}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}))
	must(k.RegisterEvent(EventType{Name: "user.signup", Schema: Schema{"type": "object", "properties": map[string]any{
		"email": map[string]any{"type": "string"},
		"plan":  map[string]any{"type": "string", "enum": []any{"free", "pro"}},
		"seats": map[string]any{"type": "integer"},
	}}}))
}

// branchDef: trigger → welcome → cond(plan == pro) → [true: tag → delay] [false: delay-free] → join(final)
func branchDef() *Definition {
	return &Definition{
		Name:    "Onboarding",
		Trigger: Trigger{Type: TriggerEvent, Event: "user.signup"},
		Nodes: []Node{
			{ID: "welcome", Type: NodeAction, Action: "send_email", Inputs: map[string]any{"to": "{{event.data.email}}", "subject": "Welcome {{event.data.email}}"}},
			{ID: "is_pro", Type: NodeCondition, Condition: &Condition{Rules: []Rule{{Left: "{{event.data.plan}}", Op: "eq", Right: "pro"}}}},
			{ID: "tag", Type: NodeAction, Action: "add_tag", Inputs: map[string]any{"tag": "pro"}},
			{ID: "wait", Type: NodeDelay, Delay: "50ms"},
			{ID: "final", Type: NodeAction, Action: "send_email", Inputs: map[string]any{"to": "{{event.data.email}}", "subject": "msg {{steps.welcome.output.message_id}}"}},
		},
		Edges: []Edge{
			{From: TriggerSource, To: "welcome"},
			{From: "welcome", To: "is_pro"},
			{From: "is_pro", To: "tag", Handle: HandleTrue},
			{From: "is_pro", To: "final", Handle: HandleFalse},
			{From: "tag", To: "wait"},
			{From: "wait", To: "final"},
		},
	}
}

func waitRun(t *testing.T, k *Kit, id string) *Run {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		r, err := k.GetRun(context.Background(), "", id)
		if err != nil {
			t.Fatal(err)
		}
		if r.Terminal() {
			return r
		}
		time.Sleep(10 * time.Millisecond)
	}
	r, _ := k.GetRun(context.Background(), "", id)
	t.Fatalf("run %s did not finish: %+v", id, r)
	return nil
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func codes(issues []Issue) map[string]Issue {
	out := map[string]Issue{}
	for _, i := range issues {
		if _, ok := out[i.Code]; !ok {
			out[i.Code] = i
		}
	}
	return out
}
