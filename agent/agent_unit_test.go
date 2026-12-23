package agent_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/agent"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

type scriptedLLM struct {
	mu        sync.Mutex
	responses []string
	idx       int
	delay     time.Duration
}

func (m *scriptedLLM) Generate(ctx context.Context, prompt string, opts ...core.Option) (string, error) {
	if m.delay > 0 {
		select {
		case <-time.After(m.delay):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.idx >= len(m.responses) {
		return `{"action": "final_answer", "action_input": "done"}`, nil
	}
	resp := m.responses[m.idx]
	m.idx++
	return resp, nil
}

func (m *scriptedLLM) GenerateChat(ctx context.Context, messages []core.Message, opts ...core.Option) (string, error) {
	return m.Generate(ctx, "", opts...)
}

func (m *scriptedLLM) Stream(ctx context.Context, prompt string, opts ...core.Option) (<-chan string, error) {
	ch := make(chan string, 1)
	ch <- "done"
	close(ch)
	return ch, nil
}

func (m *scriptedLLM) StreamChat(ctx context.Context, messages []core.Message, opts ...core.Option) (<-chan string, error) {
	return m.Stream(ctx, "", opts...)
}

func TestAgent_HooksAndToolCalls(t *testing.T) {
	var seenInput string
	registry := tools.NewRegistry()
	_ = registry.Register(&tools.Tool{
		Name:        "echo_str",
		Description: "Echoes a string",
		Execute: func(ctx context.Context, input string) (string, error) {
			seenInput = input
			return "echo:" + input, nil
		},
	})

	llm := &scriptedLLM{
		responses: []string{
			`Thinking first. {"action": "echo_str", "action_input": "hello world"}`,
			`{"action": "final_answer", "action_input": "all set"}`,
		},
	}

	var started, completed, beforeSteps, afterSteps, toolCalls, toolResults, thoughts int
	hooks := agent.NewHooks().
		OnStart(func(ctx context.Context, task string) { started++ }).
		OnBeforeStep(func(ctx context.Context, iter int) { beforeSteps++ }).
		OnThought(func(ctx context.Context, thought string) { thoughts++ }).
		OnToolCall(func(ctx context.Context, name, input string) { toolCalls++ }).
		OnToolResult(func(ctx context.Context, name, res string, err error) { toolResults++ }).
		OnAfterStep(func(ctx context.Context, step agent.StepResult) { afterSteps++ }).
		OnComplete(func(ctx context.Context, res *agent.RunResult) { completed++ }).
		Build()

	ag := agent.New(llm, registry, agent.WithHooks(hooks))
	res, err := ag.Run(context.Background(), "say hello")
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	if res.Output != "all set" {
		t.Fatalf("unexpected output: %q", res.Output)
	}
	if seenInput != "hello world" {
		t.Fatalf("expected unquoted tool input 'hello world', got %q", seenInput)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Name != "echo_str" || res.ToolCalls[0].Output != "echo:hello world" {
		t.Fatalf("unexpected ToolCalls: %+v", res.ToolCalls)
	}
	if started != 1 || completed != 1 || beforeSteps != 2 || afterSteps != 2 || toolCalls != 1 || toolResults != 1 || thoughts != 1 {
		t.Fatalf("unexpected hook counts: start=%d complete=%d before=%d after=%d tc=%d tr=%d thought=%d",
			started, completed, beforeSteps, afterSteps, toolCalls, toolResults, thoughts)
	}
}

func TestChannel_ConcurrentPublishUnsubscribe(t *testing.T) {
	ch := agent.NewChannel("events")
	var wg sync.WaitGroup

	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			sub := ch.Subscribe("updates")
			ch.Publish("updates", fmt.Sprintf("agent-%d", id), id)
			ch.Unsubscribe("updates", sub)
		}(i)
	}
	wg.Wait()
}

func TestSummaryMemory_ConcurrentAddAndClear(t *testing.T) {
	llm := &scriptedLLM{
		responses: []string{"summary text", "summary text 2"},
		delay:     20 * time.Millisecond,
	}
	mem := agent.NewSummaryMemory(llm, 4)

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			mem.Add(core.Message{Role: core.RoleUser, Content: fmt.Sprintf("msg-%d", n)})
			_ = mem.Get()
			_ = mem.GetContext()
		}(i)
	}
	wg.Wait()

	// Wait briefly for any in-flight summarization, then verify Clear discards stale state.
	time.Sleep(50 * time.Millisecond)
	mem.Clear()
	if got := len(mem.Get()); got != 0 {
		t.Fatalf("expected 0 messages after Clear, got %d", got)
	}
}

func TestHierarchicalSupervisor_RepeatedRunsAndConcurrency(t *testing.T) {
	registry := tools.NewRegistry()
	var calls int32
	llm := &scriptedLLM{
		responses: []string{
			`{"action": "spawn_agent", "action_input": {"subtask": "child task", "reason": "delegate"}}`,
			`{"action": "final_answer", "action_input": "child done"}`,
			`{"action": "final_answer", "action_input": "root done"}`,
		},
	}
	_ = registry.Register(&tools.Tool{
		Name: "noop",
		Execute: func(ctx context.Context, input string) (string, error) {
			atomic.AddInt32(&calls, 1)
			return "ok", nil
		},
	})

	sup := agent.NewHierarchicalSupervisor(llm, registry).WithDepth(2).WithSpawnLimit(5)
	res1, err := sup.Run(context.Background(), "root task 1")
	if err != nil {
		t.Fatalf("first Run failed: %v", err)
	}
	if res1.TotalAgents < 1 {
		t.Fatalf("expected at least 1 agent, got %d", res1.TotalAgents)
	}

	// Ensure caller's registry was not mutated with spawn_agent
	if _, ok := registry.Get("spawn_agent"); ok {
		t.Fatal("caller registry should not have been mutated with spawn_agent")
	}

	// Ensure second Run succeeds cleanly
	llm2 := &scriptedLLM{
		responses: []string{`{"action": "final_answer", "action_input": "second done"}`},
	}
	sup2 := agent.NewHierarchicalSupervisor(llm2, registry)
	if _, err := sup2.Run(context.Background(), "root task 2"); err != nil {
		t.Fatalf("second Run failed: %v", err)
	}
}
