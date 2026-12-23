package anthropic_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/anthropic"
)

// fakeServer records request bodies and replies with a fixed JSON response.
type fakeServer struct {
	mu     sync.Mutex
	bodies []map[string]any
	reply  string
	srv    *httptest.Server
}

func newFake(t *testing.T, reply string) *fakeServer {
	f := &fakeServer{reply: reply}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		f.mu.Unlock()
		if r.Header.Get("x-api-key") != "k" || r.Header.Get("anthropic-version") == "" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"type":"error","error":{"type":"authentication_error","message":"bad key"}}`)
			return
		}
		fmt.Fprint(w, f.reply)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeServer) last() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[len(f.bodies)-1]
}

const textReply = `{"model":"m","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":3,"output_tokens":2}}`

func TestDefaultModelIsCurrent(t *testing.T) {
	f := newFake(t, textReply)
	if _, err := anthropic.New("k", anthropic.WithBaseURL(f.srv.URL)).Generate(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	if got := f.last()["model"]; got != "claude-sonnet-5-5" || anthropic.DefaultModel != "claude-sonnet-5-5" {
		t.Fatalf("model=%v", got)
	}
}

func TestGenerateChat_ConcatenatesTextAfterThinking(t *testing.T) {
	f := newFake(t, `{"model":"m","stop_reason":"end_turn","content":[
		{"type":"thinking","thinking":"","signature":"sig"},
		{"type":"text","text":"Hello, "},
		{"type":"text","text":"world"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	out, err := anthropic.New("k", anthropic.WithBaseURL(f.srv.URL)).GenerateChat(context.Background(), []core.Message{
		{Role: core.RoleSystem, Content: "sys"}, {Role: core.RoleUser, Content: "hi"},
	})
	if err != nil || out != "Hello, world" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestSamplingParams(t *testing.T) {
	f := newFake(t, textReply)
	opts := []core.Option{core.WithTemperature(0.5), core.WithTopP(0.9)}

	// Current models reject custom sampling entirely.
	_, _ = anthropic.New("k", anthropic.WithBaseURL(f.srv.URL)).Generate(context.Background(), "x", opts...)
	if _, ok := f.last()["temperature"]; ok {
		t.Fatalf("temperature sent to claude-sonnet-5-5: %v", f.last())
	}
	if _, ok := f.last()["top_p"]; ok {
		t.Fatalf("top_p sent to claude-sonnet-5-5")
	}

	// Older models: never both.
	_, _ = anthropic.New("k", anthropic.WithBaseURL(f.srv.URL), anthropic.WithModel("claude-sonnet-4-6")).Generate(context.Background(), "x", opts...)
	if f.last()["temperature"] != 0.5 {
		t.Fatalf("temperature missing: %v", f.last())
	}
	if _, ok := f.last()["top_p"]; ok {
		t.Fatal("both temperature and top_p sent")
	}
	_, _ = anthropic.New("k", anthropic.WithBaseURL(f.srv.URL), anthropic.WithModel("claude-sonnet-4-6")).Generate(context.Background(), "x", core.WithTopP(0.9))
	if f.last()["top_p"] != 0.9 {
		t.Fatalf("top_p alone should be sent: %v", f.last())
	}
}

func toolReq(choice *core.ToolChoice) core.ModelRequest {
	return core.ModelRequest{
		Messages:   []core.ChatMessage{{Role: core.RoleUser, Content: "x"}},
		Tools:      []core.ToolSchema{{Name: "lookup", Parameters: map[string]any{"type": "object"}}},
		ToolChoice: choice,
	}
}

func TestToolChoiceMapping(t *testing.T) {
	f := newFake(t, textReply)
	ctx := context.Background()
	cur := anthropic.New("k", anthropic.WithBaseURL(f.srv.URL))
	old := anthropic.New("k", anthropic.WithBaseURL(f.srv.URL), anthropic.WithModel("claude-haiku-4-5"))

	_, _ = cur.GenerateWithTools(ctx, toolReq(&core.ToolChoice{Type: core.ToolChoiceNone}))
	if tc := f.last()["tool_choice"].(map[string]any); tc["type"] != "none" {
		t.Fatalf("none mapped to %v", tc)
	}

	_, _ = cur.GenerateWithTools(ctx, toolReq(&core.ToolChoice{Type: core.ToolChoiceSpecific, ToolName: "lookup"}))
	body := f.last()
	if tc := body["tool_choice"].(map[string]any); tc["type"] != "auto" {
		t.Fatalf("forced choice sent to model that rejects it: %v", tc)
	}
	if !strings.Contains(body["system"].(string), "`lookup`") {
		t.Fatalf("missing tool instruction in system: %v", body["system"])
	}

	_, _ = old.GenerateWithTools(ctx, toolReq(&core.ToolChoice{Type: core.ToolChoiceRequired}))
	if tc := f.last()["tool_choice"].(map[string]any); tc["type"] != "any" {
		t.Fatalf("required on older model mapped to %v", tc)
	}

	// No tools: tool_choice must not be sent.
	_, _ = cur.GenerateWithTools(ctx, core.ModelRequest{
		Messages: []core.ChatMessage{{Role: core.RoleUser, Content: "x"}}, ToolChoice: &core.ToolChoice{Type: core.ToolChoiceNone},
	})
	if _, ok := f.last()["tool_choice"]; ok {
		t.Fatal("tool_choice sent without tools")
	}
}

func TestStructuredOutput_NativeAndToolFallback(t *testing.T) {
	schema := map[string]any{
		"type":       "object",
		"properties": map[string]any{"name": map[string]any{"type": "string", "maxLength": 10}},
		"required":   []string{"name"},
	}
	rf := &core.ResponseFormat{Type: "json_schema", Name: "person", Schema: schema}

	f := newFake(t, `{"model":"m","stop_reason":"end_turn","content":[{"type":"text","text":"{\"name\":\"Ada\"}"}],"usage":{}}`)
	res, err := anthropic.New("k", anthropic.WithBaseURL(f.srv.URL)).GenerateWithTools(context.Background(), core.ModelRequest{
		Messages: []core.ChatMessage{{Role: core.RoleUser, Content: "x"}}, ResponseFormat: rf,
	})
	if err != nil || res.Text != `{"name":"Ada"}` {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	format := f.last()["output_config"].(map[string]any)["format"].(map[string]any)
	sent := format["schema"].(map[string]any)
	if format["type"] != "json_schema" || sent["additionalProperties"] != false {
		t.Fatalf("output_config.format=%v", format)
	}
	if _, ok := sent["properties"].(map[string]any)["name"].(map[string]any)["maxLength"]; ok {
		t.Fatal("unsupported maxLength not stripped")
	}

	f2 := newFake(t, `{"model":"m","stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1","name":"person","input":{"name":"Ada"}}],"usage":{}}`)
	res, err = anthropic.New("k", anthropic.WithBaseURL(f2.srv.URL), anthropic.WithModel("claude-3-5-haiku-latest")).GenerateWithTools(context.Background(), core.ModelRequest{
		Messages: []core.ChatMessage{{Role: core.RoleUser, Content: "x"}}, ResponseFormat: rf,
	})
	if err != nil || res.Text != `{"name":"Ada"}` || len(res.ToolCalls) != 0 || res.FinishReason != "end_turn" {
		t.Fatalf("fallback res=%+v err=%v", res, err)
	}
	body := f2.last()
	if _, ok := body["output_config"]; ok {
		t.Fatal("output_config sent to model without structured outputs")
	}
	if tc := body["tool_choice"].(map[string]any); tc["name"] != "person" {
		t.Fatalf("fallback tool not forced: %v", tc)
	}
}

func TestThinkingBlocksReplayedAndToolResultsGrouped(t *testing.T) {
	f := newFake(t, `{"model":"m","stop_reason":"tool_use","content":[
		{"type":"thinking","thinking":"","signature":"SIG"},
		{"type":"tool_use","id":"a","name":"lookup","input":{"q":1}},
		{"type":"tool_use","id":"b","name":"lookup","input":{"q":2}}],"usage":{"input_tokens":5,"output_tokens":5}}`)
	c := anthropic.New("k", anthropic.WithBaseURL(f.srv.URL))
	first, err := c.GenerateWithTools(context.Background(), toolReq(nil))
	if err != nil || len(first.ToolCalls) != 2 || first.ProviderMetadata["anthropic"] == nil {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	if first.Usage.TotalTokens != 10 {
		t.Fatalf("usage=%+v", first.Usage)
	}

	history := []core.ChatMessage{
		{Role: core.RoleUser, Content: "x"},
		{Role: core.RoleAssistant, ToolCalls: first.ToolCalls, ProviderMetadata: first.ProviderMetadata},
		{Role: core.RoleTool, ToolCallID: "a", ToolName: "lookup", Content: "1"},
		{Role: core.RoleTool, ToolCallID: "b", ToolName: "lookup", Content: "Error: boom"},
	}
	_, _ = c.GenerateWithTools(context.Background(), core.ModelRequest{Messages: history})
	msgs := f.last()["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("expected user, assistant, single tool_result user message; got %d: %v", len(msgs), msgs)
	}
	asst := msgs[1].(map[string]any)["content"].([]any)
	if asst[0].(map[string]any)["type"] != "thinking" || asst[0].(map[string]any)["signature"] != "SIG" {
		t.Fatalf("thinking block not replayed first: %v", asst)
	}
	results := msgs[2].(map[string]any)["content"].([]any)
	if len(results) != 2 || results[1].(map[string]any)["is_error"] != true {
		t.Fatalf("tool results not grouped: %v", results)
	}
}

func TestStreamWithTools_SSE(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(raw), `"stream":true`) {
			http.Error(w, "not streaming", 400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`event: message_start` + "\n" + `data: {"type":"message_start","message":{"model":"claude-sonnet-5-5","usage":{"input_tokens":12,"output_tokens":1}}}`,
			`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"S"}}`,
			`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
			`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hi "}}`,
			`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"there"}}`,
			`data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"tu1","name":"lookup","input":{}}}`,
			`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"q\":"}}`,
			`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"42}"}}`,
			`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`,
			`data: {"type":"message_stop"}`,
		}
		for _, e := range events {
			fmt.Fprintf(w, "%s\n\n", e)
			w.(http.Flusher).Flush()
		}
	}))
	defer srv.Close()

	events, err := anthropic.New("k", anthropic.WithBaseURL(srv.URL)).StreamWithTools(context.Background(), toolReq(nil))
	if err != nil {
		t.Fatal(err)
	}
	var deltas []string
	var final *core.ModelResponse
	for ev := range events {
		if ev.Err != nil {
			t.Fatal(ev.Err)
		}
		if ev.TextDelta != "" {
			deltas = append(deltas, ev.TextDelta)
		}
		if ev.Response != nil {
			final = ev.Response
		}
	}
	if strings.Join(deltas, "|") != "Hi |there" || final == nil || final.Text != "Hi there" {
		t.Fatalf("deltas=%v final=%+v", deltas, final)
	}
	if len(final.ToolCalls) != 1 || string(final.ToolCalls[0].Arguments) != `{"q":42}` || final.FinishReason != "tool_use" {
		t.Fatalf("final=%+v", final)
	}
	if final.Usage.InputTokens != 12 || final.Usage.OutputTokens != 9 || final.ProviderMetadata["anthropic"] == nil {
		t.Fatalf("usage/metadata: %+v", final)
	}
}

func TestAPIErrorMessage(t *testing.T) {
	f := newFake(t, textReply)
	_, err := anthropic.New("bad", anthropic.WithBaseURL(f.srv.URL)).Generate(context.Background(), "x")
	if err == nil || err.Error() != "Anthropic API error (401): bad key" {
		t.Fatalf("err=%v", err)
	}
}
