// Package gemini provides a Google Gemini LLM provider (Gemini API,
// generativelanguage.googleapis.com).
package gemini

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/core"
)

const defaultBaseURL = "https://generativelanguage.googleapis.com/v1beta"

// DefaultModel is the chat model used when none is configured.
const DefaultModel = "gemini-3-flash-preview"

// DefaultEmbeddingModel is the embedding model used when none is configured.
const DefaultEmbeddingModel = "gemini-embedding-001"

// Client implements core.LLM, core.ToolLLM, core.ToolStreamer and
// core.Embedder for Google Gemini.
type Client struct {
	vertex         bool
	apiKey         string
	baseURL        string
	model          string
	embeddingModel string
	httpClient     *http.Client
}

var (
	_ core.ToolLLM       = (*Client)(nil)
	_ core.ToolStreamer  = (*Client)(nil)
	_ core.UsageEmbedder = (*Client)(nil)
)

// Option configures the Gemini client.
type Option func(*Client)

// APIKeyFromEnv returns GEMINI_API_KEY, falling back to GOOGLE_API_KEY.
func APIKeyFromEnv() string {
	if k := os.Getenv("GEMINI_API_KEY"); k != "" {
		return k
	}
	return os.Getenv("GOOGLE_API_KEY")
}

// New creates a new Gemini client.
// If apiKey is empty, it reads GEMINI_API_KEY, then GOOGLE_API_KEY.
func New(apiKey string, opts ...Option) *Client {
	if apiKey == "" {
		apiKey = APIKeyFromEnv()
	}

	c := &Client{
		apiKey:         apiKey,
		baseURL:        defaultBaseURL,
		model:          DefaultModel,
		embeddingModel: DefaultEmbeddingModel,
		httpClient: &http.Client{
			Timeout: 5 * time.Minute,
		},
	}

	for _, opt := range opts {
		opt(c)
	}

	return c
}

// WithModel sets the chat model to use. An empty string keeps DefaultModel.
func WithModel(model string) Option {
	return func(c *Client) {
		if model != "" {
			c.model = model
		}
	}
}

// WithEmbeddingModel sets the model used by Embed/EmbedQuery.
// An empty string keeps DefaultEmbeddingModel.
func WithEmbeddingModel(model string) Option {
	return func(c *Client) {
		if model != "" {
			c.embeddingModel = model
		}
	}
}

// WithBaseURL sets a custom base URL.
func WithBaseURL(url string) Option {
	return func(c *Client) {
		if url != "" {
			c.baseURL = url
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

// GenerateChat produces a completion for a conversation (all non-thought
// text parts of the first candidate, concatenated).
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

// StreamChat streams a completion for a conversation using
// streamGenerateContent with Server-Sent Events.
func (c *Client) StreamChat(ctx context.Context, messages []core.Message, opts ...core.Option) (<-chan string, error) {
	events, err := c.StreamWithTools(ctx, core.ModelRequest{
		Messages: toChatMessages(messages),
		Options:  applyOptions(opts),
	})
	if err != nil {
		return nil, err
	}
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
				for range events {
				}
				return
			}
		}
	}()
	return ch, nil
}

func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) {
		if h != nil {
			c.httpClient = h
		}
	}
}

// WithVertex selects a Vertex publisher URL and OAuth bearer authentication.
func WithVertex(baseURL string) Option {
	return func(c *Client) { c.vertex = true; c.baseURL = strings.TrimRight(baseURL, "/") }
}
