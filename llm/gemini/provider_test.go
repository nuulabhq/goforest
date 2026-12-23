package gemini_test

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
	"time"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/gemini"
)

func TestAPIKeyFromEnv_PrefersGeminiKey(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "gemini-key")
	t.Setenv("GOOGLE_API_KEY", "google-key")
	if got := gemini.APIKeyFromEnv(); got != "gemini-key" {
		t.Fatalf("got %q", got)
	}
	var seen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("x-goog-api-key")
		if r.URL.Query().Get("key") != "" {
			t.Errorf("API key sent in query string")
		}
		fmt.Fprint(w, `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`)
	}))
	defer srv.Close()
	if _, err := gemini.New("", gemini.WithBaseURL(srv.URL)).Generate(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if seen != "gemini-key" {
		t.Fatalf("New(\"\") used %q", seen)
	}
	t.Setenv("GEMINI_API_KEY", "")
	if got := gemini.APIKeyFromEnv(); got != "google-key" {
		t.Fatalf("fallback got %q", got)
	}
}

func TestSanitizeSchema(t *testing.T) {
	in := map[string]any{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"name":  map[string]any{"type": []any{"string", "null"}},
			"kind":  map[string]any{"const": "a"},
			"tags":  map[string]any{"type": "array", "items": map[string]any{"$ref": "#/$defs/Tag"}},
			"extra": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
		},
		"required": []any{"name", "missing"},
		"$defs":    map[string]any{"Tag": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"v": map[string]any{"type": "integer", "enum": []any{1, 2}}}}},
	}
	out := gemini.SanitizeSchema(in)
	raw, _ := json.Marshal(out)
	s := string(raw)
	for _, bad := range []string{"additionalProperties", "$schema", "$defs", "$ref", "const", "missing"} {
		if strings.Contains(s, bad) {
			t.Fatalf("%q survived sanitizing: %s", bad, s)
		}
	}
	props := out["properties"].(map[string]any)
	if n := props["name"].(map[string]any); n["type"] != "string" || n["nullable"] != true {
		t.Fatalf("nullable type: %v", n)
	}
	if k := props["kind"].(map[string]any); k["type"] != "string" || len(k["enum"].([]any)) != 1 {
		t.Fatalf("const: %v", k)
	}
	tag := props["tags"].(map[string]any)["items"].(map[string]any)
	if tag["type"] != "object" || tag["properties"].(map[string]any)["v"] == nil {
		t.Fatalf("$ref not inlined: %v", tag)
	}
}

func TestGenerateWithTools_SchemaSignaturesAndGroupedResponses(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		mu.Lock()
		bodies = append(bodies, b)
		mu.Unlock()
		if !strings.HasSuffix(r.URL.Path, "/models/gemini-3-flash-preview:generateContent") {
			http.Error(w, "bad path "+r.URL.Path, 404)
			return
		}
		fmt.Fprint(w, `{"candidates":[{"finishReason":"STOP","content":{"parts":[
			{"text":"thinking...","thought":true},
			{"functionCall":{"name":"lookup","args":{"q":1}},"thoughtSignature":"SIG1"},
			{"functionCall":{"id":"fc-2","name":"lookup","args":{"q":2}}}]}}],
			"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2,"thoughtsTokenCount":3,"totalTokenCount":9}}`)
	}))
	defer srv.Close()

	c := gemini.New("k", gemini.WithBaseURL(srv.URL))
	resp, err := c.GenerateWithTools(context.Background(), core.ModelRequest{
		Messages: []core.ChatMessage{{Role: core.RoleUser, Content: "x"}},
		Tools: []core.ToolSchema{{Name: "lookup", Parameters: map[string]any{
			"type": "object", "additionalProperties": false,
			"properties": map[string]any{"q": map[string]any{"type": "integer"}},
		}}},
		ResponseFormat: &core.ResponseFormat{Type: "json_schema", Schema: map[string]any{
			"type": "object", "additionalProperties": false, "properties": map[string]any{"a": map[string]any{"type": "string"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "" || len(resp.ToolCalls) != 2 || resp.ToolCalls[0].Signature != "SIG1" || resp.ToolCalls[1].ID != "fc-2" {
		t.Fatalf("resp=%+v", resp)
	}
	if resp.ToolCalls[0].ID == resp.ToolCalls[1].ID || resp.ToolCalls[0].ID == "" {
		t.Fatalf("tool call IDs must be unique: %+v", resp.ToolCalls)
	}
	if resp.Usage.OutputTokens != 5 || resp.Usage.TotalTokens != 9 {
		t.Fatalf("usage=%+v", resp.Usage)
	}
	first, _ := json.Marshal(bodies[0])
	if strings.Contains(string(first), "additionalProperties") {
		t.Fatalf("unsanitized schema sent: %s", first)
	}

	// Next turn: signature echoed, both function responses in one content.
	_, _ = c.GenerateWithTools(context.Background(), core.ModelRequest{Messages: []core.ChatMessage{
		{Role: core.RoleUser, Content: "x"},
		{Role: core.RoleAssistant, ToolCalls: resp.ToolCalls},
		{Role: core.RoleTool, ToolCallID: resp.ToolCalls[0].ID, ToolName: "lookup", Content: "1"},
		{Role: core.RoleTool, ToolCallID: resp.ToolCalls[1].ID, ToolName: "lookup", Content: "2"},
	}})
	contents := bodies[1]["contents"].([]any)
	if len(contents) != 3 {
		t.Fatalf("expected 3 contents, got %d", len(contents))
	}
	modelParts := contents[1].(map[string]any)["parts"].([]any)
	if modelParts[0].(map[string]any)["thoughtSignature"] != "SIG1" {
		t.Fatalf("thought signature not echoed: %v", modelParts)
	}
	if _, hasID := modelParts[0].(map[string]any)["functionCall"].(map[string]any)["id"]; hasID {
		t.Fatal("synthetic call id sent to Gemini")
	}
	respParts := contents[2].(map[string]any)["parts"].([]any)
	if len(respParts) != 2 || respParts[1].(map[string]any)["functionResponse"].(map[string]any)["id"] != "fc-2" {
		t.Fatalf("function responses not grouped: %v", respParts)
	}
}

// Streaming must deliver the first chunk before the response finishes.
func TestStreamChat_IsIncrementalSSE(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, ":streamGenerateContent") || r.URL.Query().Get("alt") != "sse" {
			http.Error(w, "expected streamGenerateContent?alt=sse", 400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Hel\"}]}}]}\n\n")
		w.(http.Flusher).Flush()
		<-release
		fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"lo\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":2,\"candidatesTokenCount\":2,\"totalTokenCount\":4}}\n\n")
	}))
	defer srv.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	events, err := gemini.New("k", gemini.WithBaseURL(srv.URL)).StreamWithTools(context.Background(), core.ModelRequest{
		Messages: []core.ChatMessage{{Role: core.RoleUser, Content: "x"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-events:
		if ev.TextDelta != "Hel" {
			t.Fatalf("first event=%+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("first chunk not delivered before the response completed (stream is buffered)")
	}
	close(release)
	var final *core.ModelResponse
	for ev := range events {
		if ev.Err != nil {
			t.Fatal(ev.Err)
		}
		if ev.Response != nil {
			final = ev.Response
		}
	}
	if final == nil || final.Text != "Hello" || final.Usage.TotalTokens != 4 || final.FinishReason != "STOP" {
		t.Fatalf("final=%+v", final)
	}
}

func TestEmbeddings(t *testing.T) {
	type call struct {
		path string
		body map[string]any
	}
	var mu sync.Mutex
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		mu.Lock()
		calls = append(calls, call{r.URL.Path, b})
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, ":embedContent"):
			fmt.Fprint(w, `{"embedding":{"values":[0.1,0.2]}}`)
		case strings.HasSuffix(r.URL.Path, ":batchEmbedContents"):
			reqs := b["requests"].([]any)
			var embs []string
			for range reqs {
				embs = append(embs, `{"values":[1,2,3]}`)
			}
			fmt.Fprintf(w, `{"embeddings":[%s]}`, strings.Join(embs, ","))
		default:
			http.Error(w, "unexpected", 404)
		}
	}))
	defer srv.Close()

	c := gemini.New("k", gemini.WithBaseURL(srv.URL))
	var _ core.Embedder = c
	q, err := c.EmbedQuery(context.Background(), "query")
	if err != nil || len(q) != 2 {
		t.Fatalf("q=%v err=%v", q, err)
	}
	if !strings.HasSuffix(calls[0].path, "/models/gemini-embedding-001:embedContent") || calls[0].body["taskType"] != "RETRIEVAL_QUERY" {
		t.Fatalf("embedContent call=%+v", calls[0])
	}
	texts := make([]string, 150)
	for i := range texts {
		texts[i] = "doc"
	}
	docs, err := c.Embed(context.Background(), texts)
	if err != nil || len(docs) != 150 {
		t.Fatalf("docs=%d err=%v", len(docs), err)
	}
	if len(calls) != 3 || !strings.HasSuffix(calls[1].path, ":batchEmbedContents") {
		t.Fatalf("expected 2 batch calls (100+50), got %+v", calls)
	}
	first := calls[1].body["requests"].([]any)[0].(map[string]any)
	if first["taskType"] != "RETRIEVAL_DOCUMENT" || first["model"] != "models/gemini-embedding-001" {
		t.Fatalf("batch request=%v", first)
	}
}
