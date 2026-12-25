package ai

import (
	"context"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

type keywordEmbedder struct{}

func (keywordEmbedder) vec(text string) []float32 {
	t := strings.ToLower(text)
	var v [3]float32
	if strings.Contains(t, "weather") || strings.Contains(t, "forecast") {
		v[0] = 1
	}
	if strings.Contains(t, "sql") || strings.Contains(t, "database") {
		v[1] = 1
	}
	if strings.Contains(t, "email") || strings.Contains(t, "mail") {
		v[2] = 1
	}
	if v == [3]float32{} {
		v[0] = 0.01
	}
	return v[:]
}

func (k keywordEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, s := range texts {
		out[i] = k.vec(s)
	}
	return out, nil
}

func (k keywordEmbedder) EmbedQuery(_ context.Context, q string) ([]float32, error) {
	return k.vec(q), nil
}

type captureToolLLM struct {
	lastReq core.ModelRequest
	reply   string
}

func (c *captureToolLLM) Generate(context.Context, string, ...core.Option) (string, error) {
	return c.reply, nil
}
func (c *captureToolLLM) GenerateChat(context.Context, []core.Message, ...core.Option) (string, error) {
	return c.reply, nil
}
func (c *captureToolLLM) Stream(context.Context, string, ...core.Option) (<-chan string, error) {
	ch := make(chan string)
	close(ch)
	return ch, nil
}
func (c *captureToolLLM) StreamChat(context.Context, []core.Message, ...core.Option) (<-chan string, error) {
	ch := make(chan string)
	close(ch)
	return ch, nil
}
func (c *captureToolLLM) GenerateWithTools(_ context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	c.lastReq = req
	return &core.ModelResponse{Text: c.reply}, nil
}

func TestDynamicContextAndDynamicTools(t *testing.T) {
	reg := tools.NewRegistry()
	for _, spec := range [][2]string{
		{"get_weather", "Fetch current weather and forecast"},
		{"run_sql", "Query a SQL database table"},
		{"send_email", "Send an email message"},
		{"audit_log", "Record an audit trail entry"},
	} {
		_ = reg.Register(tools.Build(spec[0]).Description(spec[1]).Handler(func(context.Context, string) (string, error) {
			return "ok", nil
		}).Create())
	}

	model := &captureToolLLM{reply: "done"}
	agent := NewToolLoopAgent(ToolLoopConfig{
		Model:        model,
		Instructions: "Base system prompt.",
		Tools:        reg,
		DynamicContext: &DynamicContextConfig{
			TopK: 2,
			Retriever: ContextRetrieverFunc(func(_ context.Context, query string, topK int) ([]ContextChunk, error) {
				return []ContextChunk{{Source: "docs/sql.md", Text: "Use parameterized SQL queries.", Score: 0.95}}, nil
			}),
		},
		DynamicTools: &DynamicToolsConfig{
			Embedder: keywordEmbedder{},
			TopK:     1,
			Pinned:   []string{"audit_log"},
		},
	})

	res, err := agent.Generate(context.Background(), "Run a SQL query on the database")
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if res.Text != "done" {
		t.Fatalf("text = %q", res.Text)
	}
	if model.lastReq.System != "Base system prompt." || len(model.lastReq.Messages) != 2 || model.lastReq.Messages[0].Role != core.RoleUser || !strings.Contains(model.lastReq.Messages[0].Content, "Use parameterized SQL queries.") {
		t.Fatalf("dynamic context must be untrusted evidence: %+v", model.lastReq)
	}
	names := map[string]bool{}
	for _, td := range model.lastReq.Tools {
		names[td.Name] = true
	}
	if !names["run_sql"] || !names["audit_log"] || len(names) != 2 {
		t.Fatalf("expected only run_sql + pinned audit_log, got %v", names)
	}
}

func TestCompactMessages(t *testing.T) {
	msgs := []core.ChatMessage{
		{Role: core.RoleSystem, Content: "You are helpful."},
	}
	for i := 0; i < 10; i++ {
		msgs = append(msgs,
			core.ChatMessage{Role: core.RoleUser, Content: strings.Repeat("user turn details ", 15)},
			core.ChatMessage{Role: core.RoleAssistant, Content: strings.Repeat("assistant answer ", 15)},
		)
	}

	summarizer := &captureToolLLM{reply: "User discussed 10 items and agreed on plan X."}
	compacted, changed := CompactMessages(context.Background(), msgs, CompactionConfig{
		MaxTokens:  200,
		KeepRecent: 4,
		Summarizer: summarizer,
	})
	if !changed {
		t.Fatal("expected compaction to trigger")
	}
	if len(compacted) != 6 { // 1 leading system + 1 untrusted summary + 4 recent
		t.Fatalf("compacted len = %d, want 6", len(compacted))
	}
	if compacted[0].Content != "You are helpful." {
		t.Fatalf("lost leading system prompt: %q", compacted[0].Content)
	}
	if compacted[1].Role != core.RoleUser || !strings.Contains(compacted[1].Content, "agreed on plan X") {
		t.Fatalf("missing summary message: %q", compacted[1].Content)
	}
}
