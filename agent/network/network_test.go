package network

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/agent"
	"github.com/nuulabhq/goforest/agent/state"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

type stubLLM struct {
	fn func(messages []core.Message) (string, error)
}

func (s stubLLM) Generate(_ context.Context, prompt string, _ ...core.Option) (string, error) {
	return s.fn([]core.Message{{Role: core.RoleUser, Content: prompt}})
}

func (s stubLLM) GenerateChat(_ context.Context, messages []core.Message, _ ...core.Option) (string, error) {
	return s.fn(messages)
}

func (s stubLLM) Stream(_ context.Context, _ string, _ ...core.Option) (<-chan string, error) {
	ch := make(chan string)
	close(ch)
	return ch, nil
}

func (s stubLLM) StreamChat(_ context.Context, _ []core.Message, _ ...core.Option) (<-chan string, error) {
	ch := make(chan string)
	close(ch)
	return ch, nil
}

func newTestAgent(name, reply string) *agent.Agent {
	return agent.New(
		stubLLM{fn: func(_ []core.Message) (string, error) {
			return `{"action": "final_answer", "action_input": "` + reply + `"}`, nil
		}},
		tools.NewRegistry(),
		agent.WithSystemPrompt("You are a "+name+"."),
	)
}

func TestNetworkSequentialAndHooks(t *testing.T) {
	a1 := newTestAgent("researcher", "facts")
	a2 := newTestAgent("writer", "article")

	var started, completed bool
	var routed []string
	net := New(Config[string]{
		Name:         "pipeline",
		Agents:       []*agent.Agent{a1},
		Router:       NewSequentialRouter[string](a1, a2),
		InitialState: "init",
		Hooks: &NetworkHooks[string]{
			OnStart:    func(_ string, _ *state.State[string]) { started = true },
			OnRoute:    func(a *agent.Agent, _ *RoutingContext[string]) { routed = append(routed, a.Name()) },
			OnComplete: func(_ *state.State[string]) { completed = true },
		},
	})
	net.AddAgent(a2)
	if net.Agent("writer") != a2 || net.State().Get() != "init" {
		t.Fatal("AddAgent or State accessor mismatch")
	}

	res, err := net.Run(context.Background(), "topic")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !started || !completed || len(routed) != 2 || routed[0] != "researcher" || routed[1] != "writer" {
		t.Fatalf("hooks mismatch: started=%v completed=%v routed=%v", started, completed, routed)
	}
	if res.Output != "article" || len(res.History) != 2 {
		t.Fatalf("unexpected result: output=%q history=%d", res.Output, len(res.History))
	}
}

func TestNetworkErrorsAndCancellation(t *testing.T) {
	noRouter := New(Config[int]{Name: "missing"})
	if _, err := noRouter.Run(context.Background(), "hi"); err == nil || !strings.Contains(err.Error(), "no router") {
		t.Fatalf("expected missing router error, got %v", err)
	}

	// Nil router result on first turn returns empty output with no error.
	empty := New(Config[int]{
		Name:   "empty",
		Router: NewCodeRouter(func(_ *RoutingContext[int]) *agent.Agent { return nil }),
	})
	res, err := empty.Run(context.Background(), "hi")
	if err != nil || res.Output != "" {
		t.Fatalf("empty run: res=%+v err=%v", res, err)
	}

	// Cancelled context stops before invoking router.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var hookErr error
	cancelled := New(Config[int]{
		Name:   "cancel",
		Router: NewCodeRouter(func(_ *RoutingContext[int]) *agent.Agent { return newTestAgent("a", "x") }),
		Hooks:  &NetworkHooks[int]{OnError: func(e error) { hookErr = e }},
	})
	if _, err := cancelled.Run(ctx, "hi"); !errors.Is(err, context.Canceled) || !errors.Is(hookErr, context.Canceled) {
		t.Fatalf("expected context.Canceled, got err=%v hookErr=%v", err, hookErr)
	}
}

func TestHybridRouter(t *testing.T) {
	a1 := newTestAgent("alpha", "from-alpha")
	a2 := newTestAgent("beta", "from-beta")

	turns := 0
	routerLLM := stubLLM{fn: func(_ []core.Message) (string, error) {
		turns++
		if turns == 1 {
			return "beta", nil
		}
		return "DONE", nil
	}}

	router := NewHybridRouter[string](
		routerLLM,
		func(ctx *RoutingContext[string]) *agent.Agent {
			if ctx.CallCount == 0 {
				return a1
			}
			return nil
		},
		func(ctx *RoutingContext[string]) bool { return ctx.CallCount < 3 },
	)

	net := New(Config[string]{
		Name:   "hybrid",
		Agents: []*agent.Agent{a1, a2},
		Router: router,
	})
	res, err := net.Run(context.Background(), "start")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Output != "from-beta" || len(res.History) != 2 {
		t.Fatalf("unexpected hybrid result: output=%q history=%d", res.Output, len(res.History))
	}
}
