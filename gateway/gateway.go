// Package gateway provides a Vercel AI Gateway-compatible unified model router
// supporting "provider/model" resolution, latency/cost/order routing, automatic
// failovers, fallback models, BYOK (Bring Your Own Key), embeddings, and
// usage/health metrics.
package gateway

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/anthropic"
	"github.com/nuulabhq/goforest/llm/gemini"
	"github.com/nuulabhq/goforest/llm/openai"
)

const DefaultVercelGatewayURL = "https://ai-gateway.vercel.sh/v1"

// DefaultModelAlias is the model name that resolves to a provider's default
// model. An empty model name means the same thing.
const DefaultModelAlias = "default"

// EmbeddingModelAlias is the DefaultModels key holding a provider's default
// embedding model.
const EmbeddingModelAlias = "embedding"

// vercelPriority ranks the auto-registered Vercel proxy after direct providers.
const vercelPriority = -10

// SortStrategy determines how candidate providers are ordered.
type SortStrategy string

const (
	SortDefault SortStrategy = "default"
	SortLatency SortStrategy = "latency"
	SortCost    SortStrategy = "cost"
	SortUptime  SortStrategy = "uptime"
)

// ProviderFactory creates a core.LLM for a given model name and API key.
type ProviderFactory func(model string, apiKey string) core.LLM

// EmbedderFactory creates a core.Embedder for a given embedding model and API key.
type EmbedderFactory func(model string, apiKey string) core.Embedder

// ProviderConfig registers an upstream provider with routing metadata.
type ProviderConfig struct {
	Name      string
	APIKey    string
	BaseURL   string
	BYOKKey   string
	CostPer1K float64 // Estimated USD per 1K tokens for SortCost routing
	// Priority orders providers when a request does not name one (bare model
	// names and "default"): higher values are tried first, ties are broken by
	// provider name. Explicit RoutingOptions.Order/Sort take precedence.
	Priority int
	Factory  ProviderFactory
	// EmbedderFactory builds embedding clients. Built-in providers (openai,
	// vercel, google) get one automatically; for other providers the gateway
	// falls back to Factory when the returned LLM implements core.Embedder.
	EmbedderFactory EmbedderFactory
	// DefaultModels maps model aliases to concrete model names for this
	// provider. "default" (or an empty model) selects the chat model and
	// "embedding" the embedding model; any other key maps a bare model name
	// such as "fast" or "smart". Unset defaults fall back to the provider
	// package's DefaultModel / DefaultEmbeddingModel.
	DefaultModels map[string]string
}

// RoutingOptions controls provider selection and failover behavior.
type RoutingOptions struct {
	Order             []string
	Only              []string
	Sort              SortStrategy
	Fallbacks         []string // Fallback "provider/model" strings
	AllowBYOKFallback bool     // Fallback to gateway/platform key if BYOK key fails
}

// Config configures the AI Gateway.
type Config struct {
	Providers []ProviderConfig
	Routing   RoutingOptions
	// GatewayURL is the Vercel AI Gateway base URL (DefaultVercelGatewayURL
	// when empty). When GatewayAPIKey is set, New registers a "vercel"
	// provider (unless Providers already contains one) that proxies
	// "provider/model" specs through the gateway.
	GatewayURL        string
	GatewayAPIKey     string // AI_GATEWAY_API_KEY
	AllowBYOKFallback bool
	CooldownDuration  time.Duration // Circuit-breaker cooldown after failures
}

// ProviderStats tracks live health, latency, cost, and token consumption per provider.
type ProviderStats struct {
	Requests         int64     `json:"requests"`
	Successes        int64     `json:"successes"`
	Failures         int64     `json:"failures"`
	AvgLatencyMs     float64   `json:"avg_latency_ms"`
	TotalTokens      int64     `json:"total_tokens"`
	EstimatedCostUSD float64   `json:"estimated_cost_usd"`
	CooldownUntil    time.Time `json:"cooldown_until,omitempty"`
	LastError        string    `json:"last_error,omitempty"`
	LastUpdated      time.Time `json:"last_updated,omitempty"`
}

// Gateway routes requests across multiple AI providers with failover & metrics.
type Gateway struct {
	mu        sync.RWMutex
	providers map[string]*ProviderConfig
	stats     map[string]*ProviderStats
	routing   RoutingOptions
	gwURL     string
	gwKey     string
	cooldown  time.Duration
}

// New creates a new AI Gateway with the given configuration.
func New(cfg Config) *Gateway {
	gw := &Gateway{
		providers: make(map[string]*ProviderConfig),
		stats:     make(map[string]*ProviderStats),
		routing:   cfg.Routing,
		gwURL:     cfg.GatewayURL,
		gwKey:     cfg.GatewayAPIKey,
		cooldown:  cfg.CooldownDuration,
	}
	if gw.gwURL == "" {
		gw.gwURL = DefaultVercelGatewayURL
	}
	if cfg.AllowBYOKFallback {
		gw.routing.AllowBYOKFallback = true
	}
	hasVercel := false
	for i := range cfg.Providers {
		p := cfg.Providers[i]
		if normalizeProvider(p.Name) == "vercel" {
			hasVercel = true
		}
		gw.RegisterProvider(p)
	}
	if gw.gwKey != "" && !hasVercel {
		gw.RegisterProvider(ProviderConfig{
			Name:      "vercel",
			APIKey:    gw.gwKey,
			BaseURL:   gw.gwURL,
			CostPer1K: 0.003,
			Priority:  vercelPriority,
		})
	}
	return gw
}

// NewFromEnv initializes a Gateway automatically from standard environment variables
// (AI_GATEWAY_API_KEY, AI_GATEWAY_URL, OPENAI_API_KEY, ANTHROPIC_API_KEY,
// GEMINI_API_KEY then GOOGLE_API_KEY).
func NewFromEnv() *Gateway {
	var providers []ProviderConfig
	if k := os.Getenv("OPENAI_API_KEY"); k != "" {
		providers = append(providers, ProviderConfig{Name: "openai", APIKey: k, CostPer1K: 0.005})
	}
	if k := os.Getenv("ANTHROPIC_API_KEY"); k != "" {
		providers = append(providers, ProviderConfig{Name: "anthropic", APIKey: k, CostPer1K: 0.008})
	}
	if k := gemini.APIKeyFromEnv(); k != "" {
		providers = append(providers, ProviderConfig{Name: "google", APIKey: k, CostPer1K: 0.001})
	}
	return New(Config{
		Providers:         providers,
		GatewayURL:        envOrDefault("AI_GATEWAY_URL", DefaultVercelGatewayURL),
		GatewayAPIKey:     os.Getenv("AI_GATEWAY_API_KEY"),
		AllowBYOKFallback: true,
	})
}

// builtinDefaults returns the built-in chat and embedding default models for a
// provider name ("" when unknown or unsupported).
func builtinDefaults(provider string) (chat, embed string) {
	switch normalizeProvider(provider) {
	case "openai":
		return openai.DefaultModel, openai.DefaultEmbeddingModel
	case "anthropic":
		return anthropic.DefaultModel, ""
	case "google":
		return gemini.DefaultModel, gemini.DefaultEmbeddingModel
	case "vercel":
		return "openai/" + openai.DefaultModel, "openai/" + openai.DefaultEmbeddingModel
	}
	return "", ""
}

// RegisterProvider registers or updates a provider in the gateway.
func (g *Gateway) RegisterProvider(cfg ProviderConfig) {
	g.mu.Lock()
	defer g.mu.Unlock()
	name := normalizeProvider(cfg.Name)
	cfg.Name = name
	baseURL := cfg.BaseURL
	if name == "vercel" && baseURL == "" {
		baseURL = g.gwURL
		cfg.BaseURL = baseURL
	}
	if cfg.Factory == nil {
		switch name {
		case "openai", "vercel":
			cfg.Factory = func(model, key string) core.LLM {
				return openai.New(key, openai.WithModel(model), openai.WithBaseURL(baseURL))
			}
		case "anthropic":
			cfg.Factory = func(model, key string) core.LLM {
				return anthropic.New(key, anthropic.WithModel(model), anthropic.WithBaseURL(baseURL))
			}
		case "google":
			cfg.Factory = func(model, key string) core.LLM {
				return gemini.New(key, gemini.WithModel(model), gemini.WithBaseURL(baseURL))
			}
		}
	}
	if cfg.EmbedderFactory == nil {
		switch name {
		case "openai", "vercel":
			cfg.EmbedderFactory = func(model, key string) core.Embedder {
				return openai.New(key, openai.WithEmbeddingModel(model), openai.WithBaseURL(baseURL))
			}
		case "google":
			cfg.EmbedderFactory = func(model, key string) core.Embedder {
				return gemini.New(key, gemini.WithEmbeddingModel(model), gemini.WithBaseURL(baseURL))
			}
		}
	}
	g.providers[name] = &cfg
	if _, ok := g.stats[name]; !ok {
		g.stats[name] = &ProviderStats{}
	}
}

// IsDefaultModel reports whether a model name (or the model part of a
// "provider/model" spec) asks for the provider's default model: "" or "default".
func IsDefaultModel(model string) bool {
	if _, m := ParseModelID(model); m != model {
		model = m
	}
	m := strings.TrimSpace(strings.ToLower(model))
	return m == "" || m == DefaultModelAlias
}

// DefaultModel returns the chat model a provider uses for "default" (its
// DefaultModels["default"], else the provider package default). It returns ""
// for unknown providers without a configured default.
func (g *Gateway) DefaultModel(provider string) string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.resolveModelName(normalizeProvider(provider), DefaultModelAlias, false)
}

// DefaultEmbeddingModel returns the embedding model a provider uses for
// "default" embeddings, or "" when the provider has no embedding support.
func (g *Gateway) DefaultEmbeddingModel(provider string) string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.resolveModelName(normalizeProvider(provider), DefaultModelAlias, true)
}

// ResolveModel returns the first provider and concrete model the gateway would
// try for a model spec ("provider/model", a bare model name, "default" or "").
// It applies the gateway's default routing (no overrides) and ignores
// cooldowns.
func (g *Gateway) ResolveModel(spec string) (provider, model string, err error) {
	cands := g.Model(spec).Candidates()
	if len(cands) == 0 {
		return "", "", fmt.Errorf("gateway: no eligible provider registered for model %q", spec)
	}
	return cands[0].Provider, cands[0].Model, nil
}

// resolveModelName maps a model name for a provider: aliases from
// DefaultModels, then "default"/"" to the provider's default. Caller holds g.mu.
func (g *Gateway) resolveModelName(provider, model string, embedding bool) string {
	pc := g.providers[provider]
	key := strings.TrimSpace(model)
	if key == "" {
		key = DefaultModelAlias
	}
	if strings.EqualFold(key, DefaultModelAlias) {
		key = DefaultModelAlias
		if embedding {
			key = EmbeddingModelAlias
		}
	}
	if pc != nil && pc.DefaultModels != nil {
		if m, ok := pc.DefaultModels[key]; ok && m != "" {
			return m
		}
	}
	if key == DefaultModelAlias || key == EmbeddingModelAlias {
		chat, embed := builtinDefaults(provider)
		if embedding {
			return embed
		}
		return chat
	}
	return model
}

// Model returns a routed core.ToolLLM for a unified model identifier
// ("openai/gpt-4o", a bare model name, "default", or "" for the default model).
func (g *Gateway) Model(modelSpec string, overrides ...RoutingOptions) *RoutedModel {
	return &RoutedModel{gateway: g, modelSpec: modelSpec, routing: g.mergeRouting(overrides)}
}

// EmbeddingModel returns a routed core.Embedder for an embedding model spec
// ("openai/text-embedding-3-small", "google/gemini-embedding-001", a bare
// name, or ""/"default" for each provider's default embedding model).
// Providers without embedding support are skipped.
func (g *Gateway) EmbeddingModel(modelSpec string, overrides ...RoutingOptions) *RoutedModel {
	return &RoutedModel{gateway: g, modelSpec: modelSpec, routing: g.mergeRouting(overrides), embedding: true}
}

func (g *Gateway) mergeRouting(overrides []RoutingOptions) RoutingOptions {
	routing := g.routing
	if len(overrides) > 0 {
		o := overrides[0]
		if len(o.Order) > 0 {
			routing.Order = o.Order
		}
		if len(o.Only) > 0 {
			routing.Only = o.Only
		}
		if o.Sort != "" {
			routing.Sort = o.Sort
		}
		if len(o.Fallbacks) > 0 {
			routing.Fallbacks = o.Fallbacks
		}
		if o.AllowBYOKFallback {
			routing.AllowBYOKFallback = true
		}
	}
	return routing
}

// ProviderSummary describes a registered gateway provider without exposing secret keys.
type ProviderSummary struct {
	Name                  string        `json:"name"`
	BaseURL               string        `json:"base_url,omitempty"`
	CostPer1K             float64       `json:"cost_per_1k"`
	Priority              int           `json:"priority"`
	HasBYOK               bool          `json:"has_byok"`
	DefaultModel          string        `json:"default_model,omitempty"`
	DefaultEmbeddingModel string        `json:"default_embedding_model,omitempty"`
	Stats                 ProviderStats `json:"stats"`
}

// Providers returns summaries and health stats for all registered providers,
// in default routing order (priority, then name).
func (g *Gateway) Providers() []ProviderSummary {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]ProviderSummary, 0, len(g.providers))
	for name, pc := range g.providers {
		var st ProviderStats
		if cur, ok := g.stats[name]; ok && cur != nil {
			st = *cur
		}
		sum := ProviderSummary{
			Name:         pc.Name,
			BaseURL:      pc.BaseURL,
			CostPer1K:    pc.CostPer1K,
			Priority:     pc.Priority,
			HasBYOK:      pc.BYOKKey != "",
			DefaultModel: g.resolveModelName(name, DefaultModelAlias, false),
			Stats:        st,
		}
		if pc.EmbedderFactory != nil {
			sum.DefaultEmbeddingModel = g.resolveModelName(name, DefaultModelAlias, true)
		}
		out = append(out, sum)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority > out[j].Priority
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Stats returns a snapshot of provider metrics.
func (g *Gateway) Stats() map[string]ProviderStats {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make(map[string]ProviderStats, len(g.stats))
	for k, v := range g.stats {
		out[k] = *v
	}
	return out
}

func (g *Gateway) recordStat(provider string, err error, latencyMs float64, tokens int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	st, ok := g.stats[provider]
	if !ok {
		st = &ProviderStats{}
		g.stats[provider] = st
	}
	st.Requests++
	st.LastUpdated = time.Now()
	if err != nil {
		st.Failures++
		st.LastError = err.Error()
		if g.cooldown > 0 {
			st.CooldownUntil = time.Now().Add(g.cooldown)
		}
		return
	}
	st.CooldownUntil = time.Time{}
	st.Successes++
	g.addTokensLocked(provider, st, tokens)
	if st.Successes == 1 {
		st.AvgLatencyMs = latencyMs
	} else {
		st.AvgLatencyMs = (st.AvgLatencyMs*0.8 + latencyMs*0.2)
	}
}

func (g *Gateway) addTokensLocked(provider string, st *ProviderStats, tokens int) {
	if tokens <= 0 {
		return
	}
	st.TotalTokens += int64(tokens)
	if pc := g.providers[provider]; pc != nil && pc.CostPer1K > 0 {
		st.EstimatedCostUSD += float64(tokens) / 1000.0 * pc.CostPer1K
	}
}

// ParseModelID splits "provider/model" into ("provider", "model").
func ParseModelID(spec string) (string, string) {
	if idx := strings.Index(spec, "/"); idx != -1 {
		return normalizeProvider(spec[:idx]), spec[idx+1:]
	}
	return "", spec
}

func normalizeProvider(p string) string {
	p = strings.ToLower(strings.TrimSpace(p))
	if p == "gemini" {
		return "google"
	}
	return p
}

// inferProvider returns the provider that owns a well-known bare model name.
func inferProvider(model string) string {
	m := strings.ToLower(model)
	switch {
	case strings.HasPrefix(m, "claude-"):
		return "anthropic"
	case strings.HasPrefix(m, "gemini-"), strings.HasPrefix(m, "text-embedding-004"), strings.HasPrefix(m, "embedding-0"):
		return "google"
	case strings.HasPrefix(m, "gpt-"), strings.HasPrefix(m, "chatgpt-"), strings.HasPrefix(m, "text-embedding-"),
		len(m) > 1 && m[0] == 'o' && m[1] >= '0' && m[1] <= '9':
		return "openai"
	}
	return ""
}

func looksLikeEmbeddingModel(model string) bool {
	return strings.Contains(strings.ToLower(model), "embed")
}

func uptimeScore(st *ProviderStats) float64 {
	if st == nil || st.Requests == 0 {
		return 1.0
	}
	return float64(st.Successes) / float64(st.Requests)
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

var errUnsupported = errors.New("operation not supported by provider")
