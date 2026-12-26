package ai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

// scriptedStep is one model turn of a streamingLLM.
type scriptedStep struct {
	chunks []string
	resp   core.ModelResponse
}

// streamingLLM implements core.ToolStreamer with scripted per-step output.
type streamingLLM struct {
	mu    sync.Mutex
	steps []scriptedStep
	reqs  []core.ModelRequest
}

func (m *streamingLLM) next(req core.ModelRequest) scriptedStep {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reqs = append(m.reqs, req)
	if len(m.reqs) > len(m.steps) {
		return scriptedStep{chunks: []string{"done"}, resp: core.ModelResponse{Text: "done", FinishReason: "stop"}}
	}
	return m.steps[len(m.reqs)-1]
}

func (m *streamingLLM) requests() []core.ModelRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]core.ModelRequest(nil), m.reqs...)
}

func (m *streamingLLM) Generate(ctx context.Context, p string, o ...core.Option) (string, error) {
	return "", nil
}
func (m *streamingLLM) GenerateChat(ctx context.Context, msgs []core.Message, o ...core.Option) (string, error) {
	return "", nil
}
func (m *streamingLLM) Stream(ctx context.Context, p string, o ...core.Option) (<-chan string, error) {
	return nil, fmt.Errorf("unused")
}
func (m *streamingLLM) StreamChat(ctx context.Context, msgs []core.Message, o ...core.Option) (<-chan string, error) {
	return nil, fmt.Errorf("unused")
}

func (m *streamingLLM) GenerateWithTools(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	s := m.next(req)
	r := s.resp
	return &r, nil
}

func (m *streamingLLM) StreamWithTools(ctx context.Context, req core.ModelRequest) (<-chan core.ModelStreamEvent, error) {
	s := m.next(req)
	ch := make(chan core.ModelStreamEvent)
	go func() {
		defer close(ch)
		for _, c := range s.chunks {
			select {
			case ch <- core.ModelStreamEvent{TextDelta: c}:
			case <-ctx.Done():
				return
			}
		}
		r := s.resp
		if r.Text == "" {
			r.Text = strings.Join(s.chunks, "")
		}
		select {
		case ch <- core.ModelStreamEvent{Response: &r}:
		case <-ctx.Done():
		}
	}()
	return ch, nil
}

func manyChunks(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "x"
	}
	return out
}

func weatherRegistry(t *testing.T, executed *[]string, mu *sync.Mutex) *tools.Registry {
	t.Helper()
	reg := tools.NewRegistry()
	for _, name := range []string{"get_weather", "send_payment"} {
		name := name
		if err := reg.Register(tools.Build(name).
			Description(name).
			Param("x", "string", "x").
			Handler(func(ctx context.Context, input string) (string, error) {
				mu.Lock()
				*executed = append(*executed, name)
				mu.Unlock()
				return name + "-ok", nil
			}).Create()); err != nil {
			t.Fatal(err)
		}
	}
	return reg
}

// Bug 1: a consumer that reads only FullStream (or nothing) must not stall
// the producer, even far past the channel buffer sizes.
func TestStreamText_UnreadStreamsDoNotBlock(t *testing.T) {
	llm := &streamingLLM{steps: []scriptedStep{{chunks: manyChunks(2000), resp: core.ModelResponse{FinishReason: "stop"}}}}
	res, err := ai.StreamText(context.Background(), ai.GenerateTextRequest{Model: llm, Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()

	n := 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		for p := range res.FullStream {
			if p.Type == ai.StreamPartTextDelta {
				n++
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("FullStream stalled while TextStream/PartialObjectStream were unread")
	}
	final, err := res.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if n != 2000 || len(final.Text) != 2000 {
		t.Fatalf("got %d deltas, text len %d", n, len(final.Text))
	}
}

func TestStreamText_WaitWithoutReadingAndCloseReleasesGoroutines(t *testing.T) {
	before := runtime.NumGoroutine()
	for i := 0; i < 5; i++ {
		llm := &streamingLLM{steps: []scriptedStep{{chunks: manyChunks(1000)}}}
		res, err := ai.StreamText(context.Background(), ai.GenerateTextRequest{Model: llm, Prompt: "hi"})
		if err != nil {
			t.Fatal(err)
		}
		waitDone := make(chan struct{})
		go func() { _, _ = res.Wait(); close(waitDone) }()
		select {
		case <-waitDone:
		case <-time.After(5 * time.Second):
			t.Fatal("Wait blocked although no stream was read")
		}
		res.Close()
	}
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if g := runtime.NumGoroutine(); g > before+2 {
		t.Fatalf("goroutines leaked: before=%d after=%d", before, g)
	}
}

func TestStreamText_ContextCancelReleasesUnreadStreams(t *testing.T) {
	before := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	llm := &streamingLLM{steps: []scriptedStep{{chunks: manyChunks(1000)}}}
	res, err := ai.StreamText(ctx, ai.GenerateTextRequest{Model: llm, Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = res.Wait()
	cancel()
	for range res.TextStream { // closed after cancel, possibly early
	}
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > before+1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if g := runtime.NumGoroutine(); g > before+1 {
		t.Fatalf("goroutines leaked after cancel: before=%d after=%d", before, g)
	}
}

func TestStreamObject_WaitWithoutReadingPartials(t *testing.T) {
	type Item struct {
		Title string `json:"title"`
	}
	// Each chunk keeps the document valid JSON so a partial is emitted per chunk.
	var chunks []string
	chunks = append(chunks, `{"title":"a"}`)
	for i := 0; i < 300; i++ {
		chunks = append(chunks, " ")
	}
	llm := &mockToolLLM{streamOut: chunks}
	res, err := ai.StreamObject[Item](context.Background(), ai.GenerateObjectRequest[Item]{Model: llm, Prompt: "x"})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	done := make(chan struct{})
	go func() { _, _ = res.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("StreamObject.Wait blocked on unread PartialStream")
	}
	final, err := res.Wait()
	if err != nil || final.Object.Title != "a" {
		t.Fatalf("final=%+v err=%v", final, err)
	}
}

// Bug 2: tool-call/tool-result parts are emitted per step, text deltas are
// incremental, and usage is populated (also for single-step streams).
func TestStreamText_ToolPartsIncrementalDeltasAndUsage(t *testing.T) {
	var executed []string
	var mu sync.Mutex
	reg := weatherRegistry(t, &executed, &mu)
	llm := &streamingLLM{steps: []scriptedStep{
		{chunks: []string{"Let me ", "check."}, resp: core.ModelResponse{
			ToolCalls:    []core.ToolCall{{ID: "c1", Name: "get_weather", Arguments: json.RawMessage(`{"x":"Tokyo"}`)}},
			FinishReason: "tool_calls",
			Usage:        core.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15},
		}},
		{chunks: []string{"It is ", "sunny", "."}, resp: core.ModelResponse{
			FinishReason: "stop",
			Usage:        core.Usage{InputTokens: 20, OutputTokens: 4, TotalTokens: 24},
		}},
	}}
	res, err := ai.StreamText(context.Background(), ai.GenerateTextRequest{Model: llm, Prompt: "weather?", Tools: reg})
	if err != nil {
		t.Fatal(err)
	}
	var types []ai.StreamPartType
	var deltas []string
	var toolCall *core.ToolCall
	var toolResult string
	var finishUsage *core.Usage
	for p := range res.FullStream {
		types = append(types, p.Type)
		switch p.Type {
		case ai.StreamPartTextDelta:
			deltas = append(deltas, p.Text)
		case ai.StreamPartToolCall:
			toolCall = p.ToolCall
		case ai.StreamPartToolResult:
			toolResult = p.ToolResult.Content
			if p.ToolName != "get_weather" {
				t.Fatalf("tool-result ToolName=%q", p.ToolName)
			}
		case ai.StreamPartFinish:
			finishUsage = p.Usage
		}
	}
	final, err := res.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(deltas, "|") != "Let me |check.|It is |sunny|." {
		t.Fatalf("deltas not incremental: %q", deltas)
	}
	if toolCall == nil || toolCall.Name != "get_weather" || toolResult != "get_weather-ok" {
		t.Fatalf("tool parts missing: call=%v result=%q types=%v", toolCall, toolResult, types)
	}
	if final.Text != "It is sunny." || final.Usage.TotalTokens != 39 || finishUsage == nil || finishUsage.TotalTokens != 39 {
		t.Fatalf("final=%+v finishUsage=%v", final, finishUsage)
	}
	if len(final.Steps) != 2 || final.StoppedBy != "completed" {
		t.Fatalf("steps=%d stoppedBy=%s", len(final.Steps), final.StoppedBy)
	}

	single := &streamingLLM{steps: []scriptedStep{{chunks: []string{"a", "b"}, resp: core.ModelResponse{Usage: core.Usage{TotalTokens: 7}}}}}
	r2, _ := ai.StreamText(context.Background(), ai.GenerateTextRequest{Model: single, Prompt: "x"})
	f2, err := r2.Wait()
	if err != nil || f2.Usage.TotalTokens != 7 || f2.Text != "ab" {
		t.Fatalf("single-step usage not populated: %+v %v", f2, err)
	}
}

// Bug 3: StepResult and result types serialize with snake_case keys.
func TestStepResult_JSONTags(t *testing.T) {
	b, err := json.Marshal(ai.StepResult{StepNumber: 1, Text: "t", FinishReason: "stop",
		ToolCalls: []core.ToolCall{{ID: "1", Name: "n"}}, ToolResults: []tools.ToolResult{{ToolCallID: "1"}}})
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, k := range []string{`"step_number"`, `"text"`, `"tool_calls"`, `"tool_results"`, `"finish_reason"`, `"usage"`} {
		if !strings.Contains(s, k) {
			t.Fatalf("missing %s in %s", k, s)
		}
	}
	if strings.Contains(s, "StepNumber") || strings.Contains(s, "FinishReason") {
		t.Fatalf("PascalCase keys in %s", s)
	}
	b, _ = json.Marshal(ai.StreamPart{Type: ai.StreamPartFinish, StoppedBy: "completed"})
	if !strings.Contains(string(b), `"stopped_by"`) {
		t.Fatalf("StreamPart json: %s", b)
	}
}

// Bug 4: tools + default MaxSteps lets the model answer after tool results.
func TestGenerateText_ToolsDefaultMaxSteps(t *testing.T) {
	var executed []string
	var mu sync.Mutex
	reg := weatherRegistry(t, &executed, &mu)
	llm := &mockToolLLM{responses: []*core.ModelResponse{
		{ToolCalls: []core.ToolCall{{ID: "c1", Name: "get_weather", Arguments: json.RawMessage(`{}`)}}},
		{Text: "Sunny."},
	}}
	req := ai.GenerateTextRequest{Model: llm, Prompt: "weather?", Tools: reg}
	if got := req.EffectiveMaxSteps(); got != ai.DefaultMaxToolSteps {
		t.Fatalf("EffectiveMaxSteps=%d", got)
	}
	res, err := ai.GenerateText(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "Sunny." || res.StoppedBy != "completed" || len(res.Steps) != 2 {
		t.Fatalf("text=%q stoppedBy=%s steps=%d", res.Text, res.StoppedBy, len(res.Steps))
	}
	if (ai.GenerateTextRequest{}).EffectiveMaxSteps() != 1 ||
		(ai.GenerateTextRequest{MaxSteps: 3, Tools: reg}).EffectiveMaxSteps() != 3 ||
		(ai.GenerateTextRequest{StopWhen: []ai.StopCondition{ai.HasToolCall("x")}}).EffectiveMaxSteps() != ai.DefaultMaxStopWhenSteps {
		t.Fatal("EffectiveMaxSteps rule broken")
	}
}

// Bug 5: Output.Text() adds no JSON instruction / response format.
func TestOutputText_NoJSONInstruction(t *testing.T) {
	llm := &mockToolLLM{responses: []*core.ModelResponse{{Text: "plain answer"}}}
	res, err := ai.GenerateText(context.Background(), ai.GenerateTextRequest{
		Model: llm, System: "Be brief.", Prompt: "hi", Output: ai.Output.Text(),
	})
	if err != nil {
		t.Fatal(err)
	}
	req := llm.reqs[0]
	if req.System != "Be brief." || req.ResponseFormat != nil {
		t.Fatalf("system=%q responseFormat=%+v", req.System, req.ResponseFormat)
	}
	if res.Output != "plain answer" || len(res.RawJSON) != 0 {
		t.Fatalf("output=%v raw=%s", res.Output, res.RawJSON)
	}
}

// Bug 6a: a step mixing gated and normal tool calls answers every call.
func TestApproveAndResume_MixedStep(t *testing.T) {
	for _, approve := range []bool{true, false} {
		t.Run(fmt.Sprintf("approve=%v", approve), func(t *testing.T) {
			var executed []string
			var mu sync.Mutex
			reg := weatherRegistry(t, &executed, &mu)
			llm := &mockToolLLM{responses: []*core.ModelResponse{
				{ToolCalls: []core.ToolCall{
					{ID: "w1", Name: "get_weather", Arguments: json.RawMessage(`{}`)},
					{ID: "p1", Name: "send_payment", Arguments: json.RawMessage(`{}`)},
				}},
				{Text: "All done."},
			}}
			ag := ai.NewToolLoopAgent(ai.ToolLoopConfig{Model: llm, Tools: reg}).RequireApproval("send_payment")
			paused, err := ag.Generate(context.Background(), "go")
			if err != nil {
				t.Fatal(err)
			}
			if paused.StoppedBy != "approval" || len(paused.PendingApprovals) != 1 || paused.PendingApprovals[0].ToolCall.ID != "p1" {
				t.Fatalf("pause=%+v", paused)
			}
			if len(executed) != 1 || executed[0] != "get_weather" {
				t.Fatalf("non-gated call should run immediately, executed=%v", executed)
			}

			resumed, err := ag.ApproveAndResume(context.Background(), paused, map[string]bool{"p1": approve})
			if err != nil {
				t.Fatal(err)
			}
			if resumed.Text != "All done." || resumed.StoppedBy != "completed" {
				t.Fatalf("resumed=%+v", resumed)
			}
			// The second model request must carry a tool message for each call.
			answered := map[string]string{}
			for _, m := range llm.reqs[1].Messages {
				if m.Role == core.RoleTool {
					answered[m.ToolCallID] = m.Content
				}
			}
			if answered["w1"] != "get_weather-ok" || answered["p1"] == "" {
				t.Fatalf("unanswered tool calls: %v", answered)
			}
			paid := strings.Contains(strings.Join(executed, ","), "send_payment")
			if paid != approve {
				t.Fatalf("approve=%v but executed=%v", approve, executed)
			}
			if len(resumed.ToolResults) != 2 || len(resumed.Steps) != 2 {
				t.Fatalf("aggregates lost: results=%d steps=%d", len(resumed.ToolResults), len(resumed.Steps))
			}
		})
	}
}

// Bug 6b: ToolLoopAgent.Stream honors NeedsApproval and can resume.
func TestToolLoopAgentStream_HonorsApproval(t *testing.T) {
	var executed []string
	var mu sync.Mutex
	reg := weatherRegistry(t, &executed, &mu)
	llm := &streamingLLM{steps: []scriptedStep{
		{resp: core.ModelResponse{ToolCalls: []core.ToolCall{{ID: "p1", Name: "send_payment", Arguments: json.RawMessage(`{}`)}}}},
		{chunks: []string{"Paid."}},
	}}
	ag := ai.NewToolLoopAgent(ai.ToolLoopConfig{Model: llm, Tools: reg}).RequireApproval("send_payment")
	res, err := ag.Stream(context.Background(), "pay")
	if err != nil {
		t.Fatal(err)
	}
	var sawApproval bool
	for p := range res.FullStream {
		if p.Type == ai.StreamPartToolApprovalRequest && p.Approval != nil && p.Approval.ToolCall.ID == "p1" {
			sawApproval = true
		}
	}
	final, err := res.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if !sawApproval || final.StoppedBy != "approval" || len(executed) != 0 {
		t.Fatalf("sawApproval=%v stoppedBy=%s executed=%v", sawApproval, final.StoppedBy, executed)
	}

	res2, err := ag.StreamApproveAndResume(context.Background(), final.AsToolLoopResult(), map[string]bool{"send_payment": true})
	if err != nil {
		t.Fatal(err)
	}
	final2, err := res2.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if final2.Text != "Paid." || len(executed) != 1 {
		t.Fatalf("resume: text=%q executed=%v", final2.Text, executed)
	}
}

// Provider metadata (e.g. Anthropic thinking blocks) is carried onto the
// assistant message of the history.
func TestProviderMetadataCarriedIntoHistory(t *testing.T) {
	var executed []string
	var mu sync.Mutex
	reg := weatherRegistry(t, &executed, &mu)
	meta := map[string]json.RawMessage{"anthropic": json.RawMessage(`{"content":[]}`)}
	llm := &mockToolLLM{responses: []*core.ModelResponse{
		{ToolCalls: []core.ToolCall{{ID: "c1", Name: "get_weather", Arguments: json.RawMessage(`{}`)}}, ProviderMetadata: meta},
		{Text: "ok"},
	}}
	if _, err := ai.GenerateText(context.Background(), ai.GenerateTextRequest{Model: llm, Prompt: "x", Tools: reg}); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, m := range llm.reqs[1].Messages {
		if m.Role == core.RoleAssistant && m.ProviderMetadata["anthropic"] != nil {
			found = true
		}
	}
	if !found {
		t.Fatal("assistant ProviderMetadata not replayed")
	}
}

type usageEmbedder struct{ mockEmbedder }

func (u *usageEmbedder) EmbedWithUsage(ctx context.Context, req core.EmbeddingRequest) (*core.EmbeddingResponse, error) {
	out := make([][]float32, len(req.Texts))
	for i := range out {
		out[i] = []float32{1}
	}
	return &core.EmbeddingResponse{Embeddings: out, Usage: core.Usage{TotalTokens: 3}, Model: "m"}, nil
}

func TestEmbed_ReportsUsage(t *testing.T) {
	r, err := ai.EmbedMany(context.Background(), ai.EmbedManyRequest{Model: &usageEmbedder{}, Values: []string{"a", "b"}})
	if err != nil || r.Usage.TotalTokens != 3 || r.Model != "m" || len(r.Embeddings) != 2 {
		t.Fatalf("r=%+v err=%v", r, err)
	}
}

func TestBoundedStreamViews(t *testing.T) {
	for _, view := range []ai.StreamView{ai.StreamTextView, ai.StreamFinalOnly, ai.StreamFullView | ai.StreamTextView} {
		llm := &streamingLLM{steps: []scriptedStep{{chunks: manyChunks(8000)}}}
		res, err := ai.StreamText(t.Context(), ai.GenerateTextRequest{Model: llm, Prompt: "hi", Stream: ai.StreamOptions{Views: view, MaxPending: 300}})
		if err != nil {
			t.Fatal(err)
		}
		final, err := res.Wait()
		if err != nil || len(final.Text) != 8000 {
			t.Fatalf("incomplete result: %v", err)
		}
		want := view & (ai.StreamTextView | ai.StreamFullView)
		if res.TruncatedViews() != want {
			t.Fatalf("overflow %d, want %d", res.TruncatedViews(), want)
		}
		n := 0
		for range res.TextStream {
			n++
		}
		if view == ai.StreamFinalOnly && n != 0 || view != ai.StreamFinalOnly && n != 300 {
			t.Fatalf("unexpected pending text count: %d", n)
		}
		if _, ok := <-res.PartialObjectStream; ok {
			t.Fatal("disabled stream")
		}
		res.Close()
	}
}

func TestBoundedObjectStream(t *testing.T) {
	llm := &mockToolLLM{streamOut: []string{"1", "2", "3", "4", "5"}}
	res, err := ai.StreamObject[int](t.Context(), ai.GenerateObjectRequest[int]{Model: llm, Prompt: "hi", Stream: ai.StreamOptions{MaxPending: 2}})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	out, err := res.Wait()
	if err != nil || out.Object != 12345 || !res.Truncated() || len(res.PartialStream) != 2 {
		t.Fatal(out, err, res.Truncated())
	}
}
