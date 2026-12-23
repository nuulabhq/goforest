package gateway_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/gateway"
	"github.com/nuulabhq/goforest/llm/anthropic"
	"github.com/nuulabhq/goforest/llm/gemini"
	"github.com/nuulabhq/goforest/llm/openai"
)

// recordingFactory returns a stub whose reply names the provider and model,
// and records every model the gateway asked for.
type recordingFactory struct {
	mu     sync.Mutex
	models []string
}

func (r *recordingFactory) factory(name string, err error) gateway.ProviderFactory {
	return func(model, key string) core.LLM {
		r.mu.Lock()
		r.models = append(r.models, name+":"+model)
		r.mu.Unlock()
		return &stubProviderLLM{reply: name + ":" + model, err: err}
	}
}

func candidates(rm *gateway.RoutedModel) []string {
	var out []string
	for _, c := range rm.Candidates() {
		out = append(out, c.Provider+"/"+c.Model)
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestNew_RegistersVercelFromConfig(t *testing.T) {
	gw := gateway.New(gateway.Config{GatewayAPIKey: "vk"})
	ps := gw.Providers()
	if len(ps) != 1 || ps[0].Name != "vercel" || ps[0].BaseURL != gateway.DefaultVercelGatewayURL {
		t.Fatalf("providers=%+v", ps)
	}
	got := candidates(gw.Model("anthropic/claude-sonnet-5-5"))
	if !equal(got, []string{"vercel/anthropic/claude-sonnet-5-5"}) {
		t.Fatalf("candidates=%v", got)
	}
	gw2 := gateway.New(gateway.Config{GatewayAPIKey: "vk", GatewayURL: "https://example.test/v1"})
	if gw2.Providers()[0].BaseURL != "https://example.test/v1" {
		t.Fatalf("GatewayURL ignored: %+v", gw2.Providers())
	}
}

func TestBareAndDefaultSpecs_DeterministicPriorityOrder(t *testing.T) {
	rf := &recordingFactory{}
	gw := gateway.New(gateway.Config{
		GatewayAPIKey: "vk",
		Providers: []gateway.ProviderConfig{
			{Name: "zeta", APIKey: "k", Factory: rf.factory("zeta", nil)},
			{Name: "alpha", APIKey: "k", Factory: rf.factory("alpha", nil), DefaultModels: map[string]string{"default": "alpha-1", "fast": "alpha-mini"}},
			{Name: "openai", APIKey: "k", Priority: 5, Factory: rf.factory("openai", nil)},
		},
	})
	// zeta has no default model, so it is skipped for "default".
	want := []string{"openai/" + openai.DefaultModel, "alpha/alpha-1", "vercel/openai/" + openai.DefaultModel}
	for i := 0; i < 20; i++ {
		for _, spec := range []string{"", "default", "DEFAULT"} {
			if got := candidates(gw.Model(spec)); !equal(got, want) {
				t.Fatalf("spec %q run %d: %v, want %v", spec, i, got, want)
			}
		}
	}
	// Unknown bare model: every provider, priority then name, aliases mapped.
	if got := candidates(gw.Model("fast")); !equal(got, []string{"alpha/alpha-mini"}) {
		t.Fatalf("alias: %v", got)
	}
	if got := candidates(gw.Model("mystery")); !equal(got, []string{"openai/mystery", "alpha/mystery", "zeta/mystery", "vercel/mystery"}) {
		t.Fatalf("bare: %v", got)
	}
	// Model families go to their owner (and the vercel proxy).
	if got := candidates(gw.Model("gpt-5")); !equal(got, []string{"openai/gpt-5", "vercel/openai/gpt-5"}) {
		t.Fatalf("family: %v", got)
	}

	out, err := gw.Model("default").Generate(context.Background(), "hi")
	if err != nil || out != "openai:"+openai.DefaultModel {
		t.Fatalf("out=%q err=%v", out, err)
	}
	for _, m := range rf.models {
		if m == "openai:default" || m == "alpha:default" {
			t.Fatalf("literal \"default\" sent upstream: %v", rf.models)
		}
	}

	if p, m, err := gw.ResolveModel(""); err != nil || p != "openai" || m != openai.DefaultModel {
		t.Fatalf("ResolveModel = %s %s %v", p, m, err)
	}
	if got := gw.DefaultModel("anthropic"); got != anthropic.DefaultModel {
		t.Fatalf("DefaultModel(anthropic)=%q", got)
	}
	if got := gw.DefaultModel("alpha"); got != "alpha-1" {
		t.Fatalf("DefaultModel(alpha)=%q", got)
	}
	if got := candidates(gw.Model("openai/default")); !equal(got, []string{"openai/" + openai.DefaultModel, "vercel/openai/" + openai.DefaultModel}) {
		t.Fatalf("provider/default: %v", got)
	}
	if !gateway.IsDefaultModel("") || !gateway.IsDefaultModel("openai/default") || gateway.IsDefaultModel("gpt-4o") {
		t.Fatal("IsDefaultModel")
	}
}

func TestFallbacksStayAfterPrimaryWithOrder(t *testing.T) {
	gw := gateway.New(gateway.Config{Providers: []gateway.ProviderConfig{
		{Name: "openai", APIKey: "k"}, {Name: "anthropic", APIKey: "k"},
	}})
	rm := gw.Model("openai/gpt-x", gateway.RoutingOptions{
		Order:     []string{"anthropic", "openai"},
		Fallbacks: []string{"anthropic/claude-x"},
	})
	if got := candidates(rm); !equal(got, []string{"openai/gpt-x", "anthropic/claude-x"}) {
		t.Fatalf("fallback jumped ahead of primary: %v", got)
	}
}

type usageStreamLLM struct {
	stubProviderLLM
}

func (u *usageStreamLLM) StreamWithTools(ctx context.Context, req core.ModelRequest) (<-chan core.ModelStreamEvent, error) {
	ch := make(chan core.ModelStreamEvent, 2)
	ch <- core.ModelStreamEvent{TextDelta: "hi"}
	ch <- core.ModelStreamEvent{Response: &core.ModelResponse{Text: "hi", Usage: core.Usage{TotalTokens: 7}}}
	close(ch)
	return ch, nil
}

func TestUsageRecordedForAllCalls(t *testing.T) {
	gw := gateway.New(gateway.Config{Providers: []gateway.ProviderConfig{{
		Name: "p", APIKey: "k", CostPer1K: 1,
		Factory: func(model, key string) core.LLM { return &usageStreamLLM{stubProviderLLM{reply: "ok"}} },
	}}})
	m := gw.Model("p/m")
	ctx := context.Background()
	if _, err := m.Generate(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.GenerateChat(ctx, []core.Message{{Role: core.RoleUser, Content: "x"}}); err != nil {
		t.Fatal(err)
	}
	ch, err := m.StreamChat(ctx, []core.Message{{Role: core.RoleUser, Content: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	st := gw.Stats()["p"]
	// Generate + GenerateChat report 10 each (stub GenerateWithTools), stream 7.
	if st.TotalTokens != 27 || st.Successes != 3 || st.EstimatedCostUSD == 0 {
		t.Fatalf("stats=%+v", st)
	}
}

type stubEmbedder struct {
	err   error
	model string
}

func (s *stubEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if s.err != nil {
		return nil, s.err
	}
	out := make([][]float32, len(texts))
	for i := range out {
		out[i] = []float32{1, 2}
	}
	return out, nil
}

func (s *stubEmbedder) EmbedQuery(ctx context.Context, q string) ([]float32, error) {
	v, err := s.Embed(ctx, []string{q})
	if err != nil {
		return nil, err
	}
	return v[0], nil
}

func TestEmbeddings_FailoverAndModelResolution(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	embFactory := func(name string, err error) gateway.EmbedderFactory {
		return func(model, key string) core.Embedder {
			mu.Lock()
			asked = append(asked, name+":"+model)
			mu.Unlock()
			return &stubEmbedder{err: err, model: model}
		}
	}
	gw := gateway.New(gateway.Config{Providers: []gateway.ProviderConfig{
		{Name: "openai", APIKey: "k", Priority: 2, EmbedderFactory: embFactory("openai", errors.New("503"))},
		{Name: "anthropic", APIKey: "k", Priority: 1},
		{Name: "google", APIKey: "k", EmbedderFactory: embFactory("google", nil)},
	}})

	var _ core.Embedder = gw.EmbeddingModel("")
	res, err := gw.EmbeddingModel("").EmbedWithUsage(context.Background(), core.EmbeddingRequest{Texts: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Provider != "google" || res.Model != gemini.DefaultEmbeddingModel || len(res.Embeddings) != 2 {
		t.Fatalf("res=%+v", res)
	}
	want := []string{"openai:" + openai.DefaultEmbeddingModel, "google:" + gemini.DefaultEmbeddingModel}
	if !equal(asked, want) {
		t.Fatalf("asked=%v want %v (anthropic must be skipped)", asked, want)
	}
	st := gw.Stats()
	if st["openai"].Failures != 1 || st["google"].Successes != 1 || st["anthropic"].Requests != 0 {
		t.Fatalf("stats=%+v", st)
	}

	asked = nil
	if _, err := gw.EmbeddingModel("google/text-embedding-004").Embed(context.Background(), []string{"x"}); err != nil {
		t.Fatal(err)
	}
	if !equal(asked, []string{"google:text-embedding-004"}) {
		t.Fatalf("explicit embedding model: %v", asked)
	}

	// A chat RoutedModel embeds with the provider's default embedding model.
	asked = nil
	if _, err := gw.Model("google/gemini-3-flash-preview").EmbedQuery(context.Background(), "q"); err != nil {
		t.Fatal(err)
	}
	if !equal(asked, []string{"google:" + gemini.DefaultEmbeddingModel}) {
		t.Fatalf("chat model embed: %v", asked)
	}

	if _, err := gw.EmbeddingModel("anthropic/whatever").Embed(context.Background(), []string{"x"}); err == nil {
		t.Fatal("expected error for provider without embeddings")
	}
}

func TestBuiltinProvidersImplementEmbedder(t *testing.T) {
	gw := gateway.New(gateway.Config{Providers: []gateway.ProviderConfig{{Name: "openai", APIKey: "k"}, {Name: "gemini", APIKey: "k"}}})
	got := candidates(gw.EmbeddingModel("default"))
	if !equal(got, []string{"google/" + gemini.DefaultEmbeddingModel, "openai/" + openai.DefaultEmbeddingModel}) {
		t.Fatalf("embedding candidates=%v", got)
	}
}
