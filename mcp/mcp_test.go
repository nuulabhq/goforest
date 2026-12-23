package mcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/mcp/codemode"
	"github.com/nuulabhq/goforest/mcp/toolhub"
	"github.com/nuulabhq/goforest/tools"
)

type weatherIn struct {
	City string `json:"city" jsonschema:"city name"`
}

type weatherOut struct {
	City  string  `json:"city"`
	TempC float64 `json:"temp_c"`
}

func newTypedServer() *mcp.Server {
	s := mcp.NewServer("weather", "1.0.0", &mcp.ServerOptions{Instructions: "Weather tools."})
	mcp.AddTool(s, "current_weather", "Current weather for a city", func(_ context.Context, in weatherIn) (weatherOut, error) {
		return weatherOut{City: in.City, TempC: float64(len(in.City))}, nil
	}, mcp.ReadOnly(), mcp.Title("Current weather"))
	return s
}

func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestTypedServerAndClientRoundTrip(t *testing.T) {
	ctx := context.Background()
	url := serve(t, newTypedServer().Handler(nil))
	c, err := mcp.Connect(ctx, mcp.ServerConfig{Name: "weather", URL: url})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if info := c.ServerInfo(); info == nil || info.Name != "weather" {
		t.Fatalf("handshake server info = %+v", info)
	}
	list, err := c.ListTools(ctx, false)
	if err != nil || len(list) != 1 || list[0].Name != "current_weather" || !list[0].Annotations.ReadOnlyHint {
		t.Fatalf("tools = %+v, %v", list, err)
	}
	res, err := c.CallTool(ctx, "current_weather", map[string]any{"city": "Oslo"})
	if err != nil || res.IsError {
		t.Fatalf("call: %v %+v", err, res)
	}
	if string(res.JSON()) != `{"city":"Oslo","temp_c":4}` {
		t.Fatalf("structured result = %s", res.JSON())
	}
	// Schema validation from the inferred input schema.
	bad, err := c.CallTool(ctx, "current_weather", map[string]any{"city": 5})
	if err == nil && (bad == nil || !bad.IsError) {
		t.Fatalf("invalid args should be rejected, got %+v", bad)
	}
}

func TestBearerAuth(t *testing.T) {
	url := serve(t, newTypedServer().Handler(&mcp.HTTPOptions{BearerToken: "t0k"}))
	if _, err := mcp.Connect(context.Background(), mcp.ServerConfig{Name: "w", URL: url}); err == nil {
		t.Fatal("connect without token should fail")
	}
	c, err := mcp.Connect(context.Background(), mcp.ServerConfig{Name: "w", URL: url, Headers: map[string]string{"Authorization": "Bearer t0k"}})
	if err != nil {
		t.Fatalf("connect with token: %v", err)
	}
	c.Close()
}

func TestRegistryExportAndImport(t *testing.T) {
	ctx := context.Background()
	reg := tools.NewRegistry()
	_ = reg.Register(&tools.Tool{
		Name: "shout", Description: "Uppercase text",
		Parameters: tools.Schema{Type: "object", Properties: map[string]tools.Property{"text": {Type: "string"}}, Required: []string{"text"}},
		Execute: func(_ context.Context, in string) (string, error) {
			var v struct{ Text string }
			_ = json.Unmarshal([]byte(in), &v)
			return strings.ToUpper(v.Text), nil
		},
	})
	s := mcp.NewServer("text", "1", nil)
	if err := s.AddRegistry(reg); err != nil {
		t.Fatal(err)
	}
	c, err := mcp.Connect(ctx, mcp.ServerConfig{Name: "text", URL: serve(t, s.Handler(&mcp.HTTPOptions{Stateless: true}))})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// Import the remote MCP tools into a fresh Forest registry, as an agent would.
	local := tools.NewRegistry()
	if err := c.RegisterTools(ctx, local, "remote_"); err != nil {
		t.Fatal(err)
	}
	tool, ok := local.Get("remote_shout")
	if !ok || tool.Parameters.Properties["text"].Type != "string" || tool.Parameters.Required[0] != "text" {
		t.Fatalf("imported tool = %+v", tool)
	}
	out, err := tool.Execute(ctx, `{"text":"go"}`)
	if err != nil || out != `"GO"` {
		t.Fatalf("imported execute = %q, %v", out, err)
	}
}

func TestGatewayServerEndToEnd(t *testing.T) {
	ctx := context.Background()
	// Upstream MCP server → hub provider → gateway MCP server → client.
	upstreamURL := serve(t, newTypedServer().Handler(nil))
	upstream, err := mcp.Connect(ctx, mcp.ServerConfig{Name: "weather", URL: upstreamURL})
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()

	hub := toolhub.New()
	_ = hub.Add(upstream.Provider())
	_ = hub.Add(toolhub.FuncProvider("geo", toolhub.Func{Name: "capital", Description: "Capital city of a country",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"country":{"type":"string"}},"required":["country"]}`),
		Handler: func(_ context.Context, a json.RawMessage) (any, error) {
			var in struct{ Country string }
			_ = json.Unmarshal(a, &in)
			return map[string]string{"capital": map[string]string{"norway": "Oslo", "japan": "Tokyo"}[strings.ToLower(in.Country)]}, nil
		}}))

	gw := mcp.NewGatewayServer(hub, codemode.New(hub, codemode.Options{}), nil)
	c, err := mcp.Connect(ctx, mcp.ServerConfig{Name: "gw", URL: serve(t, gw.Handler(nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	list, _ := c.ListTools(ctx, false)
	var names []string
	for _, tl := range list {
		names = append(names, tl.Name)
	}
	if strings.Join(names, ",") != "call_tools,describe_tools,run_code,search_tools" {
		t.Fatalf("gateway tools = %v", names)
	}

	search, err := c.CallTool(ctx, "search_tools", map[string]any{"query": "weather city"})
	if err != nil || !strings.Contains(search.Text, "weather.current_weather") {
		t.Fatalf("search_tools = %v %s", err, search.Text)
	}

	batch, err := c.CallTool(ctx, "call_tools", map[string]any{
		"calls": []map[string]any{
			{"id": "cap", "tool": "geo.capital", "args": map[string]any{"country": "Japan"}},
			{"id": "wx", "tool": "weather.current_weather", "args": map[string]any{"city": map[string]any{"$ref": "cap.capital"}}, "select": []string{"temp_c"}},
		},
		"return": []string{"wx"},
	})
	if err != nil || batch.IsError {
		t.Fatalf("call_tools: %v %s", err, batch.Text)
	}
	var br toolhub.BatchResult
	_ = json.Unmarshal(batch.JSON(), &br)
	if len(br.Results) != 1 || string(br.Results[0].Output) != "5" {
		t.Fatalf("chained batch = %s", batch.JSON())
	}

	code, err := c.CallTool(ctx, "run_code", map[string]any{"code": `
		const caps = await parallel([
		  { tool: "geo.capital", args: { country: "Norway" } },
		  { tool: "geo.capital", args: { country: "Japan" } },
		]);
		const temps = await parallel(caps.map(c => ({ tool: "weather.current_weather", args: { city: c.capital }, select: ["temp_c"] })));
		return Math.max(...temps);`})
	if err != nil || code.IsError {
		t.Fatalf("run_code: %v %s", err, code.Text)
	}
	if !strings.Contains(string(code.JSON()), `"result":5`) {
		t.Fatalf("run_code result = %s", code.JSON())
	}
}

func TestDirectModeExposesHubTools(t *testing.T) {
	ctx := context.Background()
	hub := toolhub.New()
	_ = hub.Add(toolhub.FuncProvider("util", toolhub.Func{Name: "now", Description: "Fixed time", ReadOnly: true,
		Handler: func(context.Context, json.RawMessage) (any, error) { return map[string]string{"t": "noon"}, nil }}))
	s := mcp.NewServer("direct", "1", nil)
	if err := s.AddHubTools(ctx, hub); err != nil {
		t.Fatal(err)
	}
	c, err := mcp.Connect(ctx, mcp.ServerConfig{Name: "d", URL: serve(t, s.Handler(nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	res, err := c.CallTool(ctx, "util.now", nil)
	if err != nil || string(res.JSON()) != `{"t":"noon"}` {
		t.Fatalf("direct call = %v %s", err, res.JSON())
	}
}

func TestServerConfigValidationAndRedaction(t *testing.T) {
	for _, c := range []mcp.ServerConfig{{}, {Name: "a"}, {Name: "a", Command: "x", URL: "http://y"}, {Name: "a.b", Command: "x"}} {
		if c.Validate() == nil {
			t.Errorf("%+v should be invalid", c)
		}
	}
	r := mcp.ServerConfig{Name: "gh", Command: "x", Env: map[string]string{"TOKEN": "secret"}}.Redacted()
	if r.Env["TOKEN"] == "secret" {
		t.Fatal("env values must be redacted")
	}
}

func TestServerConfigTimeoutJSON(t *testing.T) {
	for in, want := range map[string]string{`"30s"`: "30s", `2000000000`: "2s", `null`: "0s"} {
		var c mcp.ServerConfig
		if err := json.Unmarshal([]byte(`{"name":"x","url":"http://h/mcp","timeout":`+in+`}`), &c); err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if c.Timeout.String() != want || c.URL != "http://h/mcp" {
			t.Fatalf("%s: got %v", in, c)
		}
	}
	var c mcp.ServerConfig
	if err := json.Unmarshal([]byte(`{"name":"x","timeout":"soon"}`), &c); err == nil {
		t.Fatal("bad duration accepted")
	}
}
