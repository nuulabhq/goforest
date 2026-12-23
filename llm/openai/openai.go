// Package openai provides an OpenAI LLM provider (Chat Completions and
// Embeddings APIs, also usable with OpenAI-compatible gateways).
package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/core"
)

const defaultBaseURL = "https://api.openai.com/v1"

// DefaultModel is the chat model used when none is configured. GPT-6.2 Sol is
// OpenAI's general-purpose model "for everyday work, from coding to powering
// agents at scale" and supports function calling and streaming on Chat
// Completions. Override it with WithModel (or llm.model / FOREST_LLM_MODEL).
const DefaultModel = "gpt-6.2-sol"

// Token-limit request parameters. OpenAI deprecated max_tokens in favor of
// max_completion_tokens (which also bounds reasoning tokens, and is the only
// one reasoning models accept), but many OpenAI-compatible servers (vLLM,
// Ollama, LM Studio, older proxies) still only understand max_tokens.
const (
	MaxCompletionTokensParam = "max_completion_tokens"
	MaxTokensParam           = "max_tokens"
)

// DefaultEmbeddingModel is the embedding model used when none is configured.
const DefaultEmbeddingModel = "text-embedding-3-small"

// maxEmbeddingBatch is the maximum number of inputs per /embeddings request.
const maxEmbeddingBatch = 2048

// Client implements core.LLM, core.ToolLLM, core.ToolStreamer and
// core.Embedder for OpenAI.
type Client struct {
	azureVersion   string
	apiKey         string
	baseURL        string
	model          string
	embeddingModel string
	tokenParam     string // "" = auto (see WithMaxTokensParam)
	httpClient     *http.Client
}

var (
	_ core.ToolLLM       = (*Client)(nil)
	_ core.ToolStreamer  = (*Client)(nil)
	_ core.UsageEmbedder = (*Client)(nil)
)

// Option configures the OpenAI client.
type Option func(*Client)

// New creates a new OpenAI client.
// If apiKey is empty, it reads from OPENAI_API_KEY environment variable.
func New(apiKey string, opts ...Option) *Client {
	if apiKey == "" {
		apiKey = os.Getenv("OPENAI_API_KEY")
	}

	c := &Client{
		apiKey:         apiKey,
		baseURL:        defaultBaseURL,
		model:          DefaultModel,
		embeddingModel: DefaultEmbeddingModel,
		httpClient: &http.Client{
			Timeout: 120 * time.Second,
		},
	}

	for _, opt := range opts {
		opt(c)
	}

	return c
}

// WithModel sets the chat model to use. An empty string keeps the default.
func WithModel(model string) Option {
	return func(c *Client) {
		if model != "" {
			c.model = model
		}
	}
}

// WithEmbeddingModel sets the embedding model used by Embed/EmbedQuery.
// An empty string keeps DefaultEmbeddingModel.
func WithEmbeddingModel(model string) Option {
	return func(c *Client) {
		if model != "" {
			c.embeddingModel = model
		}
	}
}

// WithBaseURL sets a custom base URL (for Azure OpenAI or proxies).
func WithBaseURL(url string) Option {
	return func(c *Client) {
		if url != "" {
			c.baseURL = url
		}
	}
}

// WithMaxTokensParam chooses the request field that carries
// core.WithMaxTokens: MaxCompletionTokensParam or MaxTokensParam. By default
// the client sends max_completion_tokens to api.openai.com and max_tokens to
// any other base URL, for compatibility with OpenAI-compatible servers. Set
// MaxCompletionTokensParam explicitly for proxies of the OpenAI API (or Azure
// OpenAI) that serve reasoning models.
func WithMaxTokensParam(param string) Option {
	return func(c *Client) {
		switch param {
		case MaxCompletionTokensParam, MaxTokensParam:
			c.tokenParam = param
		}
	}
}

// MaxTokensParam returns the request field used for the token limit.
func (c *Client) MaxTokensParam() string {
	if c.tokenParam != "" {
		return c.tokenParam
	}
	if u, err := url.Parse(c.baseURL); err == nil && strings.EqualFold(u.Hostname(), "api.openai.com") {
		return MaxCompletionTokensParam
	}
	return MaxTokensParam
}

// WithHTTPClient sets the HTTP client (proxies, custom transports, tests).
// A nil client is ignored.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithTimeout sets the HTTP timeout.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) {
		c.httpClient.Timeout = d
	}
}

// Model returns the configured chat model.
func (c *Client) Model() string { return c.model }

// EmbeddingModel returns the configured embedding model.
func (c *Client) EmbeddingModel() string { return c.embeddingModel }

type errorResponse struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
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
	return fmt.Errorf("OpenAI API error (%d): %s", status, msg)
}

func readAPIError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return apiError(resp.StatusCode, body)
}

// ============ LLM Interface Implementation ============

func toChatMessages(messages []core.Message) []core.ChatMessage {
	out := make([]core.ChatMessage, 0, len(messages))
	for _, m := range messages {
		out = append(out, core.ChatMessage{Role: m.Role, Content: m.Content, Parts: m.Parts})
	}
	return out
}

func applyOptions(opts []core.Option) core.CallOptions {
	var o core.CallOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// Generate produces a completion for the given prompt.
func (c *Client) Generate(ctx context.Context, prompt string, opts ...core.Option) (string, error) {
	return c.GenerateChat(ctx, []core.Message{
		{Role: core.RoleUser, Content: prompt},
	}, opts...)
}

// GenerateChat produces a completion for a conversation.
func (c *Client) GenerateChat(ctx context.Context, messages []core.Message, opts ...core.Option) (string, error) {
	resp, err := c.GenerateWithTools(ctx, core.ModelRequest{
		Messages: toChatMessages(messages),
		Options:  applyOptions(opts),
	})
	if err != nil {
		return "", err
	}
	return resp.Text, nil
}

// Stream produces a streaming completion for the given prompt.
func (c *Client) Stream(ctx context.Context, prompt string, opts ...core.Option) (<-chan string, error) {
	return c.StreamChat(ctx, []core.Message{
		{Role: core.RoleUser, Content: prompt},
	}, opts...)
}

// StreamChat produces a streaming completion for a conversation.
func (c *Client) StreamChat(ctx context.Context, messages []core.Message, opts ...core.Option) (<-chan string, error) {
	events, err := c.StreamWithTools(ctx, core.ModelRequest{
		Messages: toChatMessages(messages),
		Options:  applyOptions(opts),
	})
	if err != nil {
		return nil, err
	}
	return textOnly(ctx, events), nil
}

// textOnly adapts a ModelStreamEvent stream to a plain text chunk channel.
func textOnly(ctx context.Context, events <-chan core.ModelStreamEvent) <-chan string {
	ch := make(chan string)
	go func() {
		defer close(ch)
		for ev := range events {
			if ev.TextDelta == "" {
				continue
			}
			select {
			case ch <- ev.TextDelta:
			case <-ctx.Done():
				// Drain so the producer can exit.
				for range events {
				}
				return
			}
		}
	}()
	return ch
}

// WithAzure uses the deployment-based Azure OpenAI API.
func WithAzure(endpoint, deployment, version string) Option {
	return func(c *Client) {
		if version == "" {
			version = "2024-10-21"
		}
		c.azureVersion = version
		c.model = deployment
		c.baseURL = strings.TrimRight(endpoint, "/") + "/openai/deployments/" + url.PathEscape(deployment)
	}
}
