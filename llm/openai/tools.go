package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/nuulabhq/goforest/llm/internal/request"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/internal/sse"
)

type toolChatRequest struct {
	Reasoning      string            `json:"reasoning_effort,omitempty"`
	Cache          string            `json:"prompt_cache_key,omitempty"`
	Model          string            `json:"model"`
	Messages       []toolChatMessage `json:"messages"`
	Tools          []any             `json:"tools,omitempty"`
	ToolChoice     any               `json:"tool_choice,omitempty"`
	ResponseFormat any               `json:"response_format,omitempty"`
	Temperature    *float64          `json:"temperature,omitempty"`
	MaxTokens      *int              `json:"max_tokens,omitempty"`
	// MaxCompletionTokens replaces the deprecated max_tokens on api.openai.com.
	MaxCompletionTokens *int           `json:"max_completion_tokens,omitempty"`
	TopP                *float64       `json:"top_p,omitempty"`
	Stop                []string       `json:"stop,omitempty"`
	PresencePenalty     *float64       `json:"presence_penalty,omitempty"`
	FrequencyPenalty    *float64       `json:"frequency_penalty,omitempty"`
	Stream              bool           `json:"stream,omitempty"`
	StreamOptions       map[string]any `json:"stream_options,omitempty"`
}

type toolChatMessage struct {
	Role       string         `json:"role"`
	Content    any            `json:"content"`
	ToolCalls  []openToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
}

type openToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type openUsage struct {
	Prompt struct {
		Cached int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	Completion struct {
		Reasoning int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

func (u *openUsage) core() core.Usage {
	if u == nil {
		return core.Usage{}
	}
	total := u.TotalTokens
	if total == 0 {
		total = u.PromptTokens + u.CompletionTokens
	}
	return core.Usage{CacheReadTokens: u.Prompt.Cached, ReasoningTokens: u.Completion.Reasoning, InputTokens: u.PromptTokens, OutputTokens: u.CompletionTokens, TotalTokens: total}
}

type toolChatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Role      string         `json:"role"`
			Content   *string        `json:"content"`
			Refusal   string         `json:"refusal,omitempty"`
			ToolCalls []openToolCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *openUsage `json:"usage"`
}

type streamToolCallDelta struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

type toolStreamChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Reasoning string                `json:"reasoning_content"`
			Content   string                `json:"content"`
			ToolCalls []streamToolCallDelta `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *openUsage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func strPtr(s string) *string { return &s }

func (c *Client) buildPayload(req core.ModelRequest) toolChatRequest {
	msgs := make([]toolChatMessage, 0, len(req.Messages)+1)
	if req.System != "" {
		msgs = append(msgs, toolChatMessage{Role: "system", Content: strPtr(req.System)})
	}

	for _, m := range req.Messages {
		cm := toolChatMessage{
			Role:       string(m.Role),
			ToolCallID: m.ToolCallID,
		}
		// Assistant turns that only carry tool calls send content: null;
		// every other message needs a (possibly empty) string.
		if m.Content != "" || m.Role != core.RoleAssistant || len(m.ToolCalls) == 0 {
			cm.Content = strPtr(m.Content)
		}
		if len(m.Parts) > 0 {
			var parts []any
			if m.Content != "" {
				parts = append(parts, map[string]string{"type": "text", "text": m.Content})
			}
			for _, p := range m.Parts {
				switch p.Type {
				case "text":
					parts = append(parts, map[string]string{"type": "text", "text": p.Text})
				case "image":
					parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": p.URI()}})
				case "audio":
					format := strings.TrimPrefix(p.MIME, "audio/")
					if format == "mpeg" {
						format = "mp3"
					}
					parts = append(parts, map[string]any{"type": "input_audio", "input_audio": map[string]string{"data": p.Data, "format": format}})
				case "file":
					parts = append(parts, map[string]any{"type": "file", "file": map[string]string{"filename": p.Filename, "file_data": p.URI()}})
				}
			}
			cm.Content = parts
		}
		for _, tc := range m.ToolCalls {
			args := string(tc.Arguments)
			if args == "" {
				args = "{}"
			}
			var otc openToolCall
			otc.ID = tc.ID
			otc.Type = "function"
			otc.Function.Name = tc.Name
			otc.Function.Arguments = args
			cm.ToolCalls = append(cm.ToolCalls, otc)
		}
		msgs = append(msgs, cm)
	}

	payload := toolChatRequest{
		Model: c.model, Reasoning: req.Options.ReasoningEffort, Cache: req.Options.PromptCache,
		Messages: msgs,
	}

	if len(req.Tools) > 0 {
		payload.Tools = make([]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			params := t.Parameters
			if params == nil {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			payload.Tools = append(payload.Tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"parameters":  params,
				},
			})
		}

		if req.ToolChoice != nil {
			switch req.ToolChoice.Type {
			case core.ToolChoiceAuto, core.ToolChoiceNone, core.ToolChoiceRequired:
				payload.ToolChoice = string(req.ToolChoice.Type)
			case core.ToolChoiceSpecific:
				payload.ToolChoice = map[string]any{
					"type":     "function",
					"function": map[string]string{"name": req.ToolChoice.ToolName},
				}
			}
		}
	}

	if req.ResponseFormat != nil {
		if req.ResponseFormat.Type == "json_schema" && req.ResponseFormat.Schema != nil {
			name := req.ResponseFormat.Name
			if name == "" {
				name = "output"
			}
			payload.ResponseFormat = map[string]any{
				"type": "json_schema",
				"json_schema": map[string]any{
					"name":   name,
					"schema": req.ResponseFormat.Schema,
					"strict": req.ResponseFormat.Strict,
				},
			}
		} else if req.ResponseFormat.Type != "" {
			payload.ResponseFormat = map[string]any{"type": req.ResponseFormat.Type}
		}
	}

	if req.Options.HasTemperature() {
		t := req.Options.Temperature
		payload.Temperature = &t
	}
	if req.Options.MaxTokens > 0 {
		n := req.Options.MaxTokens
		if c.MaxTokensParam() == MaxCompletionTokensParam {
			payload.MaxCompletionTokens = &n
		} else {
			payload.MaxTokens = &n
		}
	}
	if req.Options.TopP > 0 {
		payload.TopP = &req.Options.TopP
	}
	if len(req.Options.StopSequences) > 0 {
		payload.Stop = req.Options.StopSequences
	}
	if req.Options.PresencePenalty != 0 {
		p := req.Options.PresencePenalty
		payload.PresencePenalty = &p
	}
	if req.Options.FrequencyPenalty != 0 {
		p := req.Options.FrequencyPenalty
		payload.FrequencyPenalty = &p
	}
	return payload
}

func (c *Client) post(ctx context.Context, path string, payload any) (*http.Response, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.azureVersion != "" {
		httpReq.Header.Set("api-key", c.apiKey)
		httpReq.URL.RawQuery = "api-version=" + url.QueryEscape(c.azureVersion)
	} else {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	return request.Do(c.httpClient, httpReq, readAPIError)
}

// GenerateWithTools executes a native tool-calling or structured-output request against OpenAI.
func (c *Client) GenerateWithTools(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	if err := req.ValidateParts("openai"); err != nil {
		return nil, err
	}
	resp, err := c.post(ctx, "/chat/completions", c.buildPayload(req))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	var parsed toolChatResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, err
	}
	if len(parsed.Choices) == 0 {
		return nil, fmt.Errorf("no choices returned")
	}

	choice := parsed.Choices[0]
	out := &core.ModelResponse{
		FinishReason: choice.FinishReason,
		Model:        parsed.Model,
		Provider:     "openai",
		Usage:        parsed.Usage.core(),
	}
	if choice.Message.Content != nil {
		out.Text = *choice.Message.Content
	}

	for _, tc := range choice.Message.ToolCalls {
		args := json.RawMessage(tc.Function.Arguments)
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		out.ToolCalls = append(out.ToolCalls, core.ToolCall{
			ID:        tc.ID,
			Name:      tc.Function.Name,
			Arguments: args,
		})
	}

	return out, nil
}

// StreamWithTools streams a native tool-calling request. Text arrives as
// incremental deltas; tool calls, finish reason and usage arrive in the final
// event's Response.
func (c *Client) StreamWithTools(ctx context.Context, req core.ModelRequest) (<-chan core.ModelStreamEvent, error) {
	if err := req.ValidateParts("openai"); err != nil {
		return nil, err
	}
	payload := c.buildPayload(req)
	payload.Stream = true
	payload.StreamOptions = map[string]any{"include_usage": true}

	resp, err := c.post(ctx, "/chat/completions", payload)
	if err != nil {
		return nil, err
	}

	ch := make(chan core.ModelStreamEvent)
	go func() {
		defer close(ch)
		defer resp.Body.Close()

		send := func(ev core.ModelStreamEvent) bool {
			select {
			case ch <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}

		out := &core.ModelResponse{Model: c.model, Provider: "openai"}
		type partial struct {
			id, name string
			args     bytes.Buffer
		}
		calls := map[int]*partial{}
		var text bytes.Buffer
		var streamErr error

		err := sse.Read(ctx, resp.Body, func(ev sse.Event) bool {
			if ev.Data == "[DONE]" {
				return false
			}
			var chunk toolStreamChunk
			if err := json.Unmarshal([]byte(ev.Data), &chunk); err != nil {
				return true
			}
			if chunk.Error != nil {
				streamErr = fmt.Errorf("OpenAI stream error: %s", chunk.Error.Message)
				return false
			}
			if chunk.Model != "" {
				out.Model = chunk.Model
			}
			if chunk.Usage != nil {
				out.Usage = chunk.Usage.core()
			}
			for _, choice := range chunk.Choices {
				if choice.Delta.Content != "" {
					text.WriteString(choice.Delta.Content)
					if !send(core.ModelStreamEvent{TextDelta: choice.Delta.Content}) {
						return false
					}
				}
				if v := choice.Delta.Reasoning; v != "" && !send(core.ModelStreamEvent{ReasoningDelta: v}) {
					return false
				}
				for _, d := range choice.Delta.ToolCalls {
					if !send(core.ModelStreamEvent{ToolDelta: &core.ToolDelta{Index: d.Index, ID: d.ID, Name: d.Function.Name, Arguments: d.Function.Arguments}}) {
						return false
					}
					p := calls[d.Index]
					if p == nil {
						p = &partial{}
						calls[d.Index] = p
					}
					if d.ID != "" {
						p.id = d.ID
					}
					if d.Function.Name != "" {
						p.name += d.Function.Name
					}
					p.args.WriteString(d.Function.Arguments)
				}
				if choice.FinishReason != nil {
					out.FinishReason = *choice.FinishReason
				}
			}
			return true
		})
		if streamErr == nil {
			streamErr = err
		}
		if streamErr == nil {
			streamErr = ctx.Err()
		}
		if streamErr != nil {
			send(core.ModelStreamEvent{Err: streamErr})
			return
		}

		out.Text = text.String()
		idx := make([]int, 0, len(calls))
		for i := range calls {
			idx = append(idx, i)
		}
		sort.Ints(idx)
		for _, i := range idx {
			p := calls[i]
			args := json.RawMessage(p.args.Bytes())
			if len(args) == 0 {
				args = json.RawMessage(`{}`)
			}
			out.ToolCalls = append(out.ToolCalls, core.ToolCall{ID: p.id, Name: p.name, Arguments: args})
		}
		send(core.ModelStreamEvent{Response: out})
	}()
	return ch, nil
}
