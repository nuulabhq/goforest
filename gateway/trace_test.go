package gateway_test

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/gateway"
	"github.com/nuulabhq/goforest/trace"
)

// usageLLM is a ToolLLM + ToolStreamer stub reporting token usage.
type usageLLM struct {
	reply string
	err   error
}

func (u *usageLLM) Generate(ctx context.Context, p string, _ ...core.Option) (string, error) {
	return u.reply, u.err
}
func (u *usageLLM) GenerateChat(ctx context.Context, m []core.Message, _ ...core.Option) (string, error) {
	return u.reply, u.err
}
func (u *usageLLM) Stream(ctx context.Context, p string, _ ...core.Option) (<-chan string, error) {
	return nil, errors.New("no")
}
func (u *usageLLM) StreamChat(ctx context.Context, m []core.Message, _ ...core.Option) (<-chan string, error) {
	return nil, errors.New("no")
}
func (u *usageLLM) GenerateWithTools(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	if u.err != nil {
		return nil, u.err
	}
	return &core.ModelResponse{Text: u.reply, FinishReason: "stop", Usage: core.Usage{InputTokens: 300, OutputTokens: 200, TotalTokens: 500}}, nil
}
func (u *usageLLM) StreamWithTools(ctx context.Context, req core.ModelRequest) (<-chan core.ModelStreamEvent, error) {
	if u.err != nil {
		return nil, u.err
	}
	ch := make(chan core.ModelStreamEvent, 3)
	ch <- core.ModelStreamEvent{TextDelta: "he"}
	ch <- core.ModelStreamEvent{TextDelta: "llo"}
	ch <- core.ModelStreamEvent{Response: &core.ModelResponse{Text: "hello", Usage: core.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15}}}
	close(ch)
	return ch, nil
}

type usageEmbedder struct{}

func (usageEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	return [][]float32{{1}}, nil
}
func (usageEmbedder) EmbedQuery(ctx context.Context, q string) ([]float32, error) {
	return []float32{1}, nil
}
func (usageEmbedder) EmbedWithUsage(ctx context.Context, req core.EmbeddingRequest) (*core.EmbeddingResponse, error) {
	return &core.EmbeddingResponse{Embeddings: [][]float32{{1}}, Usage: core.Usage{InputTokens: 4, TotalTokens: 4}}, nil
}

func newTracedGateway() *gateway.Gateway {
	return gateway.New(gateway.Config{
		CooldownDuration: time.Minute,
		Providers: []gateway.ProviderConfig{
			{Name: "alpha", APIKey: "k", Priority: 10, Factory: func(model, key string) core.LLM {
				return &usageLLM{err: errors.New("503 overloaded")}
			}},
			{Name: "beta", BYOKKey: "user-key", CostPer1K: 0.002, Priority: 1,
				Factory:         func(model, key string) core.LLM { return &usageLLM{reply: "hi from beta"} },
				EmbedderFactory: func(model, key string) core.Embedder { return usageEmbedder{} }},
		},
	})
}

func llmSpans(spans []trace.SpanData) []trace.SpanData {
	var out []trace.SpanData
	for _, s := range spans {
		if s.Kind == trace.KindLLM {
			out = append(out, s)
		}
	}
	return out
}

func TestTrace_OneLLMSpanPerAttempt(t *testing.T) {
	store := trace.NewMemoryStore(10)
	ctx, parent := trace.Start(trace.WithRecorder(context.Background(), store), trace.KindAgent, "caller")
	gw := newTracedGateway()
	rm := gw.Model("m1")
	if !trace.TracesLLM(rm) {
		t.Fatal("RoutedModel must declare it traces itself")
	}

	res, err := rm.GenerateWithTools(ctx, core.ModelRequest{Messages: []core.ChatMessage{{Role: core.RoleUser, Content: "hey"}}})
	if err != nil || res.Text != "hi from beta" {
		t.Fatalf("generate: %v %+v", err, res)
	}
	parent.End(nil)

	spans, _ := store.Trace(parent.TraceID)
	llm := llmSpans(spans)
	if len(llm) != 2 {
		t.Fatalf("want 2 llm spans (one per attempt), got %d", len(llm))
	}
	failed, ok := llm[0], llm[1]
	if failed.Name != "alpha/m1" || failed.Status != trace.StatusError || failed.ParentID != parent.SpanID ||
		failed.Attrs[trace.AttrAttempt] != 1 || failed.Attrs["cooldown_until"] == nil || failed.Attrs[trace.AttrError] != "503 overloaded" {
		t.Fatalf("failed attempt = %+v", failed)
	}
	if len(failed.Events) != 1 || failed.Events[0].Name != "failover" || failed.Events[0].Attrs["to"] != "beta/m1" {
		t.Fatalf("failover event = %+v", failed.Events)
	}
	a := ok.Attrs
	if ok.Status != trace.StatusOK || a[trace.AttrProvider] != "beta" || a[trace.AttrModel] != "m1" || a["byok"] != true ||
		a[trace.AttrTokensIn] != 300 || a[trace.AttrTokensOut] != 200 || math.Abs(a[trace.AttrCostUSD].(float64)-0.001) > 1e-12 ||
		a[trace.AttrLatencyMs] == nil || a["operation"] != "chat" || ok.Output != "hi from beta" || ok.Input == "" {
		t.Fatalf("ok attempt = %+v", ok)
	}
	var sawParentEvent bool
	for _, s := range spans {
		if s.SpanID == parent.SpanID {
			for _, e := range s.Events {
				sawParentEvent = sawParentEvent || e.Name == "gateway.failover"
			}
		}
	}
	if !sawParentEvent {
		t.Fatal("caller span has no gateway.failover event")
	}

	// alpha is now cooling down: it is tried last and marked.
	ctx2, p2 := trace.Start(trace.WithRecorder(context.Background(), store), trace.KindAgent, "again")
	_, _ = rm.GenerateWithTools(ctx2, core.ModelRequest{})
	p2.End(nil)
	s2, _ := store.Trace(p2.TraceID)
	if l := llmSpans(s2); len(l) != 1 || l[0].Name != "beta/m1" {
		t.Fatalf("cooldown ordering: %+v", l)
	}
}

func TestTrace_StreamAndEmbedSpans(t *testing.T) {
	store := trace.NewMemoryStore(10)
	ctx, parent := trace.Start(trace.WithRecorder(context.Background(), store), trace.KindAgent, "caller")
	gw := gateway.New(gateway.Config{Providers: []gateway.ProviderConfig{{Name: "beta", APIKey: "k", CostPer1K: 1,
		Factory:         func(model, key string) core.LLM { return &usageLLM{reply: "x"} },
		EmbedderFactory: func(model, key string) core.Embedder { return usageEmbedder{} }}}})

	events, err := gw.Model("m1").StreamWithTools(ctx, core.ModelRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for range events {
	}
	if _, err := gw.EmbeddingModel("e1").EmbedWithUsage(ctx, core.EmbeddingRequest{Texts: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	parent.End(nil)

	spans, _ := store.Trace(parent.TraceID)
	llm := llmSpans(spans)
	if len(llm) != 2 {
		t.Fatalf("want stream + embed spans, got %d", len(llm))
	}
	st := llm[0]
	if st.Status != trace.StatusOK || st.Attrs["operation"] != "stream" || st.Attrs[trace.AttrTokensOut] != 5 ||
		st.Attrs["ttft_ms"] == nil || st.Output != "hello" || st.Attrs[trace.AttrCostUSD] != 0.015 {
		t.Fatalf("stream span = %+v", st)
	}
	if em := llm[1]; em.Attrs["operation"] != "embed" || em.Attrs[trace.AttrTokensIn] != 4 || em.Status != trace.StatusOK {
		t.Fatalf("embed span = %+v", em)
	}
}
