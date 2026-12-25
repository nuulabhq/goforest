package agent_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/nuulabhq/goforest/agent"
	"github.com/nuulabhq/goforest/agent/network"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
	"github.com/nuulabhq/goforest/trace"
)

// replyLLM answers each call with the next scripted reply.
type replyLLM struct {
	mu      sync.Mutex
	replies []string
	self    bool // pretend to be a self-tracing client (the gateway)
}

func (r *replyLLM) next() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.replies) == 0 {
		return `{"action":"final_answer","action_input":"done"}`
	}
	out := r.replies[0]
	r.replies = r.replies[1:]
	return out
}
func (r *replyLLM) Generate(ctx context.Context, p string, _ ...core.Option) (string, error) {
	return r.next(), nil
}
func (r *replyLLM) GenerateChat(ctx context.Context, m []core.Message, _ ...core.Option) (string, error) {
	return r.next(), nil
}
func (r *replyLLM) Stream(ctx context.Context, p string, _ ...core.Option) (<-chan string, error) {
	return nil, errors.New("no stream")
}
func (r *replyLLM) StreamChat(ctx context.Context, m []core.Message, _ ...core.Option) (<-chan string, error) {
	return nil, errors.New("no stream")
}
func (r *replyLLM) TracesLLMCalls() bool { return r.self }

func spansOf(t *testing.T, store *trace.MemoryStore, id string) []trace.SpanData {
	t.Helper()
	spans, ok := store.Trace(id)
	if !ok {
		t.Fatal("trace missing")
	}
	return spans
}

func find(spans []trace.SpanData, kind trace.Kind, name string) []trace.SpanData {
	var out []trace.SpanData
	for _, s := range spans {
		if s.Kind == kind && (name == "" || s.Name == name) {
			out = append(out, s)
		}
	}
	return out
}

func weatherRegistry(t *testing.T) *tools.Registry {
	reg := tools.NewRegistry()
	err := reg.Register(tools.Build("weather").Description("weather").Param("city", "string", "city").
		Handler(func(ctx context.Context, in string) (string, error) {
			_, s := trace.Start(ctx, trace.KindInternal, "http.get")
			s.End(nil)
			return "sunny", nil
		}).Create())
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestTrace_AgentRunTree(t *testing.T) {
	store := trace.NewMemoryStore(10)
	ctx, step := trace.Start(trace.WithRecorder(context.Background(), store), trace.KindStep, "research")

	llm := &replyLLM{replies: []string{
		`I should check the weather. {"action":"weather","action_input":{"city":"Paris"}}`,
		`{"action":"final_answer","action_input":"It is sunny"}`,
	}}
	a := agent.New(llm, weatherRegistry(t), agent.WithID("researcher"))
	res, err := a.Run(ctx, "weather in Paris?")
	if err != nil || res.Output != "It is sunny" {
		t.Fatalf("run: %v %+v", err, res)
	}
	step.End(nil)

	spans := spansOf(t, store, step.TraceID)
	run := find(spans, trace.KindAgent, "researcher")
	if len(run) != 1 || run[0].ParentID != step.SpanID || run[0].Input != "weather in Paris?" || run[0].Output != "It is sunny" ||
		run[0].Attrs[trace.AttrAgentID] != "researcher" || run[0].Attrs["iterations"] != 2 || run[0].Attrs["tool_calls"] != 1 {
		t.Fatalf("agent span = %+v", run)
	}
	it1 := find(spans, trace.KindInternal, "iteration 1")[0]
	it2 := find(spans, trace.KindInternal, "iteration 2")[0]
	if it1.ParentID != run[0].SpanID || it1.Attrs["action"] != "weather" || it1.Events[0].Name != "thought" ||
		it1.Events[0].Attrs["text"] != "I should check the weather." {
		t.Fatalf("iteration 1 = %+v", it1)
	}
	if it2.Events[0].Name != "final_answer" {
		t.Fatalf("iteration 2 events = %+v", it2.Events)
	}
	llmSpans := find(spans, trace.KindLLM, "")
	if len(llmSpans) != 2 || llmSpans[0].ParentID != it1.SpanID || llmSpans[1].ParentID != it2.SpanID {
		t.Fatalf("llm spans = %+v", llmSpans)
	}
	for _, s := range llmSpans {
		if a := s.Attrs; a[trace.AttrTokensIn] != nil || a[trace.AttrTokensOut] != nil || a["tokens_total"] != nil || a[trace.AttrCostUSD] != nil {
			t.Fatalf("plain LLM supplied no measurements: %v", a)
		}
	}
	tool := find(spans, trace.KindTool, "weather")
	if len(tool) != 1 || tool[0].ParentID != it1.SpanID || tool[0].Output != "sunny" || tool[0].Input != `{"city":"Paris"}` ||
		tool[0].Attrs[trace.AttrTool] != "weather" {
		t.Fatalf("tool span = %+v", tool)
	}
	if inner := find(spans, trace.KindInternal, "http.get"); len(inner) != 1 || inner[0].ParentID != tool[0].SpanID {
		t.Fatal("work inside the tool must nest under the tool span")
	}

	// A self-tracing LLM (the gateway) gets no extra llm wrapper.
	ctx2, root := trace.Start(trace.WithRecorder(context.Background(), store), trace.KindJob, "j")
	_, _ = agent.New(&replyLLM{self: true}, nil).Run(ctx2, "hi")
	root.End(nil)
	if n := len(find(spansOf(t, store, root.TraceID), trace.KindLLM, "")); n != 0 {
		t.Fatalf("self-tracing LLM wrapped %d times", n)
	}
}

func TestTrace_ToolErrorAndRouting(t *testing.T) {
	store := trace.NewMemoryStore(10)
	ctx, root := trace.Start(trace.WithRecorder(context.Background(), store), trace.KindHTTP, "req")

	// Unknown tool: the tool span fails, the run still recovers.
	a := agent.New(&replyLLM{replies: []string{`{"action":"nope","action_input":"x"}`}}, nil, agent.WithID("a"))
	sup := agent.NewSupervisor(nil, agent.NewKeywordRouter().AddKeywords("billing", "invoice")).
		AddAgent("billing", a).AddAgent("support", agent.New(&replyLLM{}, nil, agent.WithID("support")))
	if _, err := sup.Run(ctx, "my invoice is wrong"); err != nil {
		t.Fatal(err)
	}

	team := agent.NewTeam(nil).AddAgent("x", agent.New(&replyLLM{}, nil, agent.WithID("x"))).AddAgent("y", agent.New(&replyLLM{}, nil, agent.WithID("y")))
	team.RunAll(ctx, "both")

	seq := agent.New(&replyLLM{}, nil, agent.WithID("seq"))
	net := network.New(network.Config[struct{}]{Name: "n1", Agents: []*agent.Agent{seq}, Router: network.NewSequentialRouter[struct{}](seq)})
	if _, err := net.Run(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	root.End(nil)

	spans := spansOf(t, store, root.TraceID)
	supSpan := find(spans, trace.KindAgent, "supervisor")[0]
	if supSpan.Attrs["routed_to"] != "billing" || supSpan.Events[0].Name != "route" {
		t.Fatalf("supervisor = %+v", supSpan)
	}
	billing := find(spans, trace.KindAgent, "a")[0]
	if billing.ParentID != supSpan.SpanID {
		t.Fatal("routed agent not under supervisor")
	}
	if tool := find(spans, trace.KindTool, "nope"); len(tool) != 1 || tool[0].Status != trace.StatusError {
		t.Fatalf("unknown tool span = %+v", tool)
	}
	teamSpan := find(spans, trace.KindAgent, "team")[0]
	for _, n := range []string{"x", "y"} {
		if s := find(spans, trace.KindAgent, n); len(s) != 1 || s[0].ParentID != teamSpan.SpanID {
			t.Fatalf("team member %s not nested", n)
		}
	}
	netSpan := find(spans, trace.KindAgent, "network n1")[0]
	if s := find(spans, trace.KindAgent, "seq"); len(s) != 1 || s[0].ParentID != netSpan.SpanID || netSpan.Events[0].Name != "route" {
		t.Fatalf("network = %+v", netSpan)
	}
}
