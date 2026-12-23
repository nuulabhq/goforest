package llm_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm"
	"github.com/nuulabhq/goforest/llm/anthropic"
	"github.com/nuulabhq/goforest/llm/gemini"
	"github.com/nuulabhq/goforest/llm/openai"
)

func TestProviders(t *testing.T) {
	for _, tc := range []struct{ name, path, key, body string }{
		{"ollama", "/api/chat", "images", `{"message":{"content":"ok"},"prompt_eval_count":2,"eval_count":1}`},
		{"responses", "/responses", "input_image", `{"output":[{"content":[{"type":"output_text","text":"ok"}]}],"usage":{"total_tokens":3}}`},
		{"bedrock", "/model/m/converse", "image", `{"output":{"message":{"content":[{"text":"ok"}]}},"usage":{"totalTokens":3}}`},
		{"azure", "/openai/deployments/m/chat/completions", "image_url", `{"choices":[{"message":{"content":"ok"}}],"usage":{"total_tokens":3}}`},
		{"anthropic", "/messages", "cache_control", `{"content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"cache_read_input_tokens":2}}`},
		{"vertex", "/models/m:generateContent", "inlineData", `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}],"usageMetadata":{"totalTokenCount":3}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.path {
					t.Error(r.URL)
				}
				var raw json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&raw); err != nil || !strings.Contains(string(raw), tc.key) || !strings.Contains(string(raw), "aGk=") {
					t.Errorf("payload %s: %v", raw, err)
				}
				auth := r.Header.Get("Authorization")
				switch tc.name {
				case "bedrock":
					if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") {
						t.Error("missing signature")
					}
				case "azure":
					if r.Header.Get("api-key") != "key" || auth != "" || r.URL.Query().Get("api-version") == "" {
						t.Error("azure auth")
					}
				case "vertex", "responses":
					if auth != "Bearer key" {
						t.Error("bearer auth")
					}
				}
				w.Write([]byte(tc.body))
			}))
			defer s.Close()
			var c core.ToolLLM
			switch tc.name {
			case "azure":
				c = openai.New("key", openai.WithAzure(s.URL, "m", ""))
			case "anthropic":
				c = anthropic.New("key", anthropic.WithBaseURL(s.URL))
			case "vertex":
				c = gemini.New("key", gemini.WithModel("m"), gemini.WithVertex(s.URL))
			default:
				c = &llm.Native{Provider: tc.name, Model: "m", BaseURL: s.URL, APIKey: "key", AWS: aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("key", "secret", "")}}
			}
			res, err := c.GenerateWithTools(t.Context(), core.ModelRequest{Messages: []core.ChatMessage{{Role: "user", Content: "hello", Parts: []core.ContentPart{{Type: "image", MIME: "image/png", Data: "aGk="}}}}, Options: core.CallOptions{PromptCache: "cache"}})
			if err != nil || res.Text != "ok" || res.Usage.TotalTokens != 3 {
				t.Fatal(res, err)
			}
		})
	}
}
func TestRetry(t *testing.T) {
	calls := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var v any
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			t.Error(err)
		}
		if calls == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(429)
			return
		}
		w.WriteHeader(401)
	}))
	defer s.Close()
	_, err := openai.New("k", openai.WithBaseURL(s.URL)).Generate(t.Context(), "hi")
	var pe *core.ProviderError
	if !errors.As(err, &pe) || pe.Status != 401 || pe.Temporary() || calls != 2 {
		t.Fatal(err, calls)
	}
}
