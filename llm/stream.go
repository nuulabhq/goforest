package llm

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/internal/request"
	"github.com/nuulabhq/goforest/llm/internal/sse"
)

var _ core.ToolStreamer = (*Native)(nil)

// StreamWithTools streams incremental text, reasoning, and tool-call deltas
// for Ollama (/api/chat NDJSON), OpenAI Responses (/responses SSE), and AWS
// Bedrock ConverseStream (EventStream binary framing).
func (c *Native) StreamWithTools(ctx context.Context, r core.ModelRequest) (<-chan core.ModelStreamEvent, error) {
	if err := r.ValidateParts(c.Provider); err != nil {
		return nil, err
	}
	if c.Model == "" {
		return nil, errors.New("model is required")
	}
	base := strings.TrimRight(c.BaseURL, "/")
	var payload object
	var err error
	switch c.Provider {
	case "ollama":
		if base == "" {
			base = "http://localhost:11434"
		}
		base += "/api/chat"
		payload, err = c.ollama(r)
		if err == nil {
			payload["stream"] = true
		}
	case "responses":
		if base == "" {
			base = "https://api.openai.com/v1"
		}
		base += "/responses"
		payload, err = c.responses(r)
		if err == nil {
			payload["stream"] = true
		}
	case "bedrock":
		if c.AWS.Region == "" || c.AWS.Credentials == nil {
			return nil, errors.New("bedrock requires AWS region and credentials")
		}
		if base == "" {
			base = "https://bedrock-runtime." + c.AWS.Region + ".amazonaws.com"
		}
		base += "/model/" + strings.ReplaceAll(url.PathEscape(c.Model), ":", "%3A") + "/converse-stream"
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Provider == "responses" {
		req.Header.Set("Accept", "text/event-stream")
	}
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
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	resp, err := request.Do(client, req, func(resp *http.Response) error {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("%s HTTP %d: %s", c.Provider, resp.StatusCode, b)
	})
	if err != nil {
		return nil, err
	}

	out := make(chan core.ModelStreamEvent, 32)
	go func() {
		defer close(out)
		defer resp.Body.Close()
		var serr error
		switch c.Provider {
		case "ollama":
			serr = c.streamOllama(ctx, resp.Body, out)
		case "responses":
			serr = c.streamResponses(ctx, resp.Body, out)
		case "bedrock":
			serr = c.streamBedrock(ctx, resp.Body, out)
		}
		if serr != nil && ctx.Err() == nil {
			out <- core.ModelStreamEvent{Err: serr}
		}
	}()
	return out, nil
}

func (c *Native) streamOllama(ctx context.Context, body io.Reader, out chan<- core.ModelStreamEvent) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), 4<<20)
	final := &core.ModelResponse{Model: c.Model, Provider: c.Provider}
	var textBuf strings.Builder
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var chunk struct {
			Message *struct {
				Content  string `json:"content"`
				Thinking string `json:"thinking"`
				Calls    []struct {
					Function struct {
						Name      string          `json:"name"`
						Arguments json.RawMessage `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			Done   bool   `json:"done"`
			Input  int    `json:"prompt_eval_count"`
			Output int    `json:"eval_count"`
			Reason string `json:"done_reason"`
			Error  string `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &chunk); err != nil {
			return err
		}
		if chunk.Error != "" {
			return fmt.Errorf("ollama: %s", chunk.Error)
		}
		if chunk.Message != nil {
			if chunk.Message.Thinking != "" {
				out <- core.ModelStreamEvent{ReasoningDelta: chunk.Message.Thinking}
			}
			if chunk.Message.Content != "" {
				textBuf.WriteString(chunk.Message.Content)
				out <- core.ModelStreamEvent{TextDelta: chunk.Message.Content}
			}
			for _, tc := range chunk.Message.Calls {
				idx := len(final.ToolCalls)
				call := core.ToolCall{
					ID:        fmt.Sprintf("call_%d", idx),
					Name:      tc.Function.Name,
					Arguments: tc.Function.Arguments,
				}
				final.ToolCalls = append(final.ToolCalls, call)
				out <- core.ModelStreamEvent{ToolDelta: &core.ToolDelta{
					Index:     idx,
					ID:        call.ID,
					Name:      call.Name,
					Arguments: string(call.Arguments),
				}}
			}
		}
		if chunk.Done {
			final.FinishReason = chunk.Reason
			final.Usage = core.Usage{
				InputTokens:  chunk.Input,
				OutputTokens: chunk.Output,
				TotalTokens:  chunk.Input + chunk.Output,
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	final.Text = textBuf.String()
	out <- core.ModelStreamEvent{Response: final}
	return nil
}

func (c *Native) streamResponses(ctx context.Context, body io.Reader, out chan<- core.ModelStreamEvent) error {
	final := &core.ModelResponse{Model: c.Model, Provider: c.Provider}
	var textBuf strings.Builder
	type partialCall struct {
		id   string
		name string
		args strings.Builder
	}
	calls := map[int]*partialCall{}
	callOrder := []int{}

	err := sse.Read(ctx, body, func(ev sse.Event) bool {
		if ev.Data == "[DONE]" {
			return false
		}
		var payload struct {
			Type        string `json:"type"`
			Delta       string `json:"delta"`
			OutputIndex int    `json:"output_index"`
			Item        *struct {
				Type   string `json:"type"`
				CallID string `json:"call_id"`
				Name   string `json:"name"`
			} `json:"item"`
			Response *struct {
				Status string `json:"status"`
				Usage  struct {
					core.Usage
					Input struct {
						Cached int `json:"cached_tokens"`
					} `json:"input_tokens_details"`
					Output struct {
						Reasoning int `json:"reasoning_tokens"`
					} `json:"output_tokens_details"`
				} `json:"usage"`
			} `json:"response"`
		}
		if err := json.Unmarshal([]byte(ev.Data), &payload); err != nil {
			return true
		}
		evType := payload.Type
		if evType == "" {
			evType = ev.Name
		}
		switch evType {
		case "response.output_text.delta":
			if payload.Delta != "" {
				textBuf.WriteString(payload.Delta)
				out <- core.ModelStreamEvent{TextDelta: payload.Delta}
			}
		case "response.reasoning_summary_text.delta", "response.reasoning.delta":
			if payload.Delta != "" {
				out <- core.ModelStreamEvent{ReasoningDelta: payload.Delta}
			}
		case "response.output_item.added":
			if payload.Item != nil && payload.Item.Type == "function_call" {
				pc := &partialCall{id: payload.Item.CallID, name: payload.Item.Name}
				calls[payload.OutputIndex] = pc
				callOrder = append(callOrder, payload.OutputIndex)
				out <- core.ModelStreamEvent{ToolDelta: &core.ToolDelta{
					Index: payload.OutputIndex,
					ID:    pc.id,
					Name:  pc.name,
				}}
			}
		case "response.function_call_arguments.delta":
			pc := calls[payload.OutputIndex]
			if pc == nil {
				pc = &partialCall{}
				calls[payload.OutputIndex] = pc
				callOrder = append(callOrder, payload.OutputIndex)
			}
			pc.args.WriteString(payload.Delta)
			out <- core.ModelStreamEvent{ToolDelta: &core.ToolDelta{
				Index:     payload.OutputIndex,
				ID:        pc.id,
				Name:      pc.name,
				Arguments: payload.Delta,
			}}
		case "response.completed":
			if payload.Response != nil {
				final.FinishReason = payload.Response.Status
				final.Usage = payload.Response.Usage.Usage
				final.Usage.CacheReadTokens = payload.Response.Usage.Input.Cached
				final.Usage.ReasoningTokens = payload.Response.Usage.Output.Reasoning
			}
		}
		return true
	})
	if err != nil {
		return err
	}
	final.Text = textBuf.String()
	for _, idx := range callOrder {
		pc := calls[idx]
		final.ToolCalls = append(final.ToolCalls, core.ToolCall{
			ID:        pc.id,
			Name:      pc.name,
			Arguments: json.RawMessage(pc.args.String()),
		})
	}
	out <- core.ModelStreamEvent{Response: final}
	return nil
}

// streamBedrock decodes AWS EventStream binary frames (application/vnd.amazon.eventstream)
// returned by POST /model/{id}/converse-stream without extra SDK dependencies.
func (c *Native) streamBedrock(ctx context.Context, body io.Reader, out chan<- core.ModelStreamEvent) error {
	final := &core.ModelResponse{Model: c.Model, Provider: c.Provider}
	var textBuf strings.Builder
	type partialTool struct {
		id   string
		name string
		args strings.Builder
	}
	toolsByBlock := map[int]*partialTool{}
	var blockOrder []int

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		headers, payload, err := readAWSEventFrame(body)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if headers[":message-type"] == "exception" {
			return fmt.Errorf("bedrock stream exception (%s): %s", headers[":exception-type"], strings.TrimSpace(string(payload)))
		}
		switch headers[":event-type"] {
		case "contentBlockStart":
			var ev struct {
				ContentBlockIndex int `json:"contentBlockIndex"`
				Start             struct {
					ToolUse *struct {
						ToolUseID string `json:"toolUseId"`
						Name      string `json:"name"`
					} `json:"toolUse"`
				} `json:"start"`
			}
			if err := json.Unmarshal(payload, &ev); err == nil && ev.Start.ToolUse != nil {
				pt := &partialTool{id: ev.Start.ToolUse.ToolUseID, name: ev.Start.ToolUse.Name}
				toolsByBlock[ev.ContentBlockIndex] = pt
				blockOrder = append(blockOrder, ev.ContentBlockIndex)
				out <- core.ModelStreamEvent{ToolDelta: &core.ToolDelta{
					Index: ev.ContentBlockIndex,
					ID:    pt.id,
					Name:  pt.name,
				}}
			}
		case "contentBlockDelta":
			var ev struct {
				ContentBlockIndex int `json:"contentBlockIndex"`
				Delta             struct {
					Text             string `json:"text"`
					ReasoningContent *struct {
						Text string `json:"text"`
					} `json:"reasoningContent"`
					ToolUse *struct {
						Input string `json:"input"`
					} `json:"toolUse"`
				} `json:"delta"`
			}
			if err := json.Unmarshal(payload, &ev); err == nil {
				if ev.Delta.Text != "" {
					textBuf.WriteString(ev.Delta.Text)
					out <- core.ModelStreamEvent{TextDelta: ev.Delta.Text}
				}
				if ev.Delta.ReasoningContent != nil && ev.Delta.ReasoningContent.Text != "" {
					out <- core.ModelStreamEvent{ReasoningDelta: ev.Delta.ReasoningContent.Text}
				}
				if ev.Delta.ToolUse != nil && ev.Delta.ToolUse.Input != "" {
					pt := toolsByBlock[ev.ContentBlockIndex]
					if pt == nil {
						pt = &partialTool{}
						toolsByBlock[ev.ContentBlockIndex] = pt
						blockOrder = append(blockOrder, ev.ContentBlockIndex)
					}
					pt.args.WriteString(ev.Delta.ToolUse.Input)
					out <- core.ModelStreamEvent{ToolDelta: &core.ToolDelta{
						Index:     ev.ContentBlockIndex,
						ID:        pt.id,
						Name:      pt.name,
						Arguments: ev.Delta.ToolUse.Input,
					}}
				}
			}
		case "messageStop":
			var ev struct {
				StopReason string `json:"stopReason"`
			}
			if err := json.Unmarshal(payload, &ev); err == nil {
				final.FinishReason = ev.StopReason
			}
		case "metadata":
			var ev struct {
				Usage struct {
					InputTokens           int `json:"inputTokens"`
					OutputTokens          int `json:"outputTokens"`
					TotalTokens           int `json:"totalTokens"`
					CacheReadInputTokens  int `json:"cacheReadInputTokens"`
					CacheWriteInputTokens int `json:"cacheWriteInputTokens"`
				} `json:"usage"`
			}
			if err := json.Unmarshal(payload, &ev); err == nil {
				final.Usage = core.Usage{
					InputTokens:      ev.Usage.InputTokens,
					OutputTokens:     ev.Usage.OutputTokens,
					TotalTokens:      ev.Usage.TotalTokens,
					CacheReadTokens:  ev.Usage.CacheReadInputTokens,
					CacheWriteTokens: ev.Usage.CacheWriteInputTokens,
				}
			}
		}
	}

	final.Text = textBuf.String()
	for _, idx := range blockOrder {
		pt := toolsByBlock[idx]
		final.ToolCalls = append(final.ToolCalls, core.ToolCall{
			ID:        pt.id,
			Name:      pt.name,
			Arguments: json.RawMessage(pt.args.String()),
		})
	}
	out <- core.ModelStreamEvent{Response: final}
	return nil
}

// readAWSEventFrame reads one AWS EventStream binary frame:
// [4B totalLen][4B headersLen][4B preludeCRC][headers...][payload...][4B msgCRC].
func readAWSEventFrame(r io.Reader) (map[string]string, []byte, error) {
	var prelude [12]byte
	if _, err := io.ReadFull(r, prelude[:]); err != nil {
		return nil, nil, err
	}
	totalLen := binary.BigEndian.Uint32(prelude[0:4])
	headersLen := binary.BigEndian.Uint32(prelude[4:8])
	if totalLen < 16 || totalLen > 16<<20 || headersLen > totalLen-16 {
		return nil, nil, fmt.Errorf("invalid eventstream frame lengths total=%d headers=%d", totalLen, headersLen)
	}
	rest := make([]byte, totalLen-12)
	if _, err := io.ReadFull(r, rest); err != nil {
		return nil, nil, err
	}
	headers := parseAWSEventHeaders(rest[:headersLen])
	payload := rest[headersLen : len(rest)-4]
	return headers, payload, nil
}

func parseAWSEventHeaders(buf []byte) map[string]string {
	out := map[string]string{}
	for len(buf) > 0 {
		nameLen := int(buf[0])
		buf = buf[1:]
		if len(buf) < nameLen+1 {
			break
		}
		name := string(buf[:nameLen])
		buf = buf[nameLen:]
		valType := buf[0]
		buf = buf[1:]
		switch valType {
		case 0, 1: // bool true/false (no payload)
		case 2: // byte
			if len(buf) < 1 {
				return out
			}
			buf = buf[1:]
		case 3: // short
			if len(buf) < 2 {
				return out
			}
			buf = buf[2:]
		case 4: // int32
			if len(buf) < 4 {
				return out
			}
			buf = buf[4:]
		case 5, 8: // int64 / timestamp
			if len(buf) < 8 {
				return out
			}
			buf = buf[8:]
		case 6, 7: // bytes / string
			if len(buf) < 2 {
				return out
			}
			l := int(binary.BigEndian.Uint16(buf[:2]))
			buf = buf[2:]
			if len(buf) < l {
				return out
			}
			if valType == 7 {
				out[name] = string(buf[:l])
			}
			buf = buf[l:]
		case 9: // uuid
			if len(buf) < 16 {
				return out
			}
			buf = buf[16:]
		default:
			return out
		}
	}
	return out
}
