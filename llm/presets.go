package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/internal/request"
	"github.com/nuulabhq/goforest/llm/openai"
)

// ProviderPreset defines default endpoints, environment variables, and models
// for OpenAI-compatible model providers (similar to Rig's built-in provider suite).
type ProviderPreset struct {
	Name         string
	BaseURL      string
	EnvKey       string
	DefaultModel string
}

// Presets lists first-class OpenAI-compatible provider configurations.
var Presets = map[string]ProviderPreset{
	"groq": {
		Name:         "groq",
		BaseURL:      "https://api.groq.com/openai/v1",
		EnvKey:       "GROQ_API_KEY",
		DefaultModel: "llama-3.3-70b-versatile",
	},
	"deepseek": {
		Name:         "deepseek",
		BaseURL:      "https://api.deepseek.com/v1",
		EnvKey:       "DEEPSEEK_API_KEY",
		DefaultModel: "deepseek-chat",
	},
	"xai": {
		Name:         "xai",
		BaseURL:      "https://api.x.ai/v1",
		EnvKey:       "XAI_API_KEY",
		DefaultModel: "grok-3",
	},
	"mistral": {
		Name:         "mistral",
		BaseURL:      "https://api.mistral.ai/v1",
		EnvKey:       "MISTRAL_API_KEY",
		DefaultModel: "mistral-large-latest",
	},
	"together": {
		Name:         "together",
		BaseURL:      "https://api.together.xyz/v1",
		EnvKey:       "TOGETHER_API_KEY",
		DefaultModel: "meta-llama/Llama-3.3-70B-Instruct-Turbo",
	},
	"perplexity": {
		Name:         "perplexity",
		BaseURL:      "https://api.perplexity.ai",
		EnvKey:       "PERPLEXITY_API_KEY",
		DefaultModel: "sonar-pro",
	},
	"cohere": {
		Name:         "cohere",
		BaseURL:      "https://api.cohere.ai/compatibility/v1",
		EnvKey:       "COHERE_API_KEY",
		DefaultModel: "command-a-03-2025",
	},
}

// NewPreset builds an *openai.Client configured for a known OpenAI-compatible provider
// preset (groq, deepseek, xai, mistral, together, perplexity, cohere).
func NewPreset(provider, apiKey, model, baseURL string, extra ...openai.Option) (*openai.Client, error) {
	p, ok := Presets[strings.ToLower(strings.TrimSpace(provider))]
	if !ok {
		return nil, fmt.Errorf("llm: unknown provider preset %q", provider)
	}
	if apiKey == "" {
		apiKey = os.Getenv(p.EnvKey)
	}
	if apiKey == "" {
		return nil, fmt.Errorf("llm: %s is not set for %s", p.EnvKey, p.Name)
	}
	if baseURL == "" {
		baseURL = p.BaseURL
	}
	if model == "" {
		model = p.DefaultModel
	}
	opts := append([]openai.Option{
		openai.WithBaseURL(baseURL),
		openai.WithModel(model),
		openai.WithMaxTokensParam(openai.MaxTokensParam),
	}, extra...)
	return openai.New(apiKey, opts...), nil
}

// Convenience constructors for each built-in provider preset.
func NewGroq(apiKey string, opts ...openai.Option) *openai.Client {
	return newPresetUnchecked("groq", apiKey, opts...)
}
func NewDeepSeek(apiKey string, opts ...openai.Option) *openai.Client {
	return newPresetUnchecked("deepseek", apiKey, opts...)
}
func NewXAI(apiKey string, opts ...openai.Option) *openai.Client {
	return newPresetUnchecked("xai", apiKey, opts...)
}
func NewMistral(apiKey string, opts ...openai.Option) *openai.Client {
	return newPresetUnchecked("mistral", apiKey, opts...)
}
func NewTogether(apiKey string, opts ...openai.Option) *openai.Client {
	return newPresetUnchecked("together", apiKey, opts...)
}
func NewPerplexity(apiKey string, opts ...openai.Option) *openai.Client {
	return newPresetUnchecked("perplexity", apiKey, opts...)
}
func NewCohere(apiKey string, opts ...openai.Option) *openai.Client {
	return newPresetUnchecked("cohere", apiKey, opts...)
}

func newPresetUnchecked(name, apiKey string, extra ...openai.Option) *openai.Client {
	p := Presets[name]
	if apiKey == "" {
		apiKey = os.Getenv(p.EnvKey)
	}
	opts := append([]openai.Option{
		openai.WithBaseURL(p.BaseURL),
		openai.WithModel(p.DefaultModel),
		openai.WithMaxTokensParam(openai.MaxTokensParam),
	}, extra...)
	return openai.New(apiKey, opts...)
}

// VoyageEmbedder implements core.Embedder and core.UsageEmbedder against
// Voyage AI's /v1/embeddings API (default model "voyage-3").
type VoyageEmbedder struct {
	APIKey  string
	Model   string
	BaseURL string
	HTTP    *http.Client
}

var (
	_ core.Embedder      = (*VoyageEmbedder)(nil)
	_ core.UsageEmbedder = (*VoyageEmbedder)(nil)
)

// NewVoyageEmbedder creates a Voyage AI embedding client.
func NewVoyageEmbedder(apiKey, model string) *VoyageEmbedder {
	if apiKey == "" {
		apiKey = os.Getenv("VOYAGE_API_KEY")
	}
	if model == "" {
		model = "voyage-3"
	}
	return &VoyageEmbedder{
		APIKey:  apiKey,
		Model:   model,
		BaseURL: "https://api.voyageai.com/v1",
		HTTP:    &http.Client{Timeout: 60 * time.Second},
	}
}

func (v *VoyageEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	res, err := v.EmbedWithUsage(ctx, core.EmbeddingRequest{Texts: texts, Query: false})
	if err != nil {
		return nil, err
	}
	return res.Embeddings, nil
}

func (v *VoyageEmbedder) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	res, err := v.EmbedWithUsage(ctx, core.EmbeddingRequest{Texts: []string{query}, Query: true})
	if err != nil {
		return nil, err
	}
	if len(res.Embeddings) == 0 {
		return nil, errors.New("voyage: empty embedding response")
	}
	return res.Embeddings[0], nil
}

func (v *VoyageEmbedder) EmbedWithUsage(ctx context.Context, req core.EmbeddingRequest) (*core.EmbeddingResponse, error) {
	if len(req.Texts) == 0 {
		return nil, errors.New("voyage: at least one text is required")
	}
	model := v.Model
	if model == "" {
		model = "voyage-3"
	}
	base := v.BaseURL
	if base == "" {
		base = "https://api.voyageai.com/v1"
	}
	inputType := "document"
	if req.Query {
		inputType = "query"
	}
	payload := map[string]any{
		"model":      model,
		"input":      req.Texts,
		"input_type": inputType,
	}
	if req.Dimensions > 0 {
		payload["output_dimension"] = req.Dimensions
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/embeddings", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if v.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+v.APIKey)
	}
	client := v.HTTP
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := request.Do(client, httpReq, func(resp *http.Response) error {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("voyage HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var decoded struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
		Usage struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil {
		return nil, err
	}
	out := make([][]float32, len(decoded.Data))
	for i, d := range decoded.Data {
		out[i] = d.Embedding
	}
	return &core.EmbeddingResponse{
		Embeddings: out,
		Model:      model,
		Provider:   "voyage",
		Usage:      core.Usage{InputTokens: decoded.Usage.TotalTokens, TotalTokens: decoded.Usage.TotalTokens},
	}, nil
}
