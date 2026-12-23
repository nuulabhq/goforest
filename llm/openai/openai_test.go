package openai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/openai"
)

func TestEmbed_DefaultModelBatchOrderAndUsage(t *testing.T) {
	var gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/embeddings" || r.Header.Get("Authorization") != "Bearer k" {
			http.Error(w, "bad request", 400)
			return
		}
		var req struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotModel = req.Model
		// Return out of order to check index sorting.
		data := []map[string]any{}
		for i := len(req.Input) - 1; i >= 0; i-- {
			data = append(data, map[string]any{"index": i, "embedding": []float32{float32(i), 1}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": req.Model, "data": data,
			"usage": map[string]int{"prompt_tokens": 4, "total_tokens": 4},
		})
	}))
	defer srv.Close()

	c := openai.New("k", openai.WithBaseURL(srv.URL))
	var _ core.Embedder = c
	res, err := c.EmbedWithUsage(context.Background(), core.EmbeddingRequest{Texts: []string{"a", "b", "c"}})
	if err != nil {
		t.Fatal(err)
	}
	if gotModel != "text-embedding-3-small" {
		t.Fatalf("model=%q", gotModel)
	}
	for i, e := range res.Embeddings {
		if e[0] != float32(i) {
			t.Fatalf("embedding %d out of order: %v", i, e)
		}
	}
	if res.Usage.InputTokens != 4 || res.Usage.TotalTokens != 4 {
		t.Fatalf("usage=%+v", res.Usage)
	}
	q, err := openai.New("k", openai.WithBaseURL(srv.URL), openai.WithEmbeddingModel("text-embedding-3-large")).EmbedQuery(context.Background(), "q")
	if err != nil || len(q) != 2 || gotModel != "text-embedding-3-large" {
		t.Fatalf("EmbedQuery q=%v model=%q err=%v", q, gotModel, err)
	}
}

func TestStreamWithTools_DeltasToolCallsAndUsage(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "text/event-stream")
		chunks := []string{
			`{"model":"gpt-x","choices":[{"delta":{"content":"Hel"}}]}`,
			`{"choices":[{"delta":{"content":"lo"}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"get_weather","arguments":"{\"ci"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"ty\":\"Paris\"}"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`,
		}
		for _, c := range chunks {
			fmt.Fprintf(w, "data: %s\n\n", c)
			w.(http.Flusher).Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	c := openai.New("k", openai.WithBaseURL(srv.URL))
	events, err := c.StreamWithTools(context.Background(), core.ModelRequest{
		Messages: []core.ChatMessage{{Role: core.RoleUser, Content: "hi"}},
		Tools:    []core.ToolSchema{{Name: "get_weather", Parameters: map[string]any{"type": "object"}}},
	})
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
	if len(deltas) != 2 || final == nil || final.Text != "Hello" {
		t.Fatalf("deltas=%v final=%+v", deltas, final)
	}
	if len(final.ToolCalls) != 1 || final.ToolCalls[0].ID != "call_1" || string(final.ToolCalls[0].Arguments) != `{"city":"Paris"}` {
		t.Fatalf("tool calls=%+v", final.ToolCalls)
	}
	if final.Usage.TotalTokens != 18 || final.FinishReason != "tool_calls" || final.Model != "gpt-x" {
		t.Fatalf("final=%+v", final)
	}
	if so, _ := body["stream_options"].(map[string]any); so["include_usage"] != true {
		t.Fatalf("stream_options not requested: %v", body["stream_options"])
	}
}

func TestStreamChat_IncrementalAndAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer bad" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":{"message":"invalid key"}}`)
			return
		}
		for _, s := range []string{"a", "b", "c"} {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", s)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	ch, err := openai.New("k", openai.WithBaseURL(srv.URL)).StreamChat(context.Background(), []core.Message{{Role: core.RoleUser, Content: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for s := range ch {
		got = append(got, s)
	}
	if len(got) != 3 {
		t.Fatalf("got %v", got)
	}
	if _, err := openai.New("bad", openai.WithBaseURL(srv.URL)).Generate(context.Background(), "x"); err == nil || err.Error() != "OpenAI API error (401): invalid key" {
		t.Fatalf("err=%v", err)
	}
}
