// Package anthropic provides an Anthropic Claude LLM provider built on the
// Messages API.
package anthropic

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/core"
)

const defaultBaseURL = "https://api.anthropic.com/v1"
const apiVersion = "2023-06-01"

// DefaultModel is the Claude model used when none is configured.
const DefaultModel = "claude-sonnet-5-5"

// DefaultMaxTokens is sent as max_tokens when the caller does not set one.
const DefaultMaxTokens = 16000

// Client implements core.LLM, core.ToolLLM and core.ToolStreamer for Anthropic Claude.
type Client struct {
	apiKey     string
	baseURL    string
	model      string
	httpClient *http.Client
}

var (
	_ core.ToolLLM      = (*Client)(nil)
	_ core.ToolStreamer = (*Client)(nil)
)

// Option configures the Anthropic client.
type Option func(*Client)

// New creates a new Anthropic client.
// If apiKey is empty, it reads from ANTHROPIC_API_KEY environment variable.
func New(apiKey string, opts ...Option) *Client {
	if apiKey == "" {
		apiKey = os.Getenv("ANTHROPIC_API_KEY")
	}

	c := &Client{
		apiKey:  apiKey,
		baseURL: defaultBaseURL,
		model:   DefaultModel,
		httpClient: &http.Client{
			Timeout: 10 * time.Minute,
		},
	}

	for _, opt := range opts {
		opt(c)
	}

	return c
}

// WithModel sets the model to use. An empty string keeps DefaultModel.
func WithModel(model string) Option {
	return func(c *Client) {
		if model != "" {
			c.model = model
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

// Model returns the configured model.
func (c *Client) Model() string { return c.model }

// ============ Model capabilities ============

func bareModel(model string) string {
	if i := strings.LastIndex(model, "/"); i >= 0 {
		model = model[i+1:]
	}
	return strings.TrimPrefix(strings.ToLower(model), "anthropic.")
}

// thinkingByDefault reports model families that run adaptive thinking unless
// told otherwise (Claude 5 generation, Fable, Mythos). These reject forced
// tool_choice and custom sampling parameters.
func thinkingByDefault(model string) bool {
	m := bareModel(model)
	for _, p := range []string{"claude-fable", "claude-mythos", "claude-opus-5", "claude-sonnet-5", "claude-haiku-5"} {
		if strings.HasPrefix(m, p) {
			return true
		}
	}
	return false
}

// SupportsSampling reports whether the model accepts temperature/top_p.
// Claude 5-generation models, Fable/Mythos and Opus 4.7/4.8 reject them with a 400.
func SupportsSampling(model string) bool {
	m := bareModel(model)
	if thinkingByDefault(m) || strings.HasPrefix(m, "claude-opus-4-7") || strings.HasPrefix(m, "claude-opus-4-8") {
		return false
	}
	return true
}

// SupportsForcedToolChoice reports whether tool_choice "any"/"tool" is accepted.
func SupportsForcedToolChoice(model string) bool {
	return !thinkingByDefault(model)
}

// SupportsStructuredOutputs reports whether output_config.format (native JSON
// schema output) is available. Claude 3.x and the original Claude 4.0 models
// predate it and use the tool-based fallback instead.
func SupportsStructuredOutputs(model string) bool {
	m := bareModel(model)
	for _, p := range []string{"claude-3", "claude-2", "claude-instant", "claude-opus-4-0", "claude-sonnet-4-0", "claude-opus-4-2025", "claude-sonnet-4-2025"} {
		if strings.HasPrefix(m, p) {
			return false
		}
	}
	return true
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

// GenerateChat produces a completion for a conversation. All text blocks of
// the response are concatenated (thinking blocks are skipped).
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
