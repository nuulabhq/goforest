package core

import (
	"context"
	"encoding/json"
	"math"
)

// ToolCall represents a native model-issued tool invocation.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	// Signature is an opaque provider token that must be echoed back with the
	// call on the next request (Gemini "thoughtSignature"). Callers should
	// round-trip it unchanged and never inspect it.
	Signature string `json:"signature,omitempty"`
}

// ChatMessage extends Message with tool call and tool result metadata
// for native tool-calling loops across OpenAI, Anthropic, and Gemini.
type ChatMessage struct {
	Parts      []ContentPart `json:"parts,omitempty"`
	Role       Role          `json:"role"`
	Content    string        `json:"content,omitempty"`
	ToolCalls  []ToolCall    `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
	ToolName   string        `json:"tool_name,omitempty"`
	// ProviderMetadata carries opaque, provider-specific state for an assistant
	// turn that must be sent back verbatim on later requests (for example
	// Anthropic thinking blocks). Copy it from ModelResponse.ProviderMetadata.
	ProviderMetadata map[string]json.RawMessage `json:"provider_metadata,omitempty"`
}

// ToolSchema describes a tool exposed natively to a model.
type ToolSchema struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
}

// ToolChoiceType constrains how a model selects tools.
type ToolChoiceType string

const (
	ToolChoiceAuto     ToolChoiceType = "auto"
	ToolChoiceNone     ToolChoiceType = "none"
	ToolChoiceRequired ToolChoiceType = "required"
	ToolChoiceSpecific ToolChoiceType = "tool"
)

// ToolChoice configures tool selection behavior for a generation call.
type ToolChoice struct {
	Type     ToolChoiceType `json:"type"`
	ToolName string         `json:"tool_name,omitempty"`
}

// ResponseFormat requests structured JSON output from supporting providers.
type ResponseFormat struct {
	Type   string `json:"type"`             // "json_object" or "json_schema"
	Name   string `json:"name,omitempty"`   // schema name
	Schema any    `json:"schema,omitempty"` // JSON Schema object
	Strict bool   `json:"strict,omitempty"`
}

// Usage captures token accounting for a model response.
type Usage struct {
	CacheReadTokens  int `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
	ReasoningTokens  int `json:"reasoning_tokens,omitempty"`
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// AccountedTokens returns the provider total or the sum of its input and
// output counts. Zero means no usable measurement. Cache and reasoning
// counts may overlap these counts and are never added a second time.
func (u Usage) AccountedTokens() int {
	in, out, total := u.InputTokens, u.OutputTokens, u.TotalTokens
	if in < 0 || out < 0 || total < 0 || in > math.MaxInt-out {
		return 0
	}
	if total == 0 {
		total = in + out
	}
	if total == 0 || total < in+out {
		return 0
	}
	return total
}

// Add returns the element-wise sum of two Usage values.
func (u Usage) Add(o Usage) Usage {
	return Usage{
		CacheReadTokens: u.CacheReadTokens + o.CacheReadTokens, CacheWriteTokens: u.CacheWriteTokens + o.CacheWriteTokens, ReasoningTokens: u.ReasoningTokens + o.ReasoningTokens,
		InputTokens:  u.InputTokens + o.InputTokens,
		OutputTokens: u.OutputTokens + o.OutputTokens,
		TotalTokens:  u.TotalTokens + o.TotalTokens,
	}
}

// ModelRequest is a provider-agnostic request supporting native tool calling
// and structured JSON outputs.
type ModelRequest struct {
	System         string          `json:"system,omitempty"`
	Messages       []ChatMessage   `json:"messages"`
	Tools          []ToolSchema    `json:"tools,omitempty"`
	ToolChoice     *ToolChoice     `json:"tool_choice,omitempty"`
	ResponseFormat *ResponseFormat `json:"response_format,omitempty"`
	Options        CallOptions     `json:"options,omitempty"`
}

// ModelResponse is a provider-agnostic response with text, tool calls, and usage.
type ModelResponse struct {
	Text         string     `json:"text"`
	ToolCalls    []ToolCall `json:"tool_calls,omitempty"`
	FinishReason string     `json:"finish_reason,omitempty"`
	Usage        Usage      `json:"usage,omitempty"`
	Model        string     `json:"model,omitempty"`
	Provider     string     `json:"provider,omitempty"`
	// ProviderMetadata is opaque provider state for this turn; agent loops copy
	// it onto the assistant ChatMessage they append to the history.
	ProviderMetadata map[string]json.RawMessage `json:"provider_metadata,omitempty"`
}

// ToolLLM is an optional extension of LLM for providers supporting native
// tool calling, structured output schemas, and token usage reporting.
type ToolLLM interface {
	LLM
	GenerateWithTools(ctx context.Context, req ModelRequest) (*ModelResponse, error)
}

// ModelStreamEvent is one event of a StreamWithTools stream.
//
// A stream yields any number of events carrying TextDelta, followed by exactly
// one terminal event: either Response (the complete aggregated response with
// tool calls, finish reason and usage) or Err.
type ModelStreamEvent struct {
	ReasoningDelta string         `json:"reasoning_delta,omitempty"`
	ToolDelta      *ToolDelta     `json:"tool_delta,omitempty"`
	TextDelta      string         `json:"text_delta,omitempty"`
	Response       *ModelResponse `json:"response,omitempty"`
	Err            error          `json:"-"`
}

// ToolStreamer is implemented by providers that can stream a native
// tool-calling request, delivering text incrementally and the full response
// (tool calls + usage) at the end.
type ToolStreamer interface {
	StreamWithTools(ctx context.Context, req ModelRequest) (<-chan ModelStreamEvent, error)
}

// EmbeddingRequest configures an EmbedWithUsage call.
type EmbeddingRequest struct {
	Dimensions int      `json:"dimensions,omitempty"`
	Texts      []string `json:"texts"`
	// Query marks the inputs as search queries rather than documents. Providers
	// with task-specific embeddings (Gemini) use it to pick the task type.
	Query bool `json:"query,omitempty"`
}

// EmbeddingResponse is the result of an EmbedWithUsage call.
type EmbeddingResponse struct {
	Embeddings [][]float32 `json:"embeddings"`
	Usage      Usage       `json:"usage"`
	Model      string      `json:"model,omitempty"`
	Provider   string      `json:"provider,omitempty"`
}

// UsageEmbedder is an optional extension of Embedder for providers that report
// token usage and the model that served the request.
type UsageEmbedder interface {
	Embedder
	EmbedWithUsage(ctx context.Context, req EmbeddingRequest) (*EmbeddingResponse, error)
}
