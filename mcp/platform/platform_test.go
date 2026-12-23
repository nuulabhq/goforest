package platform

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/mcp/customtools"
	"github.com/nuulabhq/goforest/tools"
)

func upstreamURL(t *testing.T) string {
	t.Helper()
	s := mcp.NewServer("notes", "1", nil)
	mcp.AddTool(s, "count", "Count notes", func(context.Context, struct{}) (map[string]int, error) {
		return map[string]int{"notes": 3}, nil
	})
	srv := httptest.NewServer(s.Handler(nil))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestPlatformGatewayWithAllSources(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	reg := tools.NewRegistry()
	_ = reg.Register(&tools.Tool{Name: "echo", Description: "Echo input",
		Execute: func(_ context.Context, in string) (string, error) { return in, nil }})

	store := customtools.NewMemoryStore()
	p, err := New(ctx, Config{
		DisableForest:   true,
		Registries:      map[string]*tools.Registry{"local": reg},
		CustomTools:     store,
		ManageTools:     true,
		AllowScriptMgmt: true,
		UpstreamsFile:   filepath.Join(dir, "mcp.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	if err := p.AddUpstream(ctx, mcp.ServerConfig{Name: "notes", URL: upstreamURL(t), Headers: map[string]string{"X-Key": "secret"}}); err != nil {
		t.Fatal(err)
	}
	if err := p.AddUpstream(ctx, mcp.ServerConfig{Name: "local", URL: "http://x"}); err == nil {
		t.Fatal("name collisions with existing sources must be rejected")
	}
	status := p.Upstreams(ctx)
	if len(status) != 1 || status[0].Tools != 1 || status[0].Config.Headers["X-Key"] == "secret" {
		t.Fatalf("upstream status = %+v", status)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "mcp.json"))
	if !strings.Contains(string(data), `"notes"`) {
		t.Fatalf("upstream not persisted: %s", data)
	}
	if info, _ := os.Stat(filepath.Join(dir, "mcp.json")); info.Mode().Perm() != 0o600 {
		t.Fatalf("mcp.json must be 0600, got %v", info.Mode().Perm())
	}

	srv, err := p.NewMCPServer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(srv.Handler(nil))
	defer h.Close()
	c, err := mcp.Connect(ctx, mcp.ServerConfig{Name: "gw", URL: h.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// A model creates a script tool through MCP, then calls it through the gateway.
	created, err := c.CallTool(ctx, "create_custom_tool", map[string]any{
		"name": "notes_plus_echo", "description": "Count notes and echo", "kind": "script",
		"script": map[string]any{"code": `const [n, e] = await parallel([{tool: "notes.count"}, {tool: "local.echo", args: {v: args.v}}]); return n.notes + e.v;`},
	})
	if err != nil || created.IsError {
		t.Fatalf("create_custom_tool: %v %s", err, created.Text)
	}
	res, err := c.CallTool(ctx, "call_tools", map[string]any{"calls": []map[string]any{
		{"tool": "custom.notes_plus_echo", "args": map[string]any{"v": 4}},
	}})
	if err != nil || !strings.Contains(string(res.JSON()), `"output":7`) {
		t.Fatalf("call custom tool: %v %s", err, res.JSON())
	}

	if !p.RemoveUpstream("notes") || p.RemoveUpstream("notes") {
		t.Fatal("remove upstream semantics")
	}
	data, _ = os.ReadFile(filepath.Join(dir, "mcp.json"))
	if strings.Contains(string(data), `"notes"`) {
		t.Fatalf("removed upstream still persisted: %s", data)
	}
}

func TestLoadsClaudeStyleConfigAndDirectMode(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "mcp.json")
	cfg, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"notes": map[string]any{"url": upstreamURL(t)}}})
	_ = os.WriteFile(file, cfg, 0o600)

	p, err := New(ctx, Config{DisableForest: true, UpstreamsFile: file, Mode: ModeDirect, DisableCode: true})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if p.Runner() != nil {
		t.Fatal("code mode should be disabled")
	}
	srv, err := p.NewMCPServer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(srv.Handler(nil))
	defer h.Close()
	c, err := mcp.Connect(ctx, mcp.ServerConfig{Name: "d", URL: h.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	res, err := c.CallTool(ctx, "notes.count", nil)
	if err != nil || string(res.JSON()) != `{"notes":3}` {
		t.Fatalf("direct mode call = %v %s", err, res.JSON())
	}
}

func TestBadUpstreamDoesNotBlockStartup(t *testing.T) {
	p, err := New(context.Background(), Config{DisableForest: true, Upstreams: []mcp.ServerConfig{{Name: "dead", URL: "http://127.0.0.1:1/mcp"}}})
	if err == nil || p == nil {
		t.Fatalf("expected a usable platform plus an error, got %v %v", p, err)
	}
	if len(p.Hub.Providers()) != 0 {
		t.Fatal("failed upstream must not be registered")
	}
}
