package agent_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/agent"
	"github.com/nuulabhq/goforest/agent/network"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

// recordingLLM returns scripted responses and records the messages of each call.
type recordingLLM struct {
	scriptedLLM
	mu    sync.Mutex
	calls [][]core.Message
	// chunks, when set, is what StreamChat sends for every call.
	chunks []string
}

func (r *recordingLLM) GenerateChat(ctx context.Context, messages []core.Message, opts ...core.Option) (string, error) {
	r.mu.Lock()
	r.calls = append(r.calls, append([]core.Message(nil), messages...))
	r.mu.Unlock()
	return r.scriptedLLM.GenerateChat(ctx, messages, opts...)
}

func (r *recordingLLM) StreamChat(ctx context.Context, messages []core.Message, opts ...core.Option) (<-chan string, error) {
	r.mu.Lock()
	r.calls = append(r.calls, append([]core.Message(nil), messages...))
	chunks := r.chunks
	r.mu.Unlock()
	ch := make(chan string, len(chunks))
	for _, c := range chunks {
		ch <- c
	}
	close(ch)
	return ch, nil
}

func (r *recordingLLM) lastCall() []core.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls[len(r.calls)-1]
}

func contains(msgs []core.Message, s string) bool {
	for _, m := range msgs {
		if strings.Contains(m.Content, s) {
			return true
		}
	}
	return false
}

func TestAgent_MemoryCarriedBetweenRuns(t *testing.T) {
	llm := &recordingLLM{scriptedLLM: scriptedLLM{responses: []string{
		`{"action": "final_answer", "action_input": "Nice to meet you, Ada"}`,
		`{"action": "final_answer", "action_input": "Your name is Ada"}`,
		`{"action": "final_answer", "action_input": "I don't know"}`,
	}}}
	a := agent.New(llm, tools.NewRegistry())

	if _, err := a.Run(context.Background(), "My name is Ada"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Run(context.Background(), "What is my name?"); err != nil {
		t.Fatal(err)
	}
	second := llm.lastCall()
	if !contains(second, "My name is Ada") || !contains(second, "Nice to meet you, Ada") {
		t.Fatalf("second run did not see prior context: %+v", second)
	}
	if second[0].Role != core.RoleSystem || second[len(second)-1].Content != "What is my name?" {
		t.Fatalf("unexpected message order: %+v", second)
	}
	mem := a.Memory().Get()
	if len(mem) != 4 { // task, answer, task, answer
		t.Fatalf("memory has %d messages: %+v", len(mem), mem)
	}

	a.Reset()
	if len(a.Memory().Get()) != 0 {
		t.Fatal("Reset did not clear memory")
	}
	if _, err := a.Run(context.Background(), "What is my name?"); err != nil {
		t.Fatal(err)
	}
	if third := llm.lastCall(); contains(third, "Ada") {
		t.Fatalf("context leaked past Reset: %+v", third)
	}
}

func TestAgent_RunWithEvents(t *testing.T) {
	reg := tools.NewRegistry()
	reg.Register(tools.QuickTool("echo", "echo", func(ctx context.Context, in string) (string, error) { return "echo:" + in, nil }))
	llm := &recordingLLM{scriptedLLM: scriptedLLM{responses: []string{
		`Let me echo. {"action": "echo", "action_input": {"input": "hi"}}`,
		`{"action": "final_answer", "action_input": "ok"}`,
	}}}
	a := agent.New(llm, reg)

	var types []agent.RunEventType
	var toolOut string
	res, err := a.RunWithEvents(context.Background(), "go", func(ev agent.RunEvent) {
		types = append(types, ev.Type)
		if ev.Type == agent.EventToolResult {
			toolOut = ev.Output
		}
		if ev.Type == agent.EventStep && ev.Step == nil {
			t.Error("step event without Step")
		}
		if ev.Type == agent.EventDone && (ev.Result == nil || ev.Content != "ok") {
			t.Errorf("bad done event: %+v", ev)
		}
	})
	if err != nil || res.Output != "ok" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	want := []agent.RunEventType{agent.EventStart, agent.EventThought, agent.EventToolCall, agent.EventToolResult, agent.EventStep, agent.EventStep, agent.EventDone}
	if strings.Join(eventStrings(types), ",") != strings.Join(eventStrings(want), ",") {
		t.Fatalf("events=%v want %v", types, want)
	}
	if toolOut != "echo:hi" {
		t.Fatalf("tool output %q", toolOut)
	}
}

func eventStrings(ts []agent.RunEventType) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = string(t)
	}
	return out
}

func TestAgent_StreamTokens(t *testing.T) {
	llm := &recordingLLM{chunks: []string{`{"action": "final_answer", `, `"action_input": "streamed"}`}}
	a := agent.New(llm, tools.NewRegistry(), agent.WithStreamTokens(true))

	var tokens []string
	var last agent.RunEvent
	for ev := range a.Stream(context.Background(), "go") {
		if ev.Type == agent.EventToken {
			tokens = append(tokens, ev.Content)
		}
		last = ev
	}
	if len(tokens) != 2 {
		t.Fatalf("tokens=%v", tokens)
	}
	if last.Type != agent.EventDone || last.Result == nil || last.Result.Output != "streamed" {
		t.Fatalf("last=%+v", last)
	}

	// Plain Run never streams.
	llm2 := &recordingLLM{scriptedLLM: scriptedLLM{responses: []string{`{"action": "final_answer", "action_input": "x"}`}}, chunks: []string{"garbage"}}
	res, err := agent.New(llm2, tools.NewRegistry(), agent.WithStreamTokens(true)).Run(context.Background(), "go")
	if err != nil || res.Output != "x" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestAgent_CancelDuringToolThatIgnoresContext(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	started := make(chan struct{})
	reg := tools.NewRegistry()
	reg.Register(&tools.Tool{Name: "slow", Execute: func(ctx context.Context, in string) (string, error) {
		close(started)
		<-block // ignores ctx on purpose
		return "late", nil
	}})
	llm := &scriptedLLM{responses: []string{`{"action": "slow", "action_input": {}}`}}
	a := agent.New(llm, reg)

	go func() {
		<-started
		if !a.Cancel() {
			t.Error("Cancel reported no running run")
		}
	}()
	done := make(chan error, 1)
	go func() {
		_, err := a.Run(context.Background(), "go")
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after Cancel")
	}
	if a.Cancel() {
		t.Fatal("Cancel after run should report false")
	}
}

func TestAgent_ContextCancelledBetweenSteps(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	reg := tools.NewRegistry()
	reg.Register(&tools.Tool{Name: "stop", Execute: func(c context.Context, in string) (string, error) {
		cancel() // cancel while the tool runs; it still returns normally
		return "ok", nil
	}})
	llm := &scriptedLLM{responses: []string{
		`{"action": "stop", "action_input": {}}`,
		`{"action": "final_answer", "action_input": "should not get here"}`,
	}}
	a := agent.New(llm, reg)
	res, err := a.Run(ctx, "go")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	if res.Output != "" || res.Iterations != 1 {
		t.Fatalf("res=%+v", res)
	}
}

func TestAgent_DeadlineReported(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	llm := &scriptedLLM{delay: time.Second}
	_, err := agent.New(llm, tools.NewRegistry()).Run(ctx, "go")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v", err)
	}
}

func TestHierarchicalSupervisor_SpawnsSubAgent(t *testing.T) {
	llm := &scriptedLLM{responses: []string{
		`{"action": "spawn_agent", "action_input": {"subtask": "child task", "reason": "delegate"}}`,
		`{"action": "final_answer", "action_input": "child done"}`,
		`{"action": "final_answer", "action_input": "root done"}`,
	}}
	sup := agent.NewHierarchicalSupervisor(llm, tools.NewRegistry())
	res, err := sup.Run(context.Background(), "root task")
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalAgents != 2 || len(res.AgentTree.Children) != 1 {
		t.Fatalf("sub-agent not spawned: total=%d tree=%+v", res.TotalAgents, res.AgentTree)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Output != "Sub-agent completed: child done" {
		t.Fatalf("tool calls=%+v", res.ToolCalls)
	}
}

func TestNetwork_RouterReturnsNilFirstTurn(t *testing.T) {
	n := network.New(network.Config[struct{}]{
		Name: "empty",
		Router: network.NewCodeRouter(func(rc *network.RoutingContext[struct{}]) *agent.Agent {
			if rc.Context == nil {
				t.Error("RoutingContext.Context not set")
			}
			return nil
		}),
	})
	res, err := n.Run(context.Background(), "hello")
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != "" || len(res.History) != 0 {
		t.Fatalf("res=%+v", res)
	}

	if _, err := network.New(network.Config[struct{}]{Name: "norouter"}).Run(context.Background(), "x"); err == nil {
		t.Fatal("expected error without router")
	}
}

func TestNetwork_CancelledContext(t *testing.T) {
	a := agent.New(&scriptedLLM{}, tools.NewRegistry())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n := network.New(network.Config[struct{}]{
		Router: network.NewCodeRouter(func(rc *network.RoutingContext[struct{}]) *agent.Agent { return a }),
	})
	if _, err := n.Run(ctx, "x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
}
