package ai_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

type mockToolLLM struct {
	mu        sync.Mutex
	responses []*core.ModelResponse
	reqs      []core.ModelRequest
	idx       int
	streamOut []string
}

func (m *mockToolLLM) Generate(ctx context.Context, prompt string, opts ...core.Option) (string, error) {
	return "ok", nil
}

func (m *mockToolLLM) GenerateChat(ctx context.Context, messages []core.Message, opts ...core.Option) (string, error) {
	return "ok", nil
}

func (m *mockToolLLM) Stream(ctx context.Context, prompt string, opts ...core.Option) (<-chan string, error) {
	return m.StreamChat(ctx, nil, opts...)
}

func (m *mockToolLLM) StreamChat(ctx context.Context, messages []core.Message, opts ...core.Option) (<-chan string, error) {
	ch := make(chan string, len(m.streamOut))
	for _, s := range m.streamOut {
		ch <- s
	}
	close(ch)
	return ch, nil
}

func (m *mockToolLLM) GenerateWithTools(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reqs = append(m.reqs, req)
	if m.idx >= len(m.responses) {
		return &core.ModelResponse{Text: "done", FinishReason: "stop"}, nil
	}
	r := m.responses[m.idx]
	m.idx++
	return r, nil
}

func TestGenerateObject_TypedSchema(t *testing.T) {
	type Recipe struct {
		Name        string   `json:"name" description:"Recipe title"`
		Ingredients []string `json:"ingredients"`
		Minutes     int      `json:"minutes"`
	}

	llm := &mockToolLLM{
		responses: []*core.ModelResponse{{
			Text:  `{"name":"Cookies","ingredients":["flour","sugar"],"minutes":25}`,
			Usage: core.Usage{InputTokens: 10, OutputTokens: 20, TotalTokens: 30},
		}},
	}

	res, err := ai.GenerateObject[Recipe](context.Background(), ai.GenerateObjectRequest[Recipe]{
		Model:  llm,
		Prompt: "Give me a cookie recipe",
	})
	if err != nil {
		t.Fatalf("GenerateObject failed: %v", err)
	}
	if res.Object.Name != "Cookies" || res.Object.Minutes != 25 || len(res.Object.Ingredients) != 2 {
		t.Fatalf("unexpected decoded object: %+v", res.Object)
	}
	if res.Usage.TotalTokens != 30 {
		t.Fatalf("expected 30 total tokens, got %d", res.Usage.TotalTokens)
	}
	if llm.reqs[0].ResponseFormat == nil || llm.reqs[0].ResponseFormat.Type != "json_schema" {
		t.Fatalf("expected json_schema ResponseFormat, got %+v", llm.reqs[0].ResponseFormat)
	}
}

func TestToolLoopAgent_PrepareStepStopWhenAndApproval(t *testing.T) {
	reg := tools.NewRegistry()
	_ = reg.Register(tools.Build("get_weather").
		Description("Get weather").
		Param("city", "string", "City").
		Handler(func(ctx context.Context, input string) (string, error) {
			return "72F sunny", nil
		}).Create())
	_ = reg.Register(tools.Build("send_payment").
		Description("Send payment").
		Param("amount", "number", "USD").
		Handler(func(ctx context.Context, input string) (string, error) {
			return "paid $50", nil
		}).Create())

	llm := &mockToolLLM{
		responses: []*core.ModelResponse{
			{
				ToolCalls: []core.ToolCall{{
					ID:        "tc_1",
					Name:      "get_weather",
					Arguments: json.RawMessage(`{"city":"Tokyo"}`),
				}},
				Usage: core.Usage{TotalTokens: 15},
			},
			{
				ToolCalls: []core.ToolCall{{
					ID:        "tc_2",
					Name:      "send_payment",
					Arguments: json.RawMessage(`{"amount":50}`),
				}},
				Usage: core.Usage{TotalTokens: 15},
			},
			{
				Text:  "Weather is 72F and payment of $50 completed.",
				Usage: core.Usage{TotalTokens: 20},
			},
		},
	}

	var preparedSteps []int
	ag := ai.NewToolLoopAgent(ai.ToolLoopConfig{
		Model:        llm,
		Instructions: "Helpful assistant",
		Tools:        reg,
		StopWhen:     []ai.StopCondition{ai.StepCountIs(10)},
		PrepareStep: func(ctx context.Context, info ai.PrepareStepContext) ai.PrepareStepResult {
			preparedSteps = append(preparedSteps, info.StepNumber)
			if info.StepNumber == 0 {
				return ai.PrepareStepResult{
					ToolChoice: &core.ToolChoice{Type: core.ToolChoiceSpecific, ToolName: "get_weather"},
				}
			}
			return ai.PrepareStepResult{}
		},
	}).RequireApproval("send_payment")

	paused, err := ag.Generate(context.Background(), "Check Tokyo weather then pay $50")
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if paused.StoppedBy != "approval" || len(paused.PendingApprovals) != 1 {
		t.Fatalf("expected pause for approval, got stoppedBy=%q pending=%d", paused.StoppedBy, len(paused.PendingApprovals))
	}
	if paused.PendingApprovals[0].ToolCall.Name != "send_payment" {
		t.Fatalf("expected send_payment pending approval, got %q", paused.PendingApprovals[0].ToolCall.Name)
	}

	resumed, err := ag.ApproveAndResume(context.Background(), paused, map[string]bool{"tc_2": true})
	if err != nil {
		t.Fatalf("ApproveAndResume failed: %v", err)
	}
	if resumed.StoppedBy != "completed" || resumed.Text == "" {
		t.Fatalf("expected completed run after approval, got %+v", resumed)
	}
	if len(preparedSteps) != 3 {
		t.Fatalf("expected PrepareStep called 3 times, got %v", preparedSteps)
	}
}

func TestStreamObject_Incremental(t *testing.T) {
	type Item struct {
		Title string `json:"title"`
	}
	llm := &mockToolLLM{
		streamOut: []string{`{"title":`, `"Forest"}`},
	}
	streamRes, err := ai.StreamObject[Item](context.Background(), ai.GenerateObjectRequest[Item]{
		Model:  llm,
		Prompt: "title",
	})
	if err != nil {
		t.Fatalf("StreamObject failed: %v", err)
	}
	var partials []Item
	for p := range streamRes.PartialStream {
		partials = append(partials, p)
	}
	final, err := streamRes.Wait()
	if err != nil {
		t.Fatalf("Wait failed: %v", err)
	}
	if final.Object.Title != "Forest" || len(partials) == 0 {
		t.Fatalf("unexpected stream object result: final=%+v partials=%v", final, partials)
	}
}

type mockEmbedder struct{}

func (m *mockEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = []float32{float32(i + 1), 0}
	}
	return out, nil
}

func (m *mockEmbedder) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	return []float32{1, 0}, nil
}

func TestEmbedAndCosineSimilarity(t *testing.T) {
	emb := &mockEmbedder{}
	r1, err := ai.Embed(context.Background(), ai.EmbedRequest{Model: emb, Value: "hello"})
	if err != nil || len(r1.Embedding) != 2 {
		t.Fatalf("Embed failed: %v", err)
	}
	rMany, err := ai.EmbedMany(context.Background(), ai.EmbedManyRequest{Model: emb, Values: []string{"a", "b"}})
	if err != nil || len(rMany.Embeddings) != 2 {
		t.Fatalf("EmbedMany failed: %v", err)
	}
	sim := ai.CosineSimilarity(r1.Embedding, []float32{1, 0})
	if sim < 0.999 {
		t.Fatalf("expected cosine similarity ~1.0, got %f", sim)
	}
}
