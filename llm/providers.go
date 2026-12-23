// Package llm contains provider adapters for Forest's native model interface.
package llm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/internal/request"
)

type object = map[string]any

// Native supports Ollama /api/chat, Bedrock Converse and OpenAI Responses,
// including incremental streaming via StreamWithTools and StreamChat.
type Native struct {
	Provider, Model, BaseURL, APIKey string
	AWS                              aws.Config
	HTTP                             *http.Client
}

var _ core.ToolLLM = (*Native)(nil)

func (c *Native) Generate(ctx context.Context, prompt string, opts ...core.Option) (string, error) {
	return c.GenerateChat(ctx, []core.Message{{Role: core.RoleUser, Content: prompt}}, opts...)
}
func (c *Native) GenerateChat(ctx context.Context, messages []core.Message, opts ...core.Option) (string, error) {
	var r core.ModelRequest
	for _, opt := range opts {
		opt(&r.Options)
	}
	for _, m := range messages {
		r.Messages = append(r.Messages, core.ChatMessage{Role: m.Role, Content: m.Content, Parts: m.Parts})
	}
	res, err := c.GenerateWithTools(ctx, r)
	if err != nil {
		return "", err
	}
	return res.Text, nil
}
func (c *Native) Stream(ctx context.Context, prompt string, opts ...core.Option) (<-chan string, error) {
	return c.StreamChat(ctx, []core.Message{{Role: core.RoleUser, Content: prompt}}, opts...)
}
func (c *Native) StreamChat(ctx context.Context, messages []core.Message, opts ...core.Option) (<-chan string, error) {
	var r core.ModelRequest
	for _, opt := range opts {
		opt(&r.Options)
	}
	for _, m := range messages {
		r.Messages = append(r.Messages, core.ChatMessage{Role: m.Role, Content: m.Content, Parts: m.Parts})
	}
	events, err := c.StreamWithTools(ctx, r)
	if err != nil {
		return nil, err
	}
	out := make(chan string, 16)
	go func() {
		defer close(out)
		for ev := range events {
			if ev.TextDelta != "" {
				out <- ev.TextDelta
			}
		}
	}()
	return out, nil
}

func (c *Native) GenerateWithTools(ctx context.Context, r core.ModelRequest) (*core.ModelResponse, error) {
	if err := r.ValidateParts(c.Provider); err != nil {
		return nil, err
	}
	base := strings.TrimRight(c.BaseURL, "/")
	var payload object
	var err error
	if c.Model == "" {
		return nil, errors.New("model is required")
	}
	switch c.Provider {
	case "ollama":
		if base == "" {
			base = "http://localhost:11434"
		}
		base += "/api/chat"
		payload, err = c.ollama(r)
	case "responses":
		if base == "" {
			base = "https://api.openai.com/v1"
		}
		base += "/responses"
		payload, err = c.responses(r)
	case "bedrock":
		if c.AWS.Region == "" || c.AWS.Credentials == nil {
			return nil, errors.New("bedrock requires AWS region and credentials")
		}
		if base == "" {
			base = "https://bedrock-runtime." + c.AWS.Region + ".amazonaws.com"
		}
		base += "/model/" + strings.ReplaceAll(url.PathEscape(c.Model), ":", "%3A") + "/converse"
		payload, err = c.converse(r)
	default:
		return nil, fmt.Errorf("unsupported provider %q", c.Provider)
	}
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Provider == "bedrock" {
		creds, err := c.AWS.Credentials.Retrieve(ctx)
		if err != nil {
			return nil, err
		}
		if err := v4.NewSigner().SignHTTP(ctx, creds, req, fmt.Sprintf("%x", sha256.Sum256(body)), "bedrock", c.AWS.Region, time.Now()); err != nil {
			return nil, err
		}
	} else if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 120 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	resp, err := request.Do(client, req, func(resp *http.Response) error {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("%s HTTP %d: %s", c.Provider, resp.StatusCode, b)
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return c.parse(json.NewDecoder(resp.Body))
}

func (c *Native) ollama(r core.ModelRequest) (object, error) {
	msgs := []object{}
	if r.System != "" {
		msgs = append(msgs, object{"role": "system", "content": r.System})
	}
	for _, m := range r.Messages {
		msg := object{"role": m.Role, "content": m.Content}
		var images []string
		var calls []object
		for _, p := range m.Parts {
			switch p.Type {
			case "text":
				msg["content"] = msg["content"].(string) + p.Text
			case "image":
				if p.Data == "" {
					return nil, errors.New("ollama requires inline images")
				}
				images = append(images, p.Data)
			default:
				return nil, fmt.Errorf("unsupported ollama part %q", p.Type)
			}
		}
		if len(images) > 0 {
			msg["images"] = images
		}
		for _, call := range m.ToolCalls {
			calls = append(calls, object{"function": object{"name": call.Name, "arguments": call.Arguments}})
		}
		if len(calls) > 0 {
			msg["tool_calls"] = calls
		}
		if m.ToolName != "" {
			msg["tool_name"] = m.ToolName
		}
		msgs = append(msgs, msg)
	}
	opts := object{}
	o := r.Options
	if o.MaxTokens > 0 {
		opts["num_predict"] = o.MaxTokens
	}
	if o.HasTemperature() {
		opts["temperature"] = o.Temperature
	}
	if o.TopP > 0 {
		opts["top_p"] = o.TopP
	}
	if len(o.StopSequences) > 0 {
		opts["stop"] = o.StopSequences
	}
	out := object{"model": c.Model, "messages": msgs, "stream": false, "options": opts}
	if o.ReasoningEffort != "" {
		out["think"] = o.ReasoningEffort
	}
	if len(r.Tools) > 0 {
		var tools []object
		for _, t := range r.Tools {
			tools = append(tools, object{"type": "function", "function": t})
		}
		out["tools"] = tools
	}
	if rf := r.ResponseFormat; rf != nil {
		if rf.Schema != nil {
			out["format"] = rf.Schema
		} else {
			out["format"] = "json"
		}
	}
	return out, nil
}

func (c *Native) responses(r core.ModelRequest) (object, error) {
	input := []object{}
	for _, m := range r.Messages {
		if m.Role == core.RoleTool {
			input = append(input, object{"type": "function_call_output", "call_id": m.ToolCallID, "output": m.Content})
			continue
		}
		if len(m.Parts) == 0 {
			if m.Content != "" {
				input = append(input, object{"role": m.Role, "content": m.Content})
			}
		} else {
			var parts []object
			if m.Content != "" {
				parts = append(parts, object{"type": "input_text", "text": m.Content})
			}
			for _, p := range m.Parts {
				switch p.Type {
				case "text":
					parts = append(parts, object{"type": "input_text", "text": p.Text})
				case "image":
					parts = append(parts, object{"type": "input_image", "image_url": p.URI()})
				case "file":
					if p.URL != "" {
						parts = append(parts, object{"type": "input_file", "file_url": p.URL})
					} else {
						parts = append(parts, object{"type": "input_file", "file_data": p.URI(), "filename": p.Filename})
					}
				default:
					return nil, fmt.Errorf("unsupported Responses part %q", p.Type)
				}
			}
			input = append(input, object{"role": m.Role, "content": parts})
		}
		for _, call := range m.ToolCalls {
			input = append(input, object{"type": "function_call", "call_id": call.ID, "name": call.Name, "arguments": string(call.Arguments)})
		}
	}
	out := object{"model": c.Model, "input": input, "store": false}
	if r.System != "" {
		out["instructions"] = r.System
	}
	o := r.Options
	if o.MaxTokens > 0 {
		out["max_output_tokens"] = o.MaxTokens
	}
	if o.HasTemperature() {
		out["temperature"] = o.Temperature
	}
	if o.ReasoningEffort != "" {
		out["reasoning"] = object{"effort": o.ReasoningEffort}
	}
	if o.PromptCache != "" {
		out["prompt_cache_key"] = o.PromptCache
	}
	if len(r.Tools) > 0 {
		var tools []object
		for _, t := range r.Tools {
			tools = append(tools, object{"type": "function", "name": t.Name, "description": t.Description, "parameters": t.Parameters, "strict": false})
		}
		out["tools"] = tools
	}
	if rf := r.ResponseFormat; rf != nil {
		format := object{"type": rf.Type}
		if rf.Schema != nil {
			format["name"] = rf.Name
			format["schema"] = rf.Schema
			format["strict"] = rf.Strict
		}
		out["text"] = object{"format": format}
	}
	return out, nil
}

func (c *Native) converse(r core.ModelRequest) (object, error) {
	var messages, system []object
	if r.System != "" {
		system = append(system, object{"text": r.System})
	}
	for _, m := range r.Messages {
		if m.Role == core.RoleSystem {
			system = append(system, object{"text": m.Content})
			continue
		}
		role := m.Role
		blocks := []object{}
		if role == core.RoleTool {
			role = core.RoleUser
			blocks = append(blocks, object{"toolResult": object{"toolUseId": m.ToolCallID, "content": []object{{"text": m.Content}}}})
		} else if m.Content != "" {
			blocks = append(blocks, object{"text": m.Content})
		}
		for _, p := range m.Parts {
			if p.Type == "text" {
				blocks = append(blocks, object{"text": p.Text})
				continue
			}
			if p.Type != "image" || p.Data == "" {
				return nil, errors.New("Converse supports text and inline image parts")
			}
			blocks = append(blocks, object{"image": object{"format": strings.TrimPrefix(p.MIME, "image/"), "source": object{"bytes": p.Data}}})
		}
		for _, call := range m.ToolCalls {
			blocks = append(blocks, object{"toolUse": object{"toolUseId": call.ID, "name": call.Name, "input": call.Arguments}})
		}
		if n := len(messages); n > 0 && messages[n-1]["role"] == role {
			messages[n-1]["content"] = append(messages[n-1]["content"].([]object), blocks...)
		} else {
			messages = append(messages, object{"role": role, "content": blocks})
		}
	}
	cfg := object{}
	o := r.Options
	if o.MaxTokens > 0 {
		cfg["maxTokens"] = o.MaxTokens
	}
	if o.HasTemperature() {
		cfg["temperature"] = o.Temperature
	}
	if o.TopP > 0 {
		cfg["topP"] = o.TopP
	}
	if len(o.StopSequences) > 0 {
		cfg["stopSequences"] = o.StopSequences
	}
	out := object{"messages": messages, "inferenceConfig": cfg}
	if len(system) > 0 {
		out["system"] = system
	}
	if len(r.Tools) > 0 {
		var tools []object
		for _, t := range r.Tools {
			tools = append(tools, object{"toolSpec": object{"name": t.Name, "description": t.Description, "inputSchema": object{"json": t.Parameters}}})
		}
		out["toolConfig"] = object{"tools": tools}
	}
	return out, nil
}

func (c *Native) parse(dec *json.Decoder) (*core.ModelResponse, error) {
	out := &core.ModelResponse{Model: c.Model, Provider: c.Provider}
	switch c.Provider {
	case "ollama":
		var v struct {
			Message *struct {
				Content string
				Calls   []struct {
					Function struct {
						Name      string
						Arguments json.RawMessage
					}
				} `json:"tool_calls"`
			}
			Input  int    `json:"prompt_eval_count"`
			Output int    `json:"eval_count"`
			Reason string `json:"done_reason"`
			Error  string
		}
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if v.Error != "" || v.Message == nil {
			return nil, fmt.Errorf("ollama: missing message: %s", v.Error)
		}
		out.Text = v.Message.Content
		out.FinishReason = v.Reason
		out.Usage = core.Usage{InputTokens: v.Input, OutputTokens: v.Output, TotalTokens: v.Input + v.Output}
		for i, t := range v.Message.Calls {
			out.ToolCalls = append(out.ToolCalls, core.ToolCall{ID: fmt.Sprintf("call_%d", i), Name: t.Function.Name, Arguments: t.Function.Arguments})
		}
	case "responses":
		var v struct {
			Status string
			Output []struct {
				Type, Name, Arguments string
				ID                    string `json:"call_id"`
				Content               []struct{ Type, Text string }
			}
			Usage struct {
				core.Usage
				Input struct {
					Cached int `json:"cached_tokens"`
				} `json:"input_tokens_details"`
				Output struct {
					Reasoning int `json:"reasoning_tokens"`
				} `json:"output_tokens_details"`
			}
		}
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if v.Status == "failed" || len(v.Output) == 0 {
			return nil, errors.New("no Responses output")
		}
		out.FinishReason = v.Status
		out.Usage = v.Usage.Usage
		out.Usage.CacheReadTokens = v.Usage.Input.Cached
		out.Usage.ReasoningTokens = v.Usage.Output.Reasoning
		for _, item := range v.Output {
			if item.Type == "function_call" {
				out.ToolCalls = append(out.ToolCalls, core.ToolCall{ID: item.ID, Name: item.Name, Arguments: json.RawMessage(item.Arguments)})
			}
			for _, p := range item.Content {
				if p.Type == "output_text" {
					out.Text += p.Text
				}
			}
		}
	case "bedrock":
		var v struct {
			StopReason string
			Usage      struct{ InputTokens, OutputTokens, TotalTokens, CacheReadInputTokens, CacheWriteInputTokens int }
			Output     struct {
				Message struct {
					Content []struct {
						Text    string
						ToolUse *struct {
							ToolUseID, Name string
							Input           json.RawMessage
						}
					}
				}
			}
		}
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if len(v.Output.Message.Content) == 0 {
			return nil, errors.New("no Converse output")
		}
		out.FinishReason = v.StopReason
		out.Usage = core.Usage{InputTokens: v.Usage.InputTokens, OutputTokens: v.Usage.OutputTokens, TotalTokens: v.Usage.TotalTokens, CacheReadTokens: v.Usage.CacheReadInputTokens, CacheWriteTokens: v.Usage.CacheWriteInputTokens}
		for _, p := range v.Output.Message.Content {
			out.Text += p.Text
			if t := p.ToolUse; t != nil {
				out.ToolCalls = append(out.ToolCalls, core.ToolCall{ID: t.ToolUseID, Name: t.Name, Arguments: t.Input})
			}
		}
	}
	return out, nil
}
