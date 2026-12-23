package agentmem_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/nuulabhq/goforest/agent"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/memory"
	"github.com/nuulabhq/goforest/memory/agentmem"
)

var ctx = context.Background()

// scriptLLM replies with the scripted responses in order and records the
// conversations it was given.
type scriptLLM struct {
	mu      sync.Mutex
	replies []string
	seen    [][]core.Message
}

func (s *scriptLLM) GenerateChat(_ context.Context, msgs []core.Message, _ ...core.Option) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, append([]core.Message(nil), msgs...))
	if len(s.replies) == 0 {
		return `{"action":"final_answer","action_input":"done"}`, nil
	}
	r := s.replies[0]
	s.replies = s.replies[1:]
	return r, nil
}
func (s *scriptLLM) Generate(ctx context.Context, p string, o ...core.Option) (string, error) {
	return s.GenerateChat(ctx, []core.Message{{Role: core.RoleUser, Content: p}}, o...)
}
func (s *scriptLLM) Stream(context.Context, string, ...core.Option) (<-chan string, error) {
	return nil, errors.New("no")
}
func (s *scriptLLM) StreamChat(context.Context, []core.Message, ...core.Option) (<-chan string, error) {
	return nil, errors.New("no")
}

func systemText(msgs []core.Message) string {
	var sb strings.Builder
	for _, m := range msgs {
		if m.Role == core.RoleSystem {
			sb.WriteString(m.Content + "\n")
		}
	}
	return sb.String()
}

func TestAgentRecallsAndStores(t *testing.T) {
	lt := memory.New(memory.Config{}) // keyword-only, verbatim adds
	alice := memory.Scope{UserID: "alice"}
	_, _ = lt.Add(ctx, memory.AddRequest{Text: "Is allergic to peanuts", Scope: alice})
	_, _ = lt.Add(ctx, memory.AddRequest{Text: "Bob loves peanuts", Scope: memory.Scope{UserID: "bob"}})

	var errs []error
	mem, err := agentmem.New(agentmem.Config{Memory: lt, Scope: alice, OnError: func(e error) { errs = append(errs, e) }})
	if err != nil {
		t.Fatal(err)
	}
	llm := &scriptLLM{replies: []string{
		`I will think. {"action":"think","action_input":{"thought":"check allergies"}}`,
		`{"action":"final_answer","action_input":"Try apple slices instead of peanuts."}`,
	}}
	a := agent.New(llm, nil, agent.WithMemory(mem))
	res, err := mem.Run(ctx, a, "Suggest a snack with peanuts")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "apple") {
		t.Fatalf("output: %q", res.Output)
	}
	sys := systemText(llm.seen[0])
	if !strings.Contains(sys, "Is allergic to peanuts") {
		t.Fatalf("long-term memory not injected:\n%s", sys)
	}
	if strings.Contains(sys, "Bob loves peanuts") {
		t.Fatal("another user's memory was injected")
	}
	if hits := mem.Recall(); len(hits) != 1 {
		t.Fatalf("Recall: %+v", hits)
	}
	if err := mem.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	items, _ := lt.List(ctx, memory.ListRequest{Scope: alice})
	var got []string
	for _, it := range items {
		got = append(got, it.Text)
	}
	joined := strings.Join(got, "|")
	if !strings.Contains(joined, "Suggest a snack with peanuts") || !strings.Contains(joined, "Try apple slices instead of peanuts.") {
		t.Fatalf("turn not stored: %v", got)
	}
	if strings.Contains(joined, "Observation") || strings.Contains(joined, "think") {
		t.Fatalf("intermediate steps stored: %v", got)
	}
	if len(errs) != 0 {
		t.Fatalf("errors: %v", errs)
	}

	// Without Prime, the next Get recalls for the latest user message.
	llm.replies = []string{`{"action":"final_answer","action_input":"ok"}`}
	if _, err := a.Run(ctx, "anything else about peanuts?"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(systemText(llm.seen[len(llm.seen)-1]), "allergic") {
		t.Fatal("recall without Prime failed")
	}

	// Clear only clears the short-term conversation.
	mem.Clear()
	if len(mem.Get()) != 0 {
		t.Fatal("short-term not cleared")
	}
	if items, _ := lt.List(ctx, memory.ListRequest{Scope: alice}); len(items) == 0 {
		t.Fatal("Clear must not erase long-term memory")
	}
}

func TestFlushStoresUnfinishedTurn(t *testing.T) {
	lt := memory.New(memory.Config{})
	s := memory.Scope{AgentID: "bot"}
	mem, _ := agentmem.New(agentmem.Config{Memory: lt, Scope: s, DisableRecall: true, ShortTerm: agent.NewWindowMemory(4)})
	mem.Add(core.Message{Role: core.RoleUser, Content: "Remember that the deploy window is Tuesday"})
	mem.Add(core.Message{Role: core.RoleAssistant, Content: `{"action":"search","action_input":{}}`})
	mem.Add(core.Message{Role: core.RoleUser, Content: "Observation: nothing"})
	if err := mem.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	items, _ := lt.List(ctx, memory.ListRequest{Scope: s})
	if len(items) != 1 || items[0].Text != "Remember that the deploy window is Tuesday" {
		t.Fatalf("items: %+v", items)
	}
	if got := mem.GetContext(); !strings.Contains(got, "deploy window") {
		t.Fatalf("GetContext: %q", got)
	}
}

func TestConfigValidation(t *testing.T) {
	if _, err := agentmem.New(agentmem.Config{}); err == nil {
		t.Fatal("missing memory")
	}
	if _, err := agentmem.New(agentmem.Config{Memory: memory.New(memory.Config{})}); err == nil {
		t.Fatal("missing scope")
	}
}
