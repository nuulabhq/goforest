// Package mcp builds and consumes Model Context Protocol servers in Forest.
//
// It wraps the official MCP Go SDK (github.com/modelcontextprotocol/go-sdk)
// with Forest conveniences:
//
//   - Server: create MCP servers, add typed tools or whole Forest tool
//     registries, and serve over stdio (Claude Desktop, Claude Code, Cursor,
//     Codex) or Streamable HTTP (remote clients such as the OpenAI Responses API).
//   - Client: connect to any MCP server (a local command or a URL), list and
//     call its tools, and plug it into a toolhub.Hub or an agent's registry.
//   - NewGatewayServer: the token-efficient pattern. Instead of one MCP tool per
//     upstream tool, expose a tool API through four meta-tools (search, describe,
//     batch call, run code) so models fetch only the schemas they need and run
//     many tools in a single round trip.
package mcp

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"
	"sync"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nuulabhq/goforest/mcp/toolhub"
	"github.com/nuulabhq/goforest/tools"
)

// SDK re-exports for callers who need the full protocol surface.
type (
	Tool            = sdk.Tool
	ToolAnnotations = sdk.ToolAnnotations
	CallToolRequest = sdk.CallToolRequest
	CallToolResult  = sdk.CallToolResult
	TextContent     = sdk.TextContent
	Content         = sdk.Content
)

// Server is an MCP server. The embedded SDK server exposes resources,
// prompts and the lower-level tool API.
type Server struct {
	*sdk.Server

	mu           sync.RWMutex
	guards       []Guard
	interceptors []Interceptor
	contextHook  func(*ExecutionContext)
}

// ServerOptions configure NewServer.
type ServerOptions struct {
	// Instructions are sent to clients on initialize and usually surface in the
	// model's system prompt. Use them to explain how your tools fit together.
	Instructions string
	// Guards run before every tool, resource, or prompt execution on this server.
	Guards []Guard
	// Interceptors wrap every tool, resource, or prompt execution on this server.
	Interceptors []Interceptor
}

// NewServer creates an MCP server identified by name and version.
func NewServer(name, version string, opts *ServerOptions) *Server {
	var o sdk.ServerOptions
	s := &Server{}
	if opts != nil {
		o.Instructions = opts.Instructions
		s.guards = append([]Guard(nil), opts.Guards...)
		s.interceptors = append([]Interceptor(nil), opts.Interceptors...)
	}
	s.Server = sdk.NewServer(&sdk.Implementation{Name: name, Version: version}, &o)
	s.Server.AddReceivingMiddleware(s.serverMiddleware())
	return s
}

// UseGuards appends server-wide guards applied to all tool, resource, and prompt calls.
func (s *Server) UseGuards(guards ...Guard) *Server {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.guards = append(s.guards, guards...)
	return s
}

// UseInterceptors appends server-wide interceptors wrapping all tool, resource, and prompt calls.
func (s *Server) UseInterceptors(interceptors ...Interceptor) *Server {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interceptors = append(s.interceptors, interceptors...)
	return s
}

// AddTool registers a typed tool. Input and output JSON schemas are inferred
// from In and Out (use `json` and `jsonschema:"description"` struct tags),
// arguments are validated, and the result is returned as structured content.
// Callers may also pass mcp.Scopes, mcp.WithGuards, mcp.WithInterceptors,
// mcp.ReadOnly, mcp.Destructive, mcp.Idempotent, or mcp.Title options.
//
//	mcp.AddTool(srv, "weather", "Current weather for a city",
//	    func(ctx context.Context, in struct{ City string `json:"city"` }) (Weather, error) { ... })
func AddTool[In, Out any](s *Server, name, description string, fn func(ctx context.Context, in In) (Out, error), opts ...ToolOption) {
	AddToolWithContext(s, name, description, func(ctx context.Context, _ *ExecutionContext, in In) (Out, error) {
		return fn(ctx, in)
	}, opts...)
}

// AddRegistry exposes every tool in a Forest registry as an MCP tool.
func (s *Server) AddRegistry(reg *tools.Registry) error {
	for _, t := range reg.List() {
		if err := s.AddForestTool(t); err != nil {
			return err
		}
	}
	return nil
}

// AddForestTool exposes one Forest tool as an MCP tool, optionally applying
// MCP scopes, guards, interceptors, or annotations via ToolOption.
func (s *Server) AddForestTool(t *tools.Tool, opts ...ToolOption) error {
	schema, err := toolhub.SchemaJSON(t.Parameters)
	if err != nil {
		return err
	}
	cfg := &toolConfig{tool: &sdk.Tool{Name: t.Name, Description: t.Description, InputSchema: schema}}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	var perToolGuards []Guard
	if len(cfg.scopes) > 0 {
		perToolGuards = append(perToolGuards, RequireScopes(cfg.scopes...))
	}
	perToolGuards = append(perToolGuards, cfg.guards...)

	execFn := t.Execute
	s.Server.AddTool(cfg.tool,
		func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			ec := FromContext(ctx)
			if ec == nil {
				ec = extractExecutionContext(ctx, "tools/call", req)
				ctx = WithExecutionContext(ctx, ec)
			}
			args := string(req.Params.Arguments)
			if args == "" {
				args = "{}"
			}
			run := func(c context.Context) (any, error) {
				if err := runGuardChain(c, ec, perToolGuards...); err != nil {
					return nil, err
				}
				return execFn(c, args)
			}
			out, err := runInterceptorChain(ctx, ec, cfg.interceptors, run)
			if err != nil {
				return errorResult(err), nil
			}
			if str, ok := out.(string); ok {
				return textResult(str), nil
			}
			return textResult(""), nil
		})
	return nil
}

// AddHubTools exposes every tool of a hub (or remote tool API) directly, one
// MCP tool per hub tool, named "<source>.<tool>". Prefer NewGatewayServer
// when the catalog is large.
func (s *Server) AddHubTools(ctx context.Context, api toolhub.API) error {
	summaries, err := api.Search(ctx, "", 1000)
	if err != nil && len(summaries) == 0 {
		return err
	}
	names := make([]string, len(summaries))
	for i, t := range summaries {
		names[i] = t.Name
	}
	infos, err := api.Describe(ctx, names...)
	if err != nil && len(infos) == 0 {
		return err
	}
	for _, info := range infos {
		name := info.Name
		tool := &sdk.Tool{Name: name, Description: info.Description, InputSchema: schemaOrEmpty(info.InputSchema)}
		if info.ReadOnly || info.Destructive {
			tool.Annotations = &sdk.ToolAnnotations{ReadOnlyHint: info.ReadOnly}
			if info.Destructive {
				yes := true
				tool.Annotations.DestructiveHint = &yes
			}
		}
		s.Server.AddTool(tool, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			out, err := api.Call(ctx, name, req.Params.Arguments)
			if err != nil {
				return errorResult(err), nil
			}
			return jsonResult(out), nil
		})
	}
	return nil
}

// ServeStdio serves the protocol over stdin/stdout until the client
// disconnects or ctx is cancelled. Never write logs to stdout in this mode.
func (s *Server) ServeStdio(ctx context.Context) error {
	return s.Run(ctx, &sdk.StdioTransport{})
}

// HTTPOptions configure Handler.
type HTTPOptions struct {
	// BearerToken, when set, requires "Authorization: Bearer <token>".
	BearerToken string
	// OAuth configures OAuth 2.1 Resource Server bearer token verification
	// with RFC 9728 WWW-Authenticate challenges. Takes precedence over BearerToken.
	OAuth *OAuthConfig
	// Endpoint is the mounted HTTP path (defaults to "/mcp"), used when deriving
	// the RFC 9728 protected resource metadata URL.
	Endpoint string
	// AllowedOrigins restricts browser Origin headers on Streamable HTTP calls
	// (non-browser CLI/IDE clients without Origin are still allowed).
	AllowedOrigins []string
	// AllowedHosts restricts the HTTP Host header to protect against DNS rebinding.
	AllowedHosts []string
	// Stateless serves each request without a session; good for horizontally
	// scaled deployments that only need request/response tool calls.
	Stateless bool
	// JSONResponse answers with application/json instead of an SSE stream.
	JSONResponse bool
}

// Handler serves the Streamable HTTP transport, the transport remote MCP
// clients (Claude connectors, the OpenAI Responses API, Cursor) use.
func (s *Server) Handler(opts *HTTPOptions) http.Handler {
	if opts == nil {
		opts = &HTTPOptions{}
	}
	var h http.Handler = sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s.Server },
		&sdk.StreamableHTTPOptions{Stateless: opts.Stateless, JSONResponse: opts.JSONResponse})

	if opts.OAuth != nil && opts.OAuth.Verifier != nil {
		endpoint := opts.Endpoint
		if endpoint == "" {
			endpoint = "/mcp"
		}
		h = OAuthMiddleware(*opts.OAuth, endpoint)(h)
	} else if opts.BearerToken != "" {
		h = RequireBearer(opts.BearerToken, h)
	}

	if len(opts.AllowedOrigins) > 0 || len(opts.AllowedHosts) > 0 {
		h = OriginCheckMiddleware(opts.AllowedOrigins, opts.AllowedHosts)(h)
	}
	return h
}

// RequireBearer wraps h with constant-time bearer-token authentication.
func RequireBearer(token string, h http.Handler) http.Handler {
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := []byte(strings.TrimSpace(r.Header.Get("Authorization")))
		if subtle.ConstantTimeCompare(got, want) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="forest-mcp"`)
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}

/* ───────────────────────── results ───────────────────────── */

func textResult(text string) *sdk.CallToolResult {
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}}
}

func jsonResult(raw json.RawMessage) *sdk.CallToolResult {
	res := textResult(string(raw))
	var structured any
	if json.Unmarshal(raw, &structured) == nil {
		if _, isObject := structured.(map[string]any); isObject {
			res.StructuredContent = structured
		}
	}
	return res
}

func errorResult(err error) *sdk.CallToolResult {
	return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}
}

func schemaOrEmpty(s json.RawMessage) json.RawMessage {
	if len(s) == 0 {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return s
}
