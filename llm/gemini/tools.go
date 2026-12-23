package gemini

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/nuulabhq/goforest/llm/internal/request"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/internal/sse"
)

// syntheticIDPrefix marks tool call IDs generated locally because the API
// returned none; such IDs are never sent back to Gemini.
const syntheticIDPrefix = "gemini_call_"

// skipSignature is Google's documented placeholder for function calls that
// were not produced by Gemini 3 (e.g. history from another provider).
const skipSignature = "skip_thought_signature_validator"

type textPart struct {
	Text string `json:"text"`
}

type systemContent struct {
	Parts []textPart `json:"parts"`
}

type toolGenerateRequest struct {
	Cache             string                `json:"cachedContent,omitempty"`
	Contents          []toolContent         `json:"contents"`
	SystemInstruction *systemContent        `json:"systemInstruction,omitempty"`
	Tools             []any                 `json:"tools,omitempty"`
	ToolConfig        any                   `json:"toolConfig,omitempty"`
	GenerationConfig  *toolGenerationConfig `json:"generationConfig,omitempty"`
}

type toolContent struct {
	Role  string     `json:"role,omitempty"`
	Parts []toolPart `json:"parts"`
}

type toolPart struct {
	Inline           any                   `json:"inlineData,omitempty"`
	File             any                   `json:"fileData,omitempty"`
	Text             string                `json:"text,omitempty"`
	Thought          bool                  `json:"thought,omitempty"`
	ThoughtSignature string                `json:"thoughtSignature,omitempty"`
	FunctionCall     *geminiFunctionCall   `json:"functionCall,omitempty"`
	FunctionResponse *geminiFunctionResult `json:"functionResponse,omitempty"`
}

type geminiFunctionCall struct {
	ID   string         `json:"id,omitempty"`
	Name string         `json:"name"`
	Args map[string]any `json:"args,omitempty"`
}

type geminiFunctionResult struct {
	ID       string         `json:"id,omitempty"`
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
}

type toolGenerationConfig struct {
	Thinking         any      `json:"thinkingConfig,omitempty"`
	Temperature      *float64 `json:"temperature,omitempty"`
	TopP             *float64 `json:"topP,omitempty"`
	MaxOutputTokens  *int     `json:"maxOutputTokens,omitempty"`
	StopSequences    []string `json:"stopSequences,omitempty"`
	ResponseMimeType string   `json:"responseMimeType,omitempty"`
	ResponseSchema   any      `json:"responseSchema,omitempty"`
}

type usageMetadata struct {
	Cached               int `json:"cachedContentTokenCount"`
	PromptTokenCount     int `json:"promptTokenCount"`
	CandidatesTokenCount int `json:"candidatesTokenCount"`
	ThoughtsTokenCount   int `json:"thoughtsTokenCount"`
	TotalTokenCount      int `json:"totalTokenCount"`
}

func (u *usageMetadata) core() core.Usage {
	if u == nil {
		return core.Usage{}
	}
	out := u.CandidatesTokenCount + u.ThoughtsTokenCount
	total := u.TotalTokenCount
	if total == 0 {
		total = u.PromptTokenCount + out
	}
	return core.Usage{CacheReadTokens: u.Cached, ReasoningTokens: u.ThoughtsTokenCount, InputTokens: u.PromptTokenCount, OutputTokens: out, TotalTokens: total}
}

type toolGenerateResponse struct {
	Candidates []struct {
		Content struct {
			Parts []toolPart `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	PromptFeedback *struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback,omitempty"`
	UsageMetadata *usageMetadata `json:"usageMetadata"`
	ModelVersion  string         `json:"modelVersion"`
}

type errorResponse struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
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
	return fmt.Errorf("Gemini API error (%d): %s", status, msg)
}

func newCallID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return syntheticIDPrefix + hex.EncodeToString(b[:])
}

func (c *Client) buildPayload(req core.ModelRequest) toolGenerateRequest {
	var sys []textPart
	if req.System != "" {
		sys = append(sys, textPart{Text: req.System})
	}
	needsSignature := strings.HasPrefix(c.model, "gemini-3") || strings.Contains(c.model, "/gemini-3")

	contents := make([]toolContent, 0, len(req.Messages))
	var pendingResponses []toolPart
	flush := func() {
		if len(pendingResponses) > 0 {
			contents = append(contents, toolContent{Role: "user", Parts: pendingResponses})
			pendingResponses = nil
		}
	}

	for _, m := range req.Messages {
		switch m.Role {
		case core.RoleSystem:
			sys = append(sys, textPart{Text: m.Content})
			continue
		case core.RoleTool:
			name := m.ToolName
			if name == "" {
				name = m.ToolCallID
			}
			fr := &geminiFunctionResult{Name: name, Response: map[string]any{"result": m.Content}}
			if strings.HasPrefix(m.Content, "Error:") {
				fr.Response = map[string]any{"error": m.Content}
			}
			if m.ToolCallID != "" && !strings.HasPrefix(m.ToolCallID, syntheticIDPrefix) {
				fr.ID = m.ToolCallID
			}
			// All responses for one model turn go in a single content.
			pendingResponses = append(pendingResponses, toolPart{FunctionResponse: fr})
			continue
		}
		flush()

		role := "user"
		if m.Role == core.RoleAssistant {
			role = "model"
		}
		var parts []toolPart
		if m.Content != "" {
			parts = append(parts, toolPart{Text: m.Content})
		}
		for _, p := range m.Parts {
			switch {
			case p.Type == "text":
				parts = append(parts, toolPart{Text: p.Text})
			case p.URL != "":
				parts = append(parts, toolPart{File: map[string]string{"mimeType": p.MIME, "fileUri": p.URL}})
			default:
				parts = append(parts, toolPart{Inline: map[string]string{"mimeType": p.MIME, "data": p.Data}})
			}
		}
		for i, tc := range m.ToolCalls {
			args := map[string]any{}
			if len(tc.Arguments) > 0 {
				_ = json.Unmarshal(tc.Arguments, &args)
			}
			fc := &geminiFunctionCall{Name: tc.Name, Args: args}
			if tc.ID != "" && !strings.HasPrefix(tc.ID, syntheticIDPrefix) {
				fc.ID = tc.ID
			}
			p := toolPart{FunctionCall: fc, ThoughtSignature: tc.Signature}
			if p.ThoughtSignature == "" && needsSignature && i == 0 {
				p.ThoughtSignature = skipSignature
			}
			parts = append(parts, p)
		}
		if len(parts) > 0 {
			contents = append(contents, toolContent{Role: role, Parts: parts})
		}
	}
	flush()

	payload := toolGenerateRequest{Contents: contents}
	if len(sys) > 0 {
		payload.SystemInstruction = &systemContent{Parts: sys}
	}

	if len(req.Tools) > 0 {
		decls := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			decl := map[string]any{
				"name":        t.Name,
				"description": t.Description,
			}
			if params := SanitizeSchema(t.Parameters); params != nil {
				if props, _ := params["properties"].(map[string]any); len(props) > 0 || params["type"] != "object" {
					decl["parameters"] = params
				}
			}
			decls = append(decls, decl)
		}
		payload.Tools = []any{map[string]any{"functionDeclarations": decls}}

		if req.ToolChoice != nil {
			switch req.ToolChoice.Type {
			case core.ToolChoiceAuto:
				payload.ToolConfig = map[string]any{"functionCallingConfig": map[string]any{"mode": "AUTO"}}
			case core.ToolChoiceNone:
				payload.ToolConfig = map[string]any{"functionCallingConfig": map[string]any{"mode": "NONE"}}
			case core.ToolChoiceRequired:
				payload.ToolConfig = map[string]any{"functionCallingConfig": map[string]any{"mode": "ANY"}}
			case core.ToolChoiceSpecific:
				payload.ToolConfig = map[string]any{
					"functionCallingConfig": map[string]any{
						"mode":                 "ANY",
						"allowedFunctionNames": []string{req.ToolChoice.ToolName},
					},
				}
			}
		}
	}

	o := req.Options
	payload.Cache = o.PromptCache
	if o.HasTemperature() || o.MaxTokens > 0 || o.TopP > 0 || len(o.StopSequences) > 0 || req.ResponseFormat != nil {
		cfg := &toolGenerationConfig{}
		if o.HasTemperature() {
			t := o.Temperature
			cfg.Temperature = &t
		}
		if o.MaxTokens > 0 {
			mt := o.MaxTokens
			cfg.MaxOutputTokens = &mt
		}
		if o.TopP > 0 {
			tp := o.TopP
			cfg.TopP = &tp
		}
		if len(o.StopSequences) > 0 {
			cfg.StopSequences = o.StopSequences
		}
		if req.ResponseFormat != nil {
			cfg.ResponseMimeType = "application/json"
			if s := SanitizeSchema(req.ResponseFormat.Schema); s != nil {
				cfg.ResponseSchema = s
			}
		}
		payload.GenerationConfig = cfg
	}
	if o.ThinkingBudget != nil {
		if payload.GenerationConfig == nil {
			payload.GenerationConfig = &toolGenerationConfig{}
		}
		payload.GenerationConfig.Thinking = map[string]any{"thinkingBudget": *o.ThinkingBudget, "includeThoughts": true}
	}
	return payload
}

func (c *Client) do(ctx context.Context, url string, payload any) (*http.Response, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	// The key goes in a header, not the query string, so it never appears
	// in error messages or logs that include the URL.
	if c.vertex {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	} else {
		httpReq.Header.Set("x-goog-api-key", c.apiKey)
	}

	return request.Do(c.httpClient, httpReq, func(resp *http.Response) error {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return apiError(resp.StatusCode, body)
	})
}

func (c *Client) modelURL(model, method string) string {
	model = strings.TrimPrefix(model, "models/")
	return fmt.Sprintf("%s/models/%s:%s", c.baseURL, model, method)
}

// appendParts adds the parts of one response chunk to out, returning the
// visible (non-thought) text they contain.
func appendParts(out *core.ModelResponse, parts []toolPart) string {
	var text strings.Builder
	for _, p := range parts {
		if p.Text != "" && !p.Thought {
			text.WriteString(p.Text)
		}
		if p.FunctionCall != nil {
			args := p.FunctionCall.Args
			if args == nil {
				args = map[string]any{}
			}
			argsBytes, _ := json.Marshal(args)
			id := p.FunctionCall.ID
			if id == "" {
				id = newCallID()
			}
			out.ToolCalls = append(out.ToolCalls, core.ToolCall{
				ID:        id,
				Name:      p.FunctionCall.Name,
				Arguments: argsBytes,
				Signature: p.ThoughtSignature,
			})
		}
	}
	out.Text += text.String()
	return text.String()
}

// GenerateWithTools executes a native function-calling or structured-output request against Gemini.
func (c *Client) GenerateWithTools(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	if err := req.ValidateParts("gemini"); err != nil {
		return nil, err
	}
	resp, err := c.do(ctx, c.modelURL(c.model, "generateContent"), c.buildPayload(req))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	var parsed toolGenerateResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, err
	}
	if len(parsed.Candidates) == 0 {
		if parsed.PromptFeedback != nil && parsed.PromptFeedback.BlockReason != "" {
			return nil, fmt.Errorf("Gemini blocked the prompt: %s", parsed.PromptFeedback.BlockReason)
		}
		return nil, fmt.Errorf("no content returned")
	}

	cand := parsed.Candidates[0]
	out := &core.ModelResponse{
		FinishReason: cand.FinishReason,
		Model:        c.model,
		Provider:     "gemini",
		Usage:        parsed.UsageMetadata.core(),
	}
	if parsed.ModelVersion != "" {
		out.Model = parsed.ModelVersion
	}
	appendParts(out, cand.Content.Parts)
	return out, nil
}

// StreamWithTools streams a request via streamGenerateContent?alt=sse,
// emitting text as each chunk arrives. Function calls, finish reason and usage
// are delivered in the final event.
func (c *Client) StreamWithTools(ctx context.Context, req core.ModelRequest) (<-chan core.ModelStreamEvent, error) {
	if err := req.ValidateParts("gemini"); err != nil {
		return nil, err
	}
	resp, err := c.do(ctx, c.modelURL(c.model, "streamGenerateContent")+"?alt=sse", c.buildPayload(req))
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

		out := &core.ModelResponse{Model: c.model, Provider: "gemini"}
		var streamErr error
		gotCandidate := false
		err := sse.Read(ctx, resp.Body, func(ev sse.Event) bool {
			var chunk toolGenerateResponse
			if json.Unmarshal([]byte(ev.Data), &chunk) != nil {
				var apiErr errorResponse
				if json.Unmarshal([]byte(ev.Data), &apiErr) == nil && apiErr.Error.Message != "" {
					streamErr = fmt.Errorf("Gemini stream error: %s", apiErr.Error.Message)
					return false
				}
				return true
			}
			if chunk.UsageMetadata != nil {
				out.Usage = chunk.UsageMetadata.core()
			}
			if chunk.ModelVersion != "" {
				out.Model = chunk.ModelVersion
			}
			if len(chunk.Candidates) == 0 {
				if chunk.PromptFeedback != nil && chunk.PromptFeedback.BlockReason != "" {
					streamErr = fmt.Errorf("Gemini blocked the prompt: %s", chunk.PromptFeedback.BlockReason)
					return false
				}
				return true
			}
			gotCandidate = true
			cand := chunk.Candidates[0]
			if cand.FinishReason != "" {
				out.FinishReason = cand.FinishReason
			}
			start := len(out.ToolCalls)
			delta := appendParts(out, cand.Content.Parts)
			for _, p := range cand.Content.Parts {
				if p.Thought && p.Text != "" && !send(core.ModelStreamEvent{ReasoningDelta: p.Text}) {
					return false
				}
			}
			for i, call := range out.ToolCalls[start:] {
				if !send(core.ModelStreamEvent{ToolDelta: &core.ToolDelta{Index: start + i, Name: call.Name, ID: call.ID, Arguments: string(call.Arguments)}}) {
					return false
				}
			}
			if delta != "" {
				return send(core.ModelStreamEvent{TextDelta: delta})
			}
			return true
		})
		if streamErr == nil {
			streamErr = err
		}
		if streamErr == nil {
			streamErr = ctx.Err()
		}
		if streamErr == nil && !gotCandidate {
			streamErr = fmt.Errorf("no content returned")
		}
		if streamErr != nil {
			send(core.ModelStreamEvent{Err: streamErr})
			return
		}
		send(core.ModelStreamEvent{Response: out})
	}()
	return ch, nil
}
