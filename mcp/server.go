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
}

// ServerOptions configure NewServer.
type ServerOptions struct {
	// Instructions are sent to clients on initialize and usually surface in the
	// model's system prompt. Use them to explain how your tools fit together.
	Instructions string
}

// NewServer creates an MCP server identified by name and version.
func NewServer(name, version string, opts *ServerOptions) *Server {
	var o sdk.ServerOptions
	if opts != nil {
		o.Instructions = opts.Instructions
	}
	return &Server{Server: sdk.NewServer(&sdk.Implementation{Name: name, Version: version}, &o)}
}

// AddTool registers a typed tool. Input and output JSON schemas are inferred
// from In and Out (use `json` and `jsonschema:"description"` struct tags),
// arguments are validated, and the result is returned as structured content.
//
//	mcp.AddTool(srv, "weather", "Current weather for a city",
//	    func(ctx context.Context, in struct{ City string `json:"city"` }) (Weather, error) { ... })
func AddTool[In, Out any](s *Server, name, description string, fn func(ctx context.Context, in In) (Out, error), opts ...ToolOption) {
	t := &sdk.Tool{Name: name, Description: description}
	for _, opt := range opts {
		opt(t)
	}
	sdk.AddTool(s.Server, t, func(ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
		out, err := fn(ctx, in)
		return nil, out, err
	})
}

// ToolOption customizes a tool definition.
type ToolOption func(*sdk.Tool)

// ReadOnly marks a tool as not modifying its environment.
func ReadOnly() ToolOption {
	return func(t *sdk.Tool) {
		if t.Annotations == nil {
			t.Annotations = &sdk.ToolAnnotations{}
		}
		t.Annotations.ReadOnlyHint = true
	}
}

// Destructive marks a tool as potentially destructive.
func Destructive() ToolOption {
	return func(t *sdk.Tool) {
		if t.Annotations == nil {
			t.Annotations = &sdk.ToolAnnotations{}
		}
		yes := true
		t.Annotations.DestructiveHint = &yes
	}
}

// Title sets a human-readable display title.
func Title(title string) ToolOption { return func(t *sdk.Tool) { t.Title = title } }

// AddRegistry exposes every tool in a Forest registry as an MCP tool.
func (s *Server) AddRegistry(reg *tools.Registry) error {
	for _, t := range reg.List() {
		if err := s.AddForestTool(t); err != nil {
			return err
		}
	}
	return nil
}

// AddForestTool exposes one Forest tool as an MCP tool.
func (s *Server) AddForestTool(t *tools.Tool) error {
	schema, err := toolhub.SchemaJSON(t.Parameters)
	if err != nil {
		return err
	}
	exec := t.Execute
	s.Server.AddTool(&sdk.Tool{Name: t.Name, Description: t.Description, InputSchema: schema},
		func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			args := string(req.Params.Arguments)
			if args == "" {
				args = "{}"
			}
			out, err := exec(ctx, args)
			if err != nil {
				return errorResult(err), nil
			}
			return textResult(out), nil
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
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s.Server },
		&sdk.StreamableHTTPOptions{Stateless: opts.Stateless, JSONResponse: opts.JSONResponse})
	if opts.BearerToken == "" {
		return h
	}
	return RequireBearer(opts.BearerToken, h)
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
