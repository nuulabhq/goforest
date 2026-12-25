package ai_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/eval"
	"github.com/nuulabhq/goforest/tools"
	"github.com/nuulabhq/goforest/trace"
)

func traceSpans(t *testing.T, store *trace.MemoryStore, id string) []trace.SpanData {
	t.Helper()
	s, ok := store.Trace(id)
	if !ok {
		t.Fatal("trace missing")
	}
	return s
}

func spansNamed(spans []trace.SpanData, kind trace.Kind, name string) []trace.SpanData {
	var out []trace.SpanData
	for _, s := range spans {
		if s.Kind == kind && (name == "" || s.Name == name) {
			out = append(out, s)
		}
	}
	return out
}

func addRegistry(t *testing.T) *tools.Registry {
	reg := tools.NewRegistry()
	if err := reg.Register(tools.Build("add").Description("add").Param("a", "number", "a").
		Handler(func(ctx context.Context, in string) (string, error) { return "3", nil }).Create()); err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestTrace_GenerateTextTree(t *testing.T) {
	store := trace.NewMemoryStore(10)
	ctx, root := trace.Start(trace.WithRecorder(context.Background(), store), trace.KindStep, "summarize")
	llm := &mockToolLLM{responses: []*core.ModelResponse{
		{ToolCalls: []core.ToolCall{{ID: "c1", Name: "add", Arguments: json.RawMessage(`{"a":1}`)}}, FinishReason: "tool_calls",
			Usage: core.Usage{InputTokens: 10, OutputTokens: 2, TotalTokens: 12, CacheReadTokens: 4, CacheWriteTokens: 2, ReasoningTokens: 1}, Provider: "openai", Model: "gpt-x"},
		{Text: "the answer is 3", FinishReason: "stop", Usage: core.Usage{InputTokens: 20, OutputTokens: 5, TotalTokens: 25}},
	}}
	res, err := ai.GenerateText(ctx, ai.GenerateTextRequest{Model: llm, Prompt: "1+2?", Tools: addRegistry(t)})
	if err != nil || res.Text != "the answer is 3" {
		t.Fatalf("generate: %v %+v", err, res)
	}
	root.End(nil)

	spans := traceSpans(t, store, root.TraceID)
	run := spansNamed(spans, trace.KindAgent, "ai.generate")
	if len(run) != 1 || run[0].ParentID != root.SpanID || run[0].Attrs[trace.AttrTokensIn] != 30 || run[0].Attrs["steps"] != 2 ||
		run[0].Attrs["stopped_by"] != "completed" || run[0].Input != "1+2?" || run[0].Output != "the answer is 3" {
		t.Fatalf("run span = %+v", run)
	}
	s1 := spansNamed(spans, trace.KindInternal, "ai.step 1")[0]
	s2 := spansNamed(spans, trace.KindInternal, "ai.step 2")[0]
	if s1.ParentID != run[0].SpanID || s1.Attrs["tool_calls"] != 1 || s2.Attrs[trace.AttrTokensOut] != 5 {
		t.Fatalf("steps = %+v / %+v", s1, s2)
	}
	llmSpans := spansNamed(spans, trace.KindLLM, "")
	if len(llmSpans) != 2 || llmSpans[0].ParentID != s1.SpanID || llmSpans[0].Attrs[trace.AttrProvider] != "openai" ||
		llmSpans[0].Attrs[trace.AttrModel] != "gpt-x" || llmSpans[0].Attrs[trace.AttrTokensIn] != 10 {
		t.Fatalf("llm spans = %+v", llmSpans)
	}
	meta := trace.AIMetadataSpan(llmSpans[0]).Attrs
	if meta["llm.token_count.total"] != 12 || meta["gen_ai.usage.cache_read.input_tokens"] != 4 ||
		meta["gen_ai.usage.cache_creation.input_tokens"] != 2 || meta["gen_ai.usage.reasoning.output_tokens"] != 1 {
		t.Fatalf("incomplete model usage: %v", meta)
	}
	for _, parent := range []trace.SpanData{run[0], s1, s2} {
		if trace.AIMetadataSpan(parent).Attrs[trace.AttrTokensIn] != nil {
			t.Fatal("model tokens counted again on a parent span")
		}
	}
	tool := spansNamed(spans, trace.KindTool, "add")
	if len(tool) != 1 || tool[0].ParentID != s1.SpanID || tool[0].Output != "3" || tool[0].Attrs["tool_call_id"] != "c1" {
		t.Fatalf("tool span = %+v", tool)
	}
}

func TestTrace_ApprovalStreamAndEmbed(t *testing.T) {
	store := trace.NewMemoryStore(10)
	ctx, root := trace.Start(trace.WithRecorder(context.Background(), store), trace.KindHTTP, "req")

	llm := &mockToolLLM{responses: []*core.ModelResponse{
		{ToolCalls: []core.ToolCall{{ID: "c9", Name: "add", Arguments: json.RawMessage(`{}`)}}},
		{Text: "ok"},
	}}
	agent := ai.NewToolLoopAgent(ai.ToolLoopConfig{Model: llm, Tools: addRegistry(t)}).RequireApproval("add")
	first, err := agent.Generate(ctx, "add please")
	if err != nil || first.StoppedBy != "approval" {
		t.Fatalf("first: %v %+v", err, first)
	}
	if _, err := agent.ApproveAndResume(ctx, first, map[string]bool{"c9": true}); err != nil {
		t.Fatal(err)
	}

	stream, err := ai.StreamText(ctx, ai.GenerateTextRequest{Model: &mockToolLLM{streamOut: []string{"a", "b"}}, Prompt: "s"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := ai.EmbedMany(ctx, ai.EmbedManyRequest{Model: &mockEmbedder{}, Values: []string{"x", "y"}}); err != nil {
		t.Fatal(err)
	}
	root.End(nil)

	spans := traceSpans(t, store, root.TraceID)
	gen := spansNamed(spans, trace.KindAgent, "ai.generate")
	if len(gen) != 2 || gen[0].Attrs["pending_approvals"] != 1 || gen[1].Attrs["resumed"] != true {
		t.Fatalf("generate spans = %+v", gen)
	}
	step := spansNamed(spans, trace.KindInternal, "ai.step 1")[0]
	if step.Events[0].Name != "approval.requested" || step.Events[0].Attrs[trace.AttrTool] != "add" {
		t.Fatalf("approval request event = %+v", step.Events)
	}
	var granted bool
	for _, s := range spans {
		if s.SpanID == root.SpanID {
			for _, e := range s.Events {
				granted = granted || e.Name == "approval.granted"
			}
		}
	}
	if !granted || len(spansNamed(spans, trace.KindTool, "add")) != 1 {
		t.Fatal("approved tool call not traced")
	}
	if st := spansNamed(spans, trace.KindAgent, "ai.stream"); len(st) != 1 || st[0].Output != "ab" {
		t.Fatalf("stream span = %+v", st)
	}
	emb := spansNamed(spans, trace.KindLLM, "embed")
	if len(emb) != 1 || emb[0].Attrs["inputs"] != 2 || emb[0].Attrs["operation"] != "embed" {
		t.Fatalf("embed span = %+v", emb)
	}
	// These chat, streaming, and embedding clients reported no measurements.
	// Parent summaries retain zero counts but cannot satisfy usage budgets.
	if gen[0].Attrs[trace.AttrTokensIn] != 0 || step.Attrs[trace.AttrTokensOut] != 0 {
		t.Fatal("missing parent usage summary")
	}
	for i, s := range spans {
		spans[i] = trace.AIMetadataSpan(s)
	}
	report, err := eval.EvaluateTrajectory(spans, eval.TrajectoryPolicy{MaxTokens: 100, MaxCostUSD: 1})
	if !errors.Is(err, eval.ErrTrajectoryFailed) || report.ModelCalls != 4 || report.MissingTokens != 4 || report.MissingCost != 4 {
		t.Fatalf("unreported model usage: %+v, %v", report, err)
	}
}
