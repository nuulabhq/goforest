package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/nuulabhq/goforest/version"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nuulabhq/goforest/mcp/toolhub"
	"github.com/nuulabhq/goforest/tools"
)

// ServerConfig describes how to reach an MCP server: either a local command
// speaking stdio, or a Streamable HTTP URL. It uses the same shape as the
// "mcpServers" entries in Claude Desktop, Cursor and similar clients.
type ServerConfig struct {
	// Name is the namespace for the server's tools (e.g. "github").
	Name string `json:"name"`

	// Command and Args start a stdio server, e.g. "npx", ["-y", "@modelcontextprotocol/server-github"].
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Dir     string            `json:"dir,omitempty"`

	// URL connects to a Streamable HTTP server, e.g. "https://mcp.example.com/mcp".
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`

	// Timeout bounds connecting and each tool call. Default 60s. In JSON it
	// is a Go duration string ("30s", "2m") or an integer of nanoseconds.
	Timeout time.Duration `json:"timeout,omitempty"`
}

// UnmarshalJSON accepts "timeout" as a duration string or as nanoseconds.
func (c *ServerConfig) UnmarshalJSON(data []byte) error {
	type plain ServerConfig
	aux := struct {
		*plain
		Timeout json.RawMessage `json:"timeout,omitempty"`
	}{plain: (*plain)(c)}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	raw := bytes.TrimSpace(aux.Timeout)
	switch {
	case len(raw) == 0 || string(raw) == "null":
		c.Timeout = 0
	case raw[0] == '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		d, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("mcp: timeout: %w", err)
		}
		c.Timeout = d
	default:
		var n int64
		if err := json.Unmarshal(raw, &n); err != nil {
			return fmt.Errorf("mcp: timeout must be a duration string like \"30s\" or integer nanoseconds")
		}
		c.Timeout = time.Duration(n)
	}
	if c.Timeout < 0 {
		return errors.New("mcp: timeout must not be negative")
	}
	return nil
}

// Validate checks that exactly one transport is configured.
func (c ServerConfig) Validate() error {
	if c.Name == "" {
		return errors.New("mcp: server name is required")
	}
	if strings.Contains(c.Name, toolhub.Separator) {
		return fmt.Errorf("mcp: server name %q may not contain %q", c.Name, toolhub.Separator)
	}
	if (c.Command == "") == (c.URL == "") {
		return fmt.Errorf("mcp: server %q needs exactly one of command or url", c.Name)
	}
	return nil
}

// Redacted returns a copy with secret-looking header and env values masked,
// safe to return from APIs and logs.
func (c ServerConfig) Redacted() ServerConfig {
	mask := func(m map[string]string) map[string]string {
		if len(m) == 0 {
			return m
		}
		out := make(map[string]string, len(m))
		for k := range m {
			out[k] = "••••"
		}
		return out
	}
	c.Env = mask(c.Env)
	c.Headers = mask(c.Headers)
	return c
}

// Client is a connection to one MCP server.
type Client struct {
	cfg     ServerConfig
	session *sdk.ClientSession

	mu         sync.Mutex
	tools      []*sdk.Tool
	generation uint64
}

// Connect starts or dials the server and completes the MCP initialize handshake.
func Connect(ctx context.Context, cfg ServerConfig) (*Client, error) {
	return ConnectWithOptions(ctx, cfg, ClientOptions{})
}

// ClientOptions exposes the negotiated SDK features, including sampling and
// elicitation handlers. No local roots or callbacks are granted by default.
type ClientOptions struct {
	SDK                  sdk.ClientOptions
	Roots                []*sdk.Root
	OAuth                auth.OAuthHandler
	DisableNotifications bool
}

func ConnectWithOptions(ctx context.Context, cfg ServerConfig, options ClientOptions) (*Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 60 * time.Second
	}
	var transport sdk.Transport
	if cfg.Command != "" {
		cmd := exec.Command(cfg.Command, cfg.Args...)
		cmd.Dir = cfg.Dir
		cmd.Env = filteredSubprocessEnv(cfg.Env)
		cmd.Stderr = os.Stderr
		transport = &sdk.CommandTransport{Command: cmd}
	} else {
		transport = &sdk.StreamableClientTransport{
			Endpoint:             cfg.URL,
			HTTPClient:           &http.Client{Transport: headerTransport{headers: cfg.Headers, base: http.DefaultTransport}},
			DisableStandaloneSSE: options.DisableNotifications, OAuthHandler: options.OAuth,
		}
	}
	connectCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	result := &Client{cfg: cfg}
	previous := options.SDK.ToolListChangedHandler
	options.SDK.ToolListChangedHandler = func(ctx context.Context, req *sdk.ToolListChangedRequest) {
		result.mu.Lock()
		result.tools = nil
		result.generation++
		result.mu.Unlock()
		if previous != nil {
			previous(ctx, req)
		}
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "forest", Version: Version}, &options.SDK)
	if len(options.Roots) > 0 {
		client.AddRoots(options.Roots...)
	}
	session, err := client.Connect(connectCtx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("mcp: connect %q: %w", cfg.Name, err)
	}
	result.session = session
	return result, nil
}

// Version is reported to servers during the handshake.
var Version = version.Release

// defaultMCPSubprocessEnvAllow lists baseline non-secret host env vars passed
// to stdio MCP server subprocesses so host API keys and DB secrets are not leaked.
var defaultMCPSubprocessEnvAllow = []string{
	"PATH", "HOME", "USER", "TMPDIR", "TEMP", "TMP",
	"LANG", "LC_ALL", "LC_CTYPE", "TERM", "SHELL", "TZ",
	"SSL_CERT_FILE", "SSL_CERT_DIR",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY",
	"http_proxy", "https_proxy", "no_proxy",
}

func filteredSubprocessEnv(extra map[string]string) []string {
	env := make([]string, 0, len(defaultMCPSubprocessEnvAllow)+len(extra))
	for _, k := range defaultMCPSubprocessEnvAllow {
		if _, overridden := extra[k]; overridden {
			continue
		}
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	return env
}

type headerTransport struct {
	headers map[string]string
	base    http.RoundTripper
}

func (t headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if len(t.headers) > 0 {
		r = r.Clone(r.Context())
		for k, v := range t.headers {
			r.Header.Set(k, v)
		}
	}
	return t.base.RoundTrip(r)
}

// Name returns the server's namespace.
func (c *Client) Name() string { return c.cfg.Name }

// Config returns the configuration the client was created with.
func (c *Client) Config() ServerConfig { return c.cfg }

// ServerInfo returns what the server reported during initialize.
func (c *Client) ServerInfo() *sdk.Implementation {
	if r := c.session.InitializeResult(); r != nil {
		return r.ServerInfo
	}
	return nil
}

// ListTools returns the server's tools, following pagination. Results are
// cached; pass refresh to reload.
func (c *Client) ListTools(ctx context.Context, refresh bool) ([]*sdk.Tool, error) {
	c.mu.Lock()
	cached, generation := c.tools, c.generation
	c.mu.Unlock()
	if cached != nil && !refresh {
		return cached, nil
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	var out []*sdk.Tool
	for t, err := range c.session.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	c.mu.Lock()
	if generation == c.generation {
		c.tools = out
	}
	c.mu.Unlock()
	return out, nil
}

// Result is a decoded tool result.
type Result struct {
	// Text joins all text content blocks.
	Text string
	// Structured is the structured content, when the server returned one.
	Structured any
	IsError    bool
	Raw        *sdk.CallToolResult
}

// JSON returns the most useful JSON form of the result: the structured content
// if present, else the text (as JSON when it parses, otherwise as a string).
func (r *Result) JSON() json.RawMessage {
	if r.Structured != nil {
		if b, err := json.Marshal(r.Structured); err == nil {
			return b
		}
	}
	return toolhub.TextToJSON(r.Text)
}

// CallTool invokes a tool by its name on this server.
func (c *Client) CallTool(ctx context.Context, name string, args any) (*Result, error) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	if raw, ok := args.(json.RawMessage); ok {
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return nil, fmt.Errorf("mcp: invalid arguments: %w", err)
		}
		args = decoded
	}
	res, err := c.session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return nil, err
	}
	out := &Result{Raw: res, IsError: res.IsError, Structured: res.StructuredContent}
	var texts []string
	for _, content := range res.Content {
		if t, ok := content.(*sdk.TextContent); ok {
			texts = append(texts, t.Text)
		}
	}
	out.Text = strings.Join(texts, "\n")
	return out, nil
}

// Close ends the session (and stops the server process for stdio servers).
func (c *Client) Close() error { return c.session.Close() }

/* ───────────────────────── adapters ───────────────────────── */

// Provider adapts the client to a toolhub provider named after the server.
func (c *Client) Provider() toolhub.Provider { return clientProvider{c} }

type clientProvider struct{ c *Client }

func (p clientProvider) Name() string { return p.c.cfg.Name }

func (p clientProvider) Tools(ctx context.Context) ([]toolhub.ProviderTool, error) {
	list, err := p.c.ListTools(ctx, false)
	if err != nil {
		return nil, err
	}
	out := make([]toolhub.ProviderTool, 0, len(list))
	for _, t := range list {
		schema, _ := json.Marshal(t.InputSchema)
		pt := toolhub.ProviderTool{Name: t.Name, Description: t.Description, InputSchema: schema}
		if a := t.Annotations; a != nil {
			pt.ReadOnly = a.ReadOnlyHint
			pt.Destructive = a.DestructiveHint != nil && *a.DestructiveHint
		}
		out = append(out, pt)
	}
	return out, nil
}

func (p clientProvider) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	res, err := p.c.CallTool(ctx, tool, args)
	if err != nil {
		return nil, err
	}
	if res.IsError {
		return nil, fmt.Errorf("%s%s%s: %s", p.c.cfg.Name, toolhub.Separator, tool, res.Text)
	}
	return res.JSON(), nil
}

// RegisterTools adds the server's tools to a Forest registry so agents can call
// them. Tool names are prefixed ("<prefix><tool>"); pass "" for none.
func (c *Client) RegisterTools(ctx context.Context, reg *tools.Registry, prefix string) error {
	list, err := c.ListTools(ctx, false)
	if err != nil {
		return err
	}
	for _, t := range list {
		name := t.Name
		tool := &tools.Tool{
			Name:        prefix + name,
			Description: t.Description,
			Parameters:  forestSchema(t.InputSchema),
			Execute: func(ctx context.Context, input string) (string, error) {
				if strings.TrimSpace(input) == "" {
					input = "{}"
				}
				res, err := c.CallTool(ctx, name, json.RawMessage(input))
				if err != nil {
					return "", err
				}
				if res.IsError {
					return "", errors.New(res.Text)
				}
				return string(res.JSON()), nil
			},
		}
		if err := reg.Register(tool); err != nil {
			return err
		}
	}
	return nil
}

// forestSchema preserves nested schemas and falls back for union-typed legacy properties.
func forestSchema(schema any) tools.Schema {
	out := tools.Schema{Type: "object", Properties: map[string]tools.Property{}}
	b, _ := json.Marshal(schema)
	var nested tools.Schema
	if json.Unmarshal(b, &nested) == nil && nested.Properties != nil {
		if nested.Type == "" {
			nested.Type = "object"
		}
		return nested
	}
	var s struct {
		Properties map[string]struct {
			Type        any    `json:"type"`
			Description string `json:"description"`
			Enum        []any  `json:"enum"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if json.Unmarshal(b, &s) != nil {
		return out
	}
	for name, p := range s.Properties {
		prop := tools.Property{Description: p.Description}
		switch t := p.Type.(type) {
		case string:
			prop.Type = t
		case []any:
			for _, x := range t {
				if ts, ok := x.(string); ok && ts != "null" {
					prop.Type = ts
					break
				}
			}
		}
		if prop.Type == "" {
			prop.Type = "string"
		}
		for _, e := range p.Enum {
			prop.Enum = append(prop.Enum, fmt.Sprint(e))
		}
		out.Properties[name] = prop
	}
	out.Required = s.Required
	return out
}

func (c *Client) ListResources(ctx context.Context) ([]*sdk.Resource, error) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	var out []*sdk.Resource
	for res, err := range c.session.Resources(ctx, nil) {
		if err != nil {
			return nil, err
		}
		out = append(out, res)
	}
	return out, nil
}
func (c *Client) ReadResource(ctx context.Context, uri string) (*sdk.ReadResourceResult, error) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	return c.session.ReadResource(ctx, &sdk.ReadResourceParams{URI: uri})
}
func (c *Client) ListPrompts(ctx context.Context) ([]*sdk.Prompt, error) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	var out []*sdk.Prompt
	for p, err := range c.session.Prompts(ctx, nil) {
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}
func (c *Client) GetPrompt(ctx context.Context, name string, args map[string]string) (*sdk.GetPromptResult, error) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	return c.session.GetPrompt(ctx, &sdk.GetPromptParams{Name: name, Arguments: args})
}
