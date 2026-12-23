package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/nuulabhq/goforest/llm/internal/request"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/internal/sse"
)

// metadataKey is the core.ProviderMetadata key under which the raw assistant
// content blocks (including thinking blocks and their signatures) are kept so
// they can be replayed verbatim on the next request.
const metadataKey = "anthropic"

type providerState struct {
	Content []json.RawMessage `json:"content"`
}

type messagesRequest struct {
	Thinking      any            `json:"thinking,omitempty"`
	Cache         any            `json:"cache_control,omitempty"`
	Model         string         `json:"model"`
	Messages      []anthropicMsg `json:"messages"`
	System        string         `json:"system,omitempty"`
	MaxTokens     int            `json:"max_tokens"`
	Tools         []any          `json:"tools,omitempty"`
	ToolChoice    any            `json:"tool_choice,omitempty"`
	Temperature   *float64       `json:"temperature,omitempty"`
	TopP          *float64       `json:"top_p,omitempty"`
	StopSequences []string       `json:"stop_sequences,omitempty"`
	OutputConfig  map[string]any `json:"output_config,omitempty"`
	Stream        bool           `json:"stream,omitempty"`
}

type anthropicMsg struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type anthropicUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

func (u anthropicUsage) core() core.Usage {
	in := u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
	return core.Usage{CacheReadTokens: u.CacheReadInputTokens, CacheWriteTokens: u.CacheCreationInputTokens, InputTokens: in, OutputTokens: u.OutputTokens, TotalTokens: in + u.OutputTokens}
}

type messagesResponse struct {
	Model      string            `json:"model"`
	Content    []json.RawMessage `json:"content"`
	StopReason string            `json:"stop_reason"`
	Usage      anthropicUsage    `json:"usage"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
}

type errorResponse struct {
	Type  string `json:"type"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func apiError(status int, body []byte) error {
	var errResp errorResponse
	_ = json.Unmarshal(body, &errResp)
	msg := errResp.Error.Message
	if msg == "" {
		msg = string(body)
		if len(msg) > 500 {
			msg = msg[:500]
		}
	}
	return fmt.Errorf("Anthropic API error (%d): %s", status, msg)
}

// builtRequest is a Messages payload plus the name of the synthetic output
// tool used by the structured-output fallback (empty when not used).
type builtRequest struct {
	payload    messagesRequest
	outputTool string
}

func (c *Client) buildRequest(req core.ModelRequest) builtRequest {
	model := c.model
	var systemParts []string
	if req.System != "" {
		systemParts = append(systemParts, req.System)
	}

	msgs := make([]anthropicMsg, 0, len(req.Messages))
	var pendingResults []map[string]any
	flushResults := func() {
		if len(pendingResults) > 0 {
			// All tool_result blocks answering one assistant turn go in a
			// single user message.
			msgs = append(msgs, anthropicMsg{Role: "user", Content: pendingResults})
			pendingResults = nil
		}
	}

	for _, m := range req.Messages {
		switch m.Role {
		case core.RoleSystem:
			systemParts = append(systemParts, m.Content)
			continue
		case core.RoleTool:
			content := m.Content
			if content == "" {
				content = "(no output)"
			}
			block := map[string]any{
				"type":        "tool_result",
				"tool_use_id": m.ToolCallID,
				"content":     content,
			}
			if strings.HasPrefix(content, "Error:") {
				block["is_error"] = true
			}
			pendingResults = append(pendingResults, block)
			continue
		}
		flushResults()

		if m.Role == core.RoleAssistant {
			if raw, ok := m.ProviderMetadata[metadataKey]; ok {
				var st providerState
				if json.Unmarshal(raw, &st) == nil && len(st.Content) > 0 {
					msgs = append(msgs, anthropicMsg{Role: "assistant", Content: st.Content})
					continue
				}
			}
			if len(m.ToolCalls) > 0 {
				blocks := make([]map[string]any, 0, len(m.ToolCalls)+1)
				if m.Content != "" {
					blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
				}
				for _, tc := range m.ToolCalls {
					var input any = map[string]any{}
					if len(tc.Arguments) > 0 {
						_ = json.Unmarshal(tc.Arguments, &input)
					}
					blocks = append(blocks, map[string]any{
						"type":  "tool_use",
						"id":    tc.ID,
						"name":  tc.Name,
						"input": input,
					})
				}
				msgs = append(msgs, anthropicMsg{Role: "assistant", Content: blocks})
				continue
			}
			if m.Content == "" {
				continue // the API rejects empty assistant turns
			}
		}

		var content any = m.Content
		if len(m.Parts) > 0 {
			var blocks []any
			if m.Content != "" {
				blocks = append(blocks, map[string]string{"type": "text", "text": m.Content})
			}
			for _, part := range m.Parts {
				if part.Type == "text" {
					blocks = append(blocks, map[string]string{"type": "text", "text": part.Text})
					continue
				}
				typ := part.Type
				if typ == "file" {
					typ = "document"
				}
				src := map[string]string{"type": "base64", "media_type": part.MIME, "data": part.Data}
				if part.URL != "" {
					src = map[string]string{"type": "url", "url": part.URL}
				}
				blocks = append(blocks, map[string]any{"type": typ, "source": src})
			}
			content = blocks
		}
		msgs = append(msgs, anthropicMsg{Role: string(m.Role), Content: content})
	}
	flushResults()

	maxTokens := req.Options.MaxTokens
	if maxTokens <= 0 {
		maxTokens = DefaultMaxTokens
	}

	out := builtRequest{payload: messagesRequest{
		Model:     model,
		Messages:  msgs,
		MaxTokens: maxTokens,
	}}
	p := &out.payload
	if req.Options.PromptCache != "" {
		p.Cache = map[string]string{"type": "ephemeral"}
	}
	if v := req.Options.ThinkingBudget; v != nil && *v > 0 {
		p.Thinking = map[string]any{"type": "enabled", "budget_tokens": *v}
	}

	for _, t := range req.Tools {
		schema := t.Parameters
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		p.Tools = append(p.Tools, map[string]any{
			"name":         t.Name,
			"description":  t.Description,
			"input_schema": schema,
		})
	}

	// Structured output: native output_config.format where supported, otherwise
	// a synthetic tool whose input is the answer.
	if rf := req.ResponseFormat; rf != nil && rf.Type == "json_schema" && rf.Schema != nil {
		if SupportsStructuredOutputs(model) {
			p.OutputConfig = map[string]any{"format": map[string]any{
				"type":   "json_schema",
				"schema": strictSchema(rf.Schema),
			}}
		} else {
			name := rf.Name
			if name == "" {
				name = "json_output"
			}
			out.outputTool = name
			p.Tools = append(p.Tools, map[string]any{
				"name":         name,
				"description":  "Return the final answer by calling this tool with it as input.",
				"input_schema": rf.Schema,
			})
			if len(req.Tools) == 0 && SupportsForcedToolChoice(model) && req.ToolChoice == nil {
				p.ToolChoice = map[string]any{"type": "tool", "name": name}
			} else {
				systemParts = append(systemParts, fmt.Sprintf("When you have the final answer, call the `%s` tool with it.", name))
			}
		}
	}

	if req.ToolChoice != nil && len(p.Tools) > 0 && p.ToolChoice == nil {
		forced := SupportsForcedToolChoice(model)
		switch req.ToolChoice.Type {
		case core.ToolChoiceAuto:
			p.ToolChoice = map[string]any{"type": "auto"}
		case core.ToolChoiceNone:
			p.ToolChoice = map[string]any{"type": "none"}
		case core.ToolChoiceRequired:
			if forced {
				p.ToolChoice = map[string]any{"type": "any"}
			} else {
				p.ToolChoice = map[string]any{"type": "auto"}
				systemParts = append(systemParts, "You must call one of the available tools in this response.")
			}
		case core.ToolChoiceSpecific:
			if forced {
				p.ToolChoice = map[string]any{"type": "tool", "name": req.ToolChoice.ToolName}
			} else {
				p.ToolChoice = map[string]any{"type": "auto"}
				systemParts = append(systemParts, fmt.Sprintf("You must call the `%s` tool in this response.", req.ToolChoice.ToolName))
			}
		}
	}

	// Sampling: never send both temperature and top_p, and nothing at all to
	// models that reject custom sampling.
	if SupportsSampling(model) && p.Thinking == nil {
		if req.Options.HasTemperature() {
			t := req.Options.Temperature
			p.Temperature = &t
		} else if req.Options.TopP > 0 {
			tp := req.Options.TopP
			p.TopP = &tp
		}
	}
	if len(req.Options.StopSequences) > 0 {
		p.StopSequences = req.Options.StopSequences
	}

	p.System = strings.Join(systemParts, "\n\n")
	return out
}

// strictSchema adapts a JSON Schema to Anthropic structured outputs: every
// object gets additionalProperties:false, and unsupported numeric/string
// length constraints are folded into the description.
func strictSchema(schema any) any {
	raw, err := json.Marshal(schema)
	if err != nil {
		return schema
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return schema
	}
	var walk func(any) any
	walk = func(n any) any {
		switch t := n.(type) {
		case map[string]any:
			var notes []string
			for _, k := range []string{"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf", "minLength", "maxLength", "maxItems"} {
				if val, ok := t[k]; ok {
					notes = append(notes, fmt.Sprintf("%s: %v", k, val))
					delete(t, k)
				}
			}
			if mi, ok := t["minItems"].(float64); ok && mi > 1 {
				notes = append(notes, fmt.Sprintf("minItems: %v", mi))
				delete(t, "minItems")
			}
			if len(notes) > 0 {
				desc, _ := t["description"].(string)
				t["description"] = strings.TrimSpace(desc + " (" + strings.Join(notes, ", ") + ")")
			}
			for k, child := range t {
				t[k] = walk(child)
			}
			_, hasProps := t["properties"]
			if typ, _ := t["type"].(string); typ == "object" || hasProps {
				if ap, ok := t["additionalProperties"]; !ok || ap != false {
					t["additionalProperties"] = false
				}
			}
			return t
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
			return t
		default:
			return n
		}
	}
	return walk(v)
}

// parseContent converts response content blocks into a ModelResponse.
func parseContent(blocks []json.RawMessage, outputTool string) *core.ModelResponse {
	out := &core.ModelResponse{Provider: "anthropic"}
	hasThinking := false
	usedOutputTool := false
	for _, rb := range blocks {
		var b contentBlock
		if json.Unmarshal(rb, &b) != nil {
			continue
		}
		switch b.Type {
		case "text":
			out.Text += b.Text
		case "thinking", "redacted_thinking":
			hasThinking = true
		case "tool_use":
			args := b.Input
			if len(args) == 0 {
				args = json.RawMessage(`{}`)
			}
			if outputTool != "" && b.Name == outputTool {
				out.Text = string(args)
				usedOutputTool = true
				continue
			}
			out.ToolCalls = append(out.ToolCalls, core.ToolCall{ID: b.ID, Name: b.Name, Arguments: args})
		}
	}
	// Thinking blocks must be replayed unchanged on the next turn; keep the
	// raw content so the agent loop can send it back.
	if hasThinking && !usedOutputTool {
		if raw, err := json.Marshal(providerState{Content: blocks}); err == nil {
			out.ProviderMetadata = map[string]json.RawMessage{metadataKey: raw}
		}
	}
	return out
}

func (c *Client) post(ctx context.Context, payload messagesRequest) (*http.Response, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/messages", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-api-key", c.apiKey)
	httpReq.Header.Set("anthropic-version", apiVersion)

	return request.Do(c.httpClient, httpReq, func(resp *http.Response) error {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return apiError(resp.StatusCode, body)
	})
}

// GenerateWithTools executes a native tool-calling request against Anthropic Messages API.
func (c *Client) GenerateWithTools(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	if err := req.ValidateParts("anthropic"); err != nil {
		return nil, err
	}
	built := c.buildRequest(req)
	resp, err := c.post(ctx, built.payload)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	var parsed messagesResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, err
	}

	out := parseContent(parsed.Content, built.outputTool)
	out.FinishReason = parsed.StopReason
	if built.outputTool != "" && len(out.ToolCalls) == 0 && parsed.StopReason == "tool_use" {
		out.FinishReason = "end_turn"
	}
	out.Model = parsed.Model
	out.Usage = parsed.Usage.core()
	return out, nil
}

type streamEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		Model string         `json:"model"`
		Usage anthropicUsage `json:"usage"`
	} `json:"message,omitempty"`
	ContentBlock json.RawMessage `json:"content_block,omitempty"`
	Delta        *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta,omitempty"`
	Usage *anthropicUsage `json:"usage,omitempty"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type streamBlock struct {
	start     map[string]any
	text      strings.Builder
	input     strings.Builder
	thinking  strings.Builder
	signature strings.Builder
}

func (b *streamBlock) finalize() json.RawMessage {
	typ, _ := b.start["type"].(string)
	blk := make(map[string]any, len(b.start))
	for k, v := range b.start {
		blk[k] = v
	}
	switch typ {
	case "text":
		blk["text"] = b.text.String()
		delete(blk, "citations")
	case "tool_use":
		var input any = map[string]any{}
		if s := strings.TrimSpace(b.input.String()); s != "" {
			if json.Unmarshal([]byte(s), &input) != nil {
				input = map[string]any{}
			}
		}
		blk["input"] = input
	case "thinking":
		blk["thinking"] = b.thinking.String()
		if b.signature.Len() > 0 {
			blk["signature"] = b.signature.String()
		}
	}
	raw, _ := json.Marshal(blk)
	return raw
}

// StreamWithTools streams a Messages API request. Text deltas are emitted as
// they arrive; tool calls (assembled from input_json_delta events), the stop
// reason and usage are delivered in the final event.
func (c *Client) StreamWithTools(ctx context.Context, req core.ModelRequest) (<-chan core.ModelStreamEvent, error) {
	if err := req.ValidateParts("anthropic"); err != nil {
		return nil, err
	}
	built := c.buildRequest(req)
	built.payload.Stream = true
	resp, err := c.post(ctx, built.payload)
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

		blocks := map[int]*streamBlock{}
		var usage anthropicUsage
		var model, stopReason string
		var streamErr error

		err := sse.Read(ctx, resp.Body, func(ev sse.Event) bool {
			var e streamEvent
			if json.Unmarshal([]byte(ev.Data), &e) != nil {
				return true
			}
			switch e.Type {
			case "message_start":
				if e.Message != nil {
					model = e.Message.Model
					usage = e.Message.Usage
				}
			case "content_block_start":
				b := &streamBlock{start: map[string]any{}}
				_ = json.Unmarshal(e.ContentBlock, &b.start)
				if t, _ := b.start["text"].(string); t != "" {
					b.text.WriteString(t)
				}
				blocks[e.Index] = b
			case "content_block_delta":
				b := blocks[e.Index]
				if b == nil || e.Delta == nil {
					return true
				}
				switch e.Delta.Type {
				case "text_delta":
					b.text.WriteString(e.Delta.Text)
					if built.outputTool == "" && e.Delta.Text != "" {
						if !send(core.ModelStreamEvent{TextDelta: e.Delta.Text}) {
							return false
						}
					}
				case "input_json_delta":
					b.input.WriteString(e.Delta.PartialJSON)
					id, _ := b.start["id"].(string)
					name, _ := b.start["name"].(string)
					if !send(core.ModelStreamEvent{ToolDelta: &core.ToolDelta{Index: e.Index, ID: id, Name: name, Arguments: e.Delta.PartialJSON}}) {
						return false
					}
				case "thinking_delta":
					b.thinking.WriteString(e.Delta.Thinking)
					if !send(core.ModelStreamEvent{ReasoningDelta: e.Delta.Thinking}) {
						return false
					}
				case "signature_delta":
					b.signature.WriteString(e.Delta.Signature)
				}
			case "message_delta":
				if e.Delta != nil && e.Delta.StopReason != "" {
					stopReason = e.Delta.StopReason
				}
				if e.Usage != nil {
					if e.Usage.OutputTokens > 0 {
						usage.OutputTokens = e.Usage.OutputTokens
					}
					if e.Usage.InputTokens > 0 {
						usage.InputTokens = e.Usage.InputTokens
					}
				}
			case "message_stop":
				return false
			case "error":
				msg := "unknown streaming error"
				if e.Error != nil {
					msg = e.Error.Type + ": " + e.Error.Message
				}
				streamErr = fmt.Errorf("Anthropic stream error: %s", msg)
				return false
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

		idx := make([]int, 0, len(blocks))
		for i := range blocks {
			idx = append(idx, i)
		}
		sort.Ints(idx)
		raw := make([]json.RawMessage, 0, len(idx))
		for _, i := range idx {
			raw = append(raw, blocks[i].finalize())
		}
		out := parseContent(raw, built.outputTool)
		if built.outputTool != "" && out.Text != "" {
			// Structured-output fallback: the answer arrives as tool input.
			if !send(core.ModelStreamEvent{TextDelta: out.Text}) {
				return
			}
		}
		out.FinishReason = stopReason
		if built.outputTool != "" && len(out.ToolCalls) == 0 && stopReason == "tool_use" {
			out.FinishReason = "end_turn"
		}
		out.Model = model
		if out.Model == "" {
			out.Model = c.model
		}
		out.Usage = usage.core()
		send(core.ModelStreamEvent{Response: out})
	}()
	return ch, nil
}
