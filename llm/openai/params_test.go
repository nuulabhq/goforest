package openai_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/openai"
)

// capture records chat request bodies and answers with a fixed completion.
type capture struct{ bodies []map[string]any }

func (c *capture) handle(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	c.bodies = append(c.bodies, body)
	if body["stream"] == true {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"model":   body["model"],
		"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
	})
}

func (c *capture) last(t *testing.T) map[string]any {
	t.Helper()
	if len(c.bodies) == 0 {
		t.Fatal("no request captured")
	}
	return c.bodies[len(c.bodies)-1]
}

// rewriteTransport sends every request to target, keeping the original host
// visible to the client logic (so base-URL detection sees api.openai.com).
type rewriteTransport struct{ target string }

func (rt rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	out, err := http.NewRequestWithContext(r.Context(), r.Method, rt.target+r.URL.Path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	out.Header = r.Header.Clone()
	return http.DefaultTransport.RoundTrip(out)
}

func TestDefaultModelIsCurrent(t *testing.T) {
	if openai.DefaultModel != "gpt-6.2-sol" {
		t.Fatalf("DefaultModel = %q", openai.DefaultModel)
	}
	rec := &capture{}
	srv := httptest.NewServer(http.HandlerFunc(rec.handle))
	defer srv.Close()

	c := openai.New("k", openai.WithBaseURL(srv.URL))
	if c.Model() != openai.DefaultModel {
		t.Fatalf("Model() = %q", c.Model())
	}
	if _, err := c.Generate(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	if got := rec.last(t)["model"]; got != openai.DefaultModel {
		t.Fatalf("request model = %v", got)
	}
	if _, err := openai.New("k", openai.WithBaseURL(srv.URL), openai.WithModel("my-local-model")).Generate(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	if got := rec.last(t)["model"]; got != "my-local-model" {
		t.Fatalf("WithModel ignored: %v", got)
	}
}

func TestMaxCompletionTokensOnOpenAI(t *testing.T) {
	rec := &capture{}
	srv := httptest.NewServer(http.HandlerFunc(rec.handle))
	defer srv.Close()

	c := openai.New("k", openai.WithHTTPClient(&http.Client{Transport: rewriteTransport{srv.URL}}))
	if p := c.MaxTokensParam(); p != openai.MaxCompletionTokensParam {
		t.Fatalf("default base URL param = %q", p)
	}
	if _, err := c.Generate(context.Background(), "hi", core.WithMaxTokens(123)); err != nil {
		t.Fatal(err)
	}
	body := rec.last(t)
	if body["max_completion_tokens"] != float64(123) {
		t.Fatalf("max_completion_tokens = %v (body %v)", body["max_completion_tokens"], body)
	}
	if _, ok := body["max_tokens"]; ok {
		t.Fatalf("deprecated max_tokens sent to api.openai.com: %v", body)
	}

	// Streaming uses the same payload builder.
	ch, err := c.StreamChat(context.Background(), []core.Message{{Role: core.RoleUser, Content: "x"}}, core.WithMaxTokens(7))
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	if body := rec.last(t); body["max_completion_tokens"] != float64(7) || body["max_tokens"] != nil {
		t.Fatalf("stream body = %v", body)
	}

	// An explicit api.openai.com base URL behaves the same.
	c2 := openai.New("k", openai.WithBaseURL("https://API.openai.com/v1"))
	if p := c2.MaxTokensParam(); p != openai.MaxCompletionTokensParam {
		t.Fatalf("explicit openai base URL param = %q", p)
	}
}

func TestMaxTokensOnCompatibleBaseURL(t *testing.T) {
	rec := &capture{}
	srv := httptest.NewServer(http.HandlerFunc(rec.handle))
	defer srv.Close()

	c := openai.New("k", openai.WithBaseURL(srv.URL))
	if _, err := c.Generate(context.Background(), "hi", core.WithMaxTokens(50)); err != nil {
		t.Fatal(err)
	}
	body := rec.last(t)
	if body["max_tokens"] != float64(50) {
		t.Fatalf("compatible server should get max_tokens: %v", body)
	}
	if _, ok := body["max_completion_tokens"]; ok {
		t.Fatalf("max_completion_tokens sent to compatible server: %v", body)
	}

	// Opt in for proxies of the real OpenAI API.
	c = openai.New("k", openai.WithBaseURL(srv.URL), openai.WithMaxTokensParam(openai.MaxCompletionTokensParam))
	if _, err := c.Generate(context.Background(), "hi", core.WithMaxTokens(9)); err != nil {
		t.Fatal(err)
	}
	if body := rec.last(t); body["max_completion_tokens"] != float64(9) || body["max_tokens"] != nil {
		t.Fatalf("opt-in body = %v", body)
	}

	// Unknown values are ignored; no limit sends neither field.
	c = openai.New("k", openai.WithBaseURL(srv.URL), openai.WithMaxTokensParam("bogus"))
	if c.MaxTokensParam() != openai.MaxTokensParam {
		t.Fatalf("bogus param accepted: %q", c.MaxTokensParam())
	}
	if _, err := c.Generate(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	if body := rec.last(t); body["max_tokens"] != nil || body["max_completion_tokens"] != nil {
		t.Fatalf("token limit sent without WithMaxTokens: %v", body)
	}
}
