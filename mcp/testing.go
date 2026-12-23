package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// ProgressEvent captures a notifications/progress update sent by an MCP server.
type ProgressEvent struct {
	Token    any
	Progress float64
	Total    float64
	Message  string
}

// TestClient is an in-memory MCP client wired directly to a Forest *mcp.Server
// over sdk.NewInMemoryTransports() for fast, zero-socket unit and E2E tests.
type TestClient struct {
	srv           *Server
	client        *sdk.Client
	clientSession *sdk.ClientSession
	serverSession *sdk.ServerSession
	prevHook      func(*ExecutionContext)

	mu       sync.Mutex
	progress []ProgressEvent
	onProg   func(ProgressEvent)
}

type testClientConfig struct {
	tokenInfo  *TokenInfo
	headers    http.Header
	user       any
	onProgress func(ProgressEvent)
}

// TestClientOption customizes NewTestClient.
type TestClientOption func(*testClientConfig)

// WithTestTokenInfo injects verified OAuth TokenInfo (user ID, scopes, claims)
// into every MCP request made by the in-memory TestClient.
func WithTestTokenInfo(info *TokenInfo) TestClientOption {
	return func(c *testClientConfig) {
		if info != nil {
			cp := *info
			cp.Scopes = append([]string(nil), info.Scopes...)
			c.tokenInfo = &cp
		}
	}
}

// WithTestScopes injects an authenticated TokenInfo carrying the given OAuth scopes.
func WithTestScopes(scopes ...string) TestClientOption {
	return func(c *testClientConfig) {
		if c.tokenInfo == nil {
			c.tokenInfo = &TokenInfo{UserID: "test-user"}
		}
		c.tokenInfo.Scopes = append([]string(nil), scopes...)
	}
}

// WithTestUser sets the UserID (and optional User principal) for the in-memory client.
func WithTestUser(userID string, principal ...any) TestClientOption {
	return func(c *testClientConfig) {
		if c.tokenInfo == nil {
			c.tokenInfo = &TokenInfo{}
		}
		c.tokenInfo.UserID = userID
		if len(principal) > 0 {
			c.user = principal[0]
		}
	}
}

// WithTestHeaders sets synthetic HTTP headers visible to MCP guards and handlers.
func WithTestHeaders(h http.Header) TestClientOption {
	return func(c *testClientConfig) {
		c.headers = h.Clone()
	}
}

// OnProgress registers a callback invoked whenever the server emits a progress notification.
func OnProgress(fn func(ProgressEvent)) TestClientOption {
	return func(c *testClientConfig) { c.onProgress = fn }
}

// NewTestClient connects an in-memory MCP client to srv with zero network overhead.
func NewTestClient(ctx context.Context, srv *Server, opts ...TestClientOption) (*TestClient, error) {
	if srv == nil {
		return nil, fmt.Errorf("mcp: server is required")
	}
	cfg := &testClientConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}

	tc := &TestClient{
		srv:    srv,
		onProg: cfg.onProgress,
	}

	if cfg.tokenInfo != nil || cfg.headers != nil || cfg.user != nil {
		srv.mu.Lock()
		tc.prevHook = srv.contextHook
		srv.contextHook = func(ec *ExecutionContext) {
			if cfg.tokenInfo != nil && ec.TokenInfo == nil {
				cp := *cfg.tokenInfo
				cp.Scopes = append([]string(nil), cfg.tokenInfo.Scopes...)
				ec.TokenInfo = &cp
			}
			if cfg.headers != nil && ec.Headers == nil {
				ec.Headers = cfg.headers.Clone()
			}
			if cfg.user != nil && ec.User == nil {
				ec.User = cfg.user
			}
		}
		srv.mu.Unlock()
	}

	serverTransport, clientTransport := sdk.NewInMemoryTransports()
	ss, err := srv.Server.Connect(ctx, serverTransport, nil)
	if err != nil {
		tc.restoreHook()
		return nil, fmt.Errorf("mcp: connect in-memory server: %w", err)
	}
	tc.serverSession = ss

	client := sdk.NewClient(&sdk.Implementation{Name: "forest-test-client", Version: "0.1.0"}, &sdk.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *sdk.ProgressNotificationClientRequest) {
			if req == nil || req.Params == nil {
				return
			}
			ev := ProgressEvent{
				Token:    req.Params.ProgressToken,
				Progress: req.Params.Progress,
				Total:    req.Params.Total,
				Message:  req.Params.Message,
			}
			tc.mu.Lock()
			tc.progress = append(tc.progress, ev)
			cb := tc.onProg
			tc.mu.Unlock()
			if cb != nil {
				cb(ev)
			}
		},
	})
	tc.client = client

	cs, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		_ = ss.Close()
		tc.restoreHook()
		return nil, fmt.Errorf("mcp: connect in-memory client: %w", err)
	}
	tc.clientSession = cs
	return tc, nil
}

func (tc *TestClient) restoreHook() {
	if tc.srv == nil {
		return
	}
	tc.srv.mu.Lock()
	tc.srv.contextHook = tc.prevHook
	tc.srv.mu.Unlock()
}

// Close closes both ends of the in-memory MCP connection.
func (tc *TestClient) Close() error {
	var firstErr error
	if tc.clientSession != nil {
		if err := tc.clientSession.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if tc.serverSession != nil {
		if err := tc.serverSession.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	tc.restoreHook()
	return firstErr
}

// ProgressEvents returns a snapshot of all progress notifications received so far.
func (tc *TestClient) ProgressEvents() []ProgressEvent {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return append([]ProgressEvent(nil), tc.progress...)
}

// ListTools lists all tools registered on the server.
func (tc *TestClient) ListTools(ctx context.Context) ([]*sdk.Tool, error) {
	res, err := tc.clientSession.ListTools(ctx, &sdk.ListToolsParams{})
	if err != nil {
		return nil, err
	}
	return res.Tools, nil
}

// CallTool invokes a named tool with JSON-serializable arguments (map or struct).
func (tc *TestClient) CallTool(ctx context.Context, name string, args any) (*sdk.CallToolResult, error) {
	return tc.clientSession.CallTool(ctx, &sdk.CallToolParams{
		Name:      name,
		Arguments: args,
	})
}

// CallToolWithProgress invokes a named tool with a progressToken so the server's
// ReportProgress calls are delivered to ProgressEvents() and OnProgress callbacks.
func (tc *TestClient) CallToolWithProgress(ctx context.Context, name string, args any, progressToken any) (*sdk.CallToolResult, error) {
	if progressToken == nil {
		progressToken = "test-progress-1"
	}
	params := &sdk.CallToolParams{
		Name:      name,
		Arguments: args,
	}
	params.SetProgressToken(progressToken)
	return tc.clientSession.CallTool(ctx, params)
}

// CallToolJSON invokes a tool and decodes its structured or text JSON result into dst.
func (tc *TestClient) CallToolJSON(ctx context.Context, name string, args any, dst any) error {
	res, err := tc.CallTool(ctx, name, args)
	if err != nil {
		return err
	}
	if res.IsError {
		return fmt.Errorf("mcp: tool %q error: %s", name, extractResultText(res))
	}
	if dst == nil {
		return nil
	}
	if res.StructuredContent != nil {
		b, err := json.Marshal(res.StructuredContent)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, dst)
	}
	return json.Unmarshal([]byte(extractResultText(res)), dst)
}

// ListResources lists static resources exposed by the server.
func (tc *TestClient) ListResources(ctx context.Context) ([]*sdk.Resource, error) {
	res, err := tc.clientSession.ListResources(ctx, &sdk.ListResourcesParams{})
	if err != nil {
		return nil, err
	}
	return res.Resources, nil
}

// ListResourceTemplates lists URI templates exposed by the server.
func (tc *TestClient) ListResourceTemplates(ctx context.Context) ([]*sdk.ResourceTemplate, error) {
	res, err := tc.clientSession.ListResourceTemplates(ctx, &sdk.ListResourceTemplatesParams{})
	if err != nil {
		return nil, err
	}
	return res.ResourceTemplates, nil
}

// ReadResource reads a resource by URI.
func (tc *TestClient) ReadResource(ctx context.Context, uri string) (*sdk.ReadResourceResult, error) {
	return tc.clientSession.ReadResource(ctx, &sdk.ReadResourceParams{URI: uri})
}

// ListPrompts lists all prompts registered on the server.
func (tc *TestClient) ListPrompts(ctx context.Context) ([]*sdk.Prompt, error) {
	res, err := tc.clientSession.ListPrompts(ctx, &sdk.ListPromptsParams{})
	if err != nil {
		return nil, err
	}
	return res.Prompts, nil
}

// GetPrompt fetches a prompt with the supplied template arguments.
func (tc *TestClient) GetPrompt(ctx context.Context, name string, args map[string]string) (*sdk.GetPromptResult, error) {
	return tc.clientSession.GetPrompt(ctx, &sdk.GetPromptParams{Name: name, Arguments: args})
}

func extractResultText(res *sdk.CallToolResult) string {
	if res == nil {
		return ""
	}
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			return tc.Text
		}
	}
	return ""
}
