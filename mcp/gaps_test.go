package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/trace"
)

type headerRoleGuard struct {
	requiredRole string
}

func (g headerRoleGuard) CanActivate(c *forest.Ctx) (bool, error) {
	if c.Header("X-Role") != g.requiredRole {
		return false, nil
	}
	return true, nil
}

func TestMCPOAuthMetadataAndOriginChecks(t *testing.T) {
	srv := mcp.NewServer("forest-oauth-demo", "1.0.0", nil)
	mcp.AddTool(srv, "ping", "Ping tool", func(_ context.Context, _ struct{}) (map[string]string, error) {
		return map[string]string{"pong": "ok"}, nil
	})

	oauthCfg := &mcp.OAuthConfig{
		Resource:             "https://api.example.com/mcp",
		ResourceName:         "Forest MCP API",
		AuthorizationServers: []string{"https://auth.example.com"},
		ScopesSupported:      []string{"orders:read", "orders:write"},
		Verifier: mcp.StaticTokensVerifier(map[string]mcp.TokenInfo{
			"valid-token": {
				UserID:     "usr_42",
				Scopes:     []string{"orders:read", "orders:write"},
				Expiration: time.Now().Add(time.Hour),
			},
		}),
	}

	app := forest.New([]*forest.Module{
		mcp.ModuleWithOptions(mcp.ModuleOptions{
			Server: srv,
			Path:   "/mcp",
			HTTP: &mcp.HTTPOptions{
				OAuth:          oauthCfg,
				Stateless:      true,
				JSONResponse:   true,
				AllowedOrigins: []string{"https://app.example.com"},
				AllowedHosts:   []string{"api.example.com"},
			},
		}),
	})
	if err := app.Init(context.Background()); err != nil {
		t.Fatalf("app.Init: %v", err)
	}

	// 1. RFC 9728 Protected Resource Metadata discovery endpoint
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", nil)
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for metadata, got %d: %s", rec.Code, rec.Body.String())
	}
	var meta map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatalf("unmarshal metadata: %v", err)
	}
	if meta["resource"] != "https://api.example.com/mcp" {
		t.Fatalf("unexpected resource in metadata: %v", meta)
	}

	// 2. Unauthenticated MCP call -> 401 with WWW-Authenticate Bearer resource_metadata
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	req.Host = "api.example.com"
	req.Header.Set("Content-Type", "application/json")
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}
	wwwAuth := rec.Header().Get("WWW-Authenticate")
	if !strings.Contains(wwwAuth, "Bearer") || !strings.Contains(wwwAuth, "/.well-known/oauth-protected-resource/mcp") {
		t.Fatalf("unexpected WWW-Authenticate header: %q", wwwAuth)
	}

	// 3. Disallowed Origin -> 403 Forbidden
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`))
	req.Host = "api.example.com"
	req.Header.Set("Origin", "https://evil.example.com")
	req.Header.Set("Authorization", "Bearer valid-token")
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bad origin, got %d", rec.Code)
	}

	// 4. Disallowed Host (DNS rebinding) -> 403 Forbidden
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`))
	req.Host = "evil.local:8080"
	req.Header.Set("Authorization", "Bearer valid-token")
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bad host, got %d", rec.Code)
	}

	// 5. Valid Bearer token + allowed Host + non-browser client (no Origin) passes auth
	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initBody))
	req.Host = "api.example.com"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer valid-token")
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid bearer token, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestMCPInMemoryClientScopesGuardsProgressResourcesPrompts(t *testing.T) {
	ctx := context.Background()
	srv := mcp.NewServer("forest-shop", "1.0.0", nil)

	var intercepted []string
	var mu sync.Mutex
	srv.UseInterceptors(func(ctx context.Context, ec *mcp.ExecutionContext, next func(context.Context) (any, error)) (any, error) {
		mu.Lock()
		intercepted = append(intercepted, ec.Method+":"+ec.Name)
		mu.Unlock()
		return next(ctx)
	})

	// Scoped + progress-reporting tool
	type ExportInput struct {
		Count int `json:"count"`
	}
	type ExportOutput struct {
		Exported int    `json:"exported"`
		UserID   string `json:"user_id"`
	}
	mcp.AddToolWithContext(srv, "export-orders", "Export orders with progress",
		func(ctx context.Context, ec *mcp.ExecutionContext, in ExportInput) (ExportOutput, error) {
			for i := 1; i <= in.Count; i++ {
				if err := ec.ReportProgress(ctx, float64(i), float64(in.Count), "processing"); err != nil {
					return ExportOutput{}, err
				}
			}
			return ExportOutput{Exported: in.Count, UserID: ec.UserID()}, nil
		},
		mcp.Scopes("orders:write"),
		mcp.WithGuards(mcp.FromForestGuard(headerRoleGuard{requiredRole: "admin"})),
		mcp.Idempotent(),
	)

	// Dual-exported ai.AgentFunction registered onto MCP server
	at := ai.AgentFunction("double", "Double a number", func(_ context.Context, in struct {
		N int `json:"n"`
	}) (map[string]int, error) {
		return map[string]int{"result": in.N * 2}, nil
	}, ai.ToolReadOnly())
	if err := srv.AddForestTool(at.AsTool(), mcp.ReadOnly(), mcp.Scopes("orders:read")); err != nil {
		t.Fatalf("AddForestTool: %v", err)
	}

	// Static resource
	srv.AddResource("config://shop", "shop-config", func(_ context.Context, _ *mcp.ExecutionContext) (mcp.ResourceContent, error) {
		return mcp.ResourceJSON("config://shop", map[string]any{"currency": "USD"})
	}, mcp.ResourceMIMEType("application/json"), mcp.ResourceScopes("orders:read"))

	// Resource template with RFC 6570 variables
	srv.AddResourceTemplate("tickets://{org}/{id}", "ticket", func(_ context.Context, _ *mcp.ExecutionContext, params map[string]string) (mcp.ResourceContent, error) {
		return mcp.ResourceJSON("tickets://"+params["org"]+"/"+params["id"], map[string]string{
			"org": params["org"],
			"id":  params["id"],
		})
	}, mcp.ResourceMIMEType("application/json"))

	// Prompt with required arg
	srv.AddPrompt("draft-reply", "Draft customer reply",
		func(_ context.Context, _ *mcp.ExecutionContext, args map[string]string) ([]mcp.PromptMessageSpec, error) {
			return []mcp.PromptMessageSpec{
				mcp.UserPrompt("Draft a polite reply for ticket " + args["ticket_id"]),
			}, nil
		},
		mcp.PromptArg("ticket_id", "Ticket ID", true),
		mcp.PromptScopes("orders:read"),
	)

	// 1. Authorized admin client with full scopes + progress capture
	var liveProgress []mcp.ProgressEvent
	var progMu sync.Mutex
	hdr := http.Header{"X-Role": []string{"admin"}}
	tc, err := mcp.NewTestClient(ctx, srv,
		mcp.WithTestUser("usr_admin"),
		mcp.WithTestScopes("orders:read", "orders:write"),
		mcp.WithTestHeaders(hdr),
		mcp.OnProgress(func(ev mcp.ProgressEvent) {
			progMu.Lock()
			liveProgress = append(liveProgress, ev)
			progMu.Unlock()
		}),
	)
	if err != nil {
		t.Fatalf("NewTestClient: %v", err)
	}

	// Call tool with progress token
	res, err := tc.CallToolWithProgress(ctx, "export-orders", map[string]any{"count": 3}, "prog-42")
	if err != nil {
		t.Fatalf("CallToolWithProgress: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res)
	}
	var out ExportOutput
	if err := tc.CallToolJSON(ctx, "export-orders", map[string]any{"count": 2}, &out); err != nil {
		t.Fatalf("CallToolJSON: %v", err)
	}
	if out.Exported != 2 || out.UserID != "usr_admin" {
		t.Fatalf("unexpected export output: %+v", out)
	}

	// Wait briefly for async progress notifications over in-memory transport
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if len(tc.ProgressEvents()) >= 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := len(tc.ProgressEvents()); got != 3 {
		t.Fatalf("expected 3 progress events, got %d", got)
	}
	progMu.Lock()
	if len(liveProgress) != 3 {
		t.Fatalf("expected 3 OnProgress callbacks, got %d", len(liveProgress))
	}
	progMu.Unlock()

	// Call dual-exported AgentFunction tool
	var dbl map[string]int
	if err := tc.CallToolJSON(ctx, "double", map[string]any{"n": 21}, &dbl); err != nil {
		t.Fatalf("CallToolJSON double: %v", err)
	}
	if dbl["result"] != 42 {
		t.Fatalf("expected 42, got %v", dbl)
	}

	// Read static resource
	rres, err := tc.ReadResource(ctx, "config://shop")
	if err != nil || len(rres.Contents) != 1 || !strings.Contains(rres.Contents[0].Text, `"USD"`) {
		t.Fatalf("ReadResource static failed: err=%v res=%+v", err, rres)
	}

	// Read dynamic resource template
	tres, err := tc.ReadResource(ctx, "tickets://acme/tkt-99")
	if err != nil || len(tres.Contents) != 1 || !strings.Contains(tres.Contents[0].Text, `"tkt-99"`) {
		t.Fatalf("ReadResource template failed: err=%v res=%+v", err, tres)
	}

	// Get prompt (valid)
	pres, err := tc.GetPrompt(ctx, "draft-reply", map[string]string{"ticket_id": "tkt-99"})
	if err != nil || len(pres.Messages) != 1 {
		t.Fatalf("GetPrompt failed: err=%v res=%+v", err, pres)
	}

	// Get prompt (missing required argument)
	if _, err := tc.GetPrompt(ctx, "draft-reply", map[string]string{}); err == nil {
		t.Fatalf("expected error for missing required prompt arg")
	}

	// Verify server interceptor ran
	mu.Lock()
	if len(intercepted) < 5 {
		t.Fatalf("expected server interceptor calls, got %v", intercepted)
	}
	mu.Unlock()
	_ = tc.Close()

	// 2. Client missing required scope ("orders:write") must be rejected
	tcReadOnly, err := mcp.NewTestClient(ctx, srv,
		mcp.WithTestUser("usr_reader"),
		mcp.WithTestScopes("orders:read"),
		mcp.WithTestHeaders(hdr),
	)
	if err != nil {
		t.Fatalf("NewTestClient read-only: %v", err)
	}
	defer tcReadOnly.Close()

	unauthRes, err := tcReadOnly.CallTool(ctx, "export-orders", map[string]any{"count": 1})
	if err == nil && (unauthRes == nil || !unauthRes.IsError) {
		t.Fatalf("expected scope denial for export-orders without orders:write")
	}

	// 3. Client with scope but failing Forest Guard (wrong X-Role) must be rejected
	_ = tcReadOnly.Close()
	tcNonAdmin, err := mcp.NewTestClient(ctx, srv,
		mcp.WithTestUser("usr_member"),
		mcp.WithTestScopes("orders:read", "orders:write"),
		mcp.WithTestHeaders(http.Header{"X-Role": []string{"member"}}),
	)
	if err != nil {
		t.Fatalf("NewTestClient non-admin: %v", err)
	}
	defer tcNonAdmin.Close()

	guardRes, err := tcNonAdmin.CallTool(ctx, "export-orders", map[string]any{"count": 1})
	if err == nil && (guardRes == nil || !guardRes.IsError) {
		t.Fatalf("expected Forest guard denial for non-admin role")
	}
}

func TestMCPStdioLoggerAndTracing(t *testing.T) {
	var stderrBuf bytes.Buffer
	log := mcp.NewStdioLoggerTo(&stderrBuf, nil)
	log.Info("mcp ready", "transport", "stdio")
	if !strings.Contains(stderrBuf.String(), "mcp ready") {
		t.Fatalf("expected log written to stderr buffer, got %q", stderrBuf.String())
	}

	// Verify tracing middleware records a span when trace is enabled
	store := trace.NewMemoryStore(100)
	ctx := trace.WithRecorder(context.Background(), store)

	srv := mcp.NewServer("traced-mcp", "1.0.0", nil)
	mcp.AddTool(srv, "echo", "Echo", func(_ context.Context, in struct {
		Msg string `json:"msg"`
	}) (map[string]string, error) {
		if in.Msg == "boom" {
			return nil, errors.New("boom")
		}
		return map[string]string{"msg": in.Msg}, nil
	})

	tc, err := mcp.NewTestClient(ctx, srv)
	if err != nil {
		t.Fatalf("NewTestClient: %v", err)
	}
	defer tc.Close()

	if _, err := tc.CallTool(ctx, "echo", map[string]any{"msg": "hi"}); err != nil {
		t.Fatalf("CallTool echo: %v", err)
	}
	found := false
	spans := store.SearchSpans(trace.SpanQuery{})
	for _, sp := range spans {
		if strings.HasPrefix(sp.Name, "mcp.tools/call:") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected at least 1 traced mcp.tools/call span, got %d spans", len(spans))
	}
}
