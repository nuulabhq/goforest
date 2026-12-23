package ai

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"sync"

	"github.com/nuulabhq/goforest/core"
)

// FakeStep configures one scripted response in FakeModel.
type FakeStep struct {
	Text            string
	ReasoningChunks []string
	TextChunks      []string
	ToolCalls       []core.ToolCall
	FinishReason    string
	Usage           core.Usage
	Err             error
	Fn              func(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error)
}

// FakeModel is a deterministic, zero-network test double implementing core.LLM,
// core.ToolLLM, and core.ToolStreamer. Script responses (text, tool calls,
// structured JSON, streaming deltas, or errors) and assert on recorded requests.
type FakeModel struct {
	Name     string
	Provider string

	mu    sync.Mutex
	steps []FakeStep
	idx   int
	calls []core.ModelRequest
}

// NewFakeModel constructs a FakeModel pre-loaded with optional scripted steps.
func NewFakeModel(steps ...FakeStep) *FakeModel {
	return &FakeModel{
		Name:     "fake-model",
		Provider: "fake",
		steps:    append([]FakeStep(nil), steps...),
	}
}

// RespondText queues a plain text response.
func (f *FakeModel) RespondText(text string, usage ...core.Usage) *FakeModel {
	f.mu.Lock()
	defer f.mu.Unlock()
	var u core.Usage
	if len(usage) > 0 {
		u = usage[0]
	}
	f.steps = append(f.steps, FakeStep{Text: text, FinishReason: "stop", Usage: u})
	return f
}

// RespondJSON queues a JSON-marshaled response (ideal for GenerateObject / StreamObject).
func (f *FakeModel) RespondJSON(v any, usage ...core.Usage) *FakeModel {
	b, err := json.Marshal(v)
	if err != nil {
		return f.RespondError(err)
	}
	return f.RespondText(string(b), usage...)
}

// RespondToolCall queues a single tool-call step with JSON-serializable arguments.
func (f *FakeModel) RespondToolCall(id, name string, args any, usage ...core.Usage) *FakeModel {
	var raw json.RawMessage
	switch v := args.(type) {
	case nil:
		raw = json.RawMessage(`{}`)
	case string:
		raw = json.RawMessage(v)
	case json.RawMessage:
		raw = v
	case []byte:
		raw = json.RawMessage(v)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return f.RespondError(err)
		}
		raw = b
	}
	return f.RespondToolCalls([]core.ToolCall{{ID: id, Name: name, Arguments: raw}}, usage...)
}

// RespondToolCalls queues a step requesting one or more tool calls.
func (f *FakeModel) RespondToolCalls(calls []core.ToolCall, usage ...core.Usage) *FakeModel {
	f.mu.Lock()
	defer f.mu.Unlock()
	var u core.Usage
	if len(usage) > 0 {
		u = usage[0]
	}
	f.steps = append(f.steps, FakeStep{
		ToolCalls:    append([]core.ToolCall(nil), calls...),
		FinishReason: "tool_calls",
		Usage:        u,
	})
	return f
}

// RespondStream queues a step that emits the given text chunks sequentially during streaming.
func (f *FakeModel) RespondStream(chunks []string, usage ...core.Usage) *FakeModel {
	return f.RespondReasoningAndText(nil, chunks, usage...)
}

// RespondReasoningAndText queues reasoning deltas followed by text deltas for streaming tests.
func (f *FakeModel) RespondReasoningAndText(reasoningChunks, textChunks []string, usage ...core.Usage) *FakeModel {
	f.mu.Lock()
	defer f.mu.Unlock()
	var u core.Usage
	if len(usage) > 0 {
		u = usage[0]
	}
	var full string
	for _, c := range textChunks {
		full += c
	}
	f.steps = append(f.steps, FakeStep{
		Text:            full,
		ReasoningChunks: append([]string(nil), reasoningChunks...),
		TextChunks:      append([]string(nil), textChunks...),
		FinishReason:    "stop",
		Usage:           u,
	})
	return f
}

// RespondError queues an error response (useful for testing retries, fallbacks, and error handling).
func (f *FakeModel) RespondError(err error) *FakeModel {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, FakeStep{Err: err})
	return f
}

// RespondFunc queues a dynamic handler step evaluated at call time.
func (f *FakeModel) RespondFunc(fn func(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error)) *FakeModel {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, FakeStep{Fn: fn})
	return f
}

// Calls returns a snapshot of every ModelRequest received by this FakeModel.
func (f *FakeModel) Calls() []core.ModelRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]core.ModelRequest, len(f.calls))
	copy(out, f.calls)
	return out
}

// CallCount returns the total number of invocations recorded.
func (f *FakeModel) CallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// LastCall returns the most recent ModelRequest, or nil if never called.
func (f *FakeModel) LastCall() *core.ModelRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return nil
	}
	cp := f.calls[len(f.calls)-1]
	return &cp
}

// Reset rewinds the playback cursor to 0 and clears recorded calls (keeping scripted steps).
func (f *FakeModel) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idx = 0
	f.calls = nil
}

func (f *FakeModel) nextStep(req core.ModelRequest) (FakeStep, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	if len(f.steps) == 0 {
		return FakeStep{}, fmt.Errorf("ai.FakeModel: no scripted responses configured")
	}
	i := f.idx
	if i >= len(f.steps) {
		return FakeStep{}, fmt.Errorf("ai.FakeModel: exhausted all %d scripted steps on call #%d", len(f.steps), i+1)
	}
	f.idx++
	return f.steps[i], nil
}

func (f *FakeModel) buildResponse(ctx context.Context, req core.ModelRequest, step FakeStep) (*core.ModelResponse, error) {
	if step.Fn != nil {
		return step.Fn(ctx, req)
	}
	if step.Err != nil {
		return nil, step.Err
	}
	fr := step.FinishReason
	if fr == "" {
		if len(step.ToolCalls) > 0 {
			fr = "tool_calls"
		} else {
			fr = "stop"
		}
	}
	usage := step.Usage
	if usage.TotalTokens == 0 && (usage.InputTokens > 0 || usage.OutputTokens > 0) {
		usage.TotalTokens = usage.InputTokens + usage.OutputTokens
	}
	return &core.ModelResponse{
		Text:         step.Text,
		ToolCalls:    append([]core.ToolCall(nil), step.ToolCalls...),
		FinishReason: fr,
		Usage:        usage,
		Model:        f.Name,
		Provider:     f.Provider,
	}, nil
}

// GenerateWithTools implements core.ToolLLM.
func (f *FakeModel) GenerateWithTools(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	step, err := f.nextStep(req)
	if err != nil {
		return nil, err
	}
	return f.buildResponse(ctx, req, step)
}

// StreamWithTools implements core.ToolStreamer.
func (f *FakeModel) StreamWithTools(ctx context.Context, req core.ModelRequest) (<-chan core.ModelStreamEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	step, err := f.nextStep(req)
	if err != nil {
		return nil, err
	}
	resp, err := f.buildResponse(ctx, req, step)
	if err != nil {
		return nil, err
	}
	ch := make(chan core.ModelStreamEvent, len(step.ReasoningChunks)+len(step.TextChunks)+2)
	go func() {
		defer close(ch)
		for _, rc := range step.ReasoningChunks {
			select {
			case <-ctx.Done():
				ch <- core.ModelStreamEvent{Err: ctx.Err()}
				return
			case ch <- core.ModelStreamEvent{ReasoningDelta: rc}:
			}
		}
		if len(step.TextChunks) > 0 {
			for _, tc := range step.TextChunks {
				select {
				case <-ctx.Done():
					ch <- core.ModelStreamEvent{Err: ctx.Err()}
					return
				case ch <- core.ModelStreamEvent{TextDelta: tc}:
				}
			}
		} else if resp.Text != "" {
			select {
			case <-ctx.Done():
				ch <- core.ModelStreamEvent{Err: ctx.Err()}
				return
			case ch <- core.ModelStreamEvent{TextDelta: resp.Text}:
			}
		}
		ch <- core.ModelStreamEvent{Response: resp}
	}()
	return ch, nil
}

// Generate implements core.LLM.
func (f *FakeModel) Generate(ctx context.Context, prompt string, opts ...core.Option) (string, error) {
	var co core.CallOptions
	for _, o := range opts {
		o(&co)
	}
	resp, err := f.GenerateWithTools(ctx, core.ModelRequest{
		Messages: []core.ChatMessage{{Role: core.RoleUser, Content: prompt}},
		Options:  co,
	})
	if err != nil {
		return "", err
	}
	return resp.Text, nil
}

// GenerateChat implements core.LLM.
func (f *FakeModel) GenerateChat(ctx context.Context, messages []core.Message, opts ...core.Option) (string, error) {
	var co core.CallOptions
	for _, o := range opts {
		o(&co)
	}
	cm := make([]core.ChatMessage, len(messages))
	for i, m := range messages {
		cm[i] = core.ChatMessage{Role: m.Role, Content: m.Content, Parts: m.Parts}
	}
	resp, err := f.GenerateWithTools(ctx, core.ModelRequest{Messages: cm, Options: co})
	if err != nil {
		return "", err
	}
	return resp.Text, nil
}

// Stream implements core.LLM.
func (f *FakeModel) Stream(ctx context.Context, prompt string, opts ...core.Option) (<-chan string, error) {
	return f.StreamChat(ctx, []core.Message{{Role: core.RoleUser, Content: prompt}}, opts...)
}

// StreamChat implements core.LLM.
func (f *FakeModel) StreamChat(ctx context.Context, messages []core.Message, opts ...core.Option) (<-chan string, error) {
	var co core.CallOptions
	for _, o := range opts {
		o(&co)
	}
	cm := make([]core.ChatMessage, len(messages))
	for i, m := range messages {
		cm[i] = core.ChatMessage{Role: m.Role, Content: m.Content, Parts: m.Parts}
	}
	evCh, err := f.StreamWithTools(ctx, core.ModelRequest{Messages: cm, Options: co})
	if err != nil {
		return nil, err
	}
	out := make(chan string, 16)
	go func() {
		defer close(out)
		for ev := range evCh {
			if ev.TextDelta != "" {
				out <- ev.TextDelta
			}
		}
	}()
	return out, nil
}

/* ───────────────────────── FakeEmbedder ───────────────────────── */

// FakeEmbedder is a deterministic, zero-network test double implementing
// core.Embedder and core.UsageEmbedder.
type FakeEmbedder struct {
	Dimensions int
	Model      string
	Provider   string
	EmbedFunc  func(ctx context.Context, text string, dims int) ([]float32, error)

	mu    sync.Mutex
	err   error
	calls [][]string
}

// NewFakeEmbedder creates a deterministic unit-normalized FakeEmbedder of length dims (default 8).
func NewFakeEmbedder(dims int) *FakeEmbedder {
	if dims <= 0 {
		dims = 8
	}
	return &FakeEmbedder{
		Dimensions: dims,
		Model:      "fake-embedder",
		Provider:   "fake",
	}
}

// SetError forces subsequent embedding calls to fail with err (pass nil to clear).
func (e *FakeEmbedder) SetError(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.err = err
}

// Calls returns all text batches passed to this FakeEmbedder.
func (e *FakeEmbedder) Calls() [][]string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([][]string, len(e.calls))
	for i, b := range e.calls {
		out[i] = append([]string(nil), b...)
	}
	return out
}

func (e *FakeEmbedder) vectorFor(ctx context.Context, text string, dims int) ([]float32, error) {
	if dims <= 0 {
		dims = e.Dimensions
	}
	if dims <= 0 {
		dims = 8
	}
	if e.EmbedFunc != nil {
		return e.EmbedFunc(ctx, text, dims)
	}
	vec := make([]float32, dims)
	var normSq float64
	for i := 0; i < dims; i++ {
		h := sha256.Sum256([]byte(fmt.Sprintf("%s#%d", text, i)))
		bits := binary.LittleEndian.Uint32(h[:4])
		v := (float64(bits)/float64(math.MaxUint32))*2.0 - 1.0
		vec[i] = float32(v)
		normSq += v * v
	}
	norm := float32(math.Sqrt(normSq))
	if norm > 0 {
		for i := range vec {
			vec[i] /= norm
		}
	}
	return vec, nil
}

// EmbedWithUsage implements core.UsageEmbedder.
func (e *FakeEmbedder) EmbedWithUsage(ctx context.Context, req core.EmbeddingRequest) (*core.EmbeddingResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.mu.Lock()
	e.calls = append(e.calls, append([]string(nil), req.Texts...))
	forcedErr := e.err
	e.mu.Unlock()
	if forcedErr != nil {
		return nil, forcedErr
	}

	vecs := make([][]float32, len(req.Texts))
	tokens := 0
	for i, text := range req.Texts {
		v, err := e.vectorFor(ctx, text, req.Dimensions)
		if err != nil {
			return nil, err
		}
		vecs[i] = v
		tokens += max(1, len(text)/4)
	}
	return &core.EmbeddingResponse{
		Embeddings: vecs,
		Usage:      core.Usage{InputTokens: tokens, TotalTokens: tokens},
		Model:      e.Model,
		Provider:   e.Provider,
	}, nil
}

// Embed implements core.Embedder.
func (e *FakeEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	res, err := e.EmbedWithUsage(ctx, core.EmbeddingRequest{Texts: texts})
	if err != nil {
		return nil, err
	}
	return res.Embeddings, nil
}

// EmbedQuery implements core.Embedder.
func (e *FakeEmbedder) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	res, err := e.EmbedWithUsage(ctx, core.EmbeddingRequest{Texts: []string{query}, Query: true})
	if err != nil {
		return nil, err
	}
	return res.Embeddings[0], nil
}
