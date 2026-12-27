package plugin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/plugin"
	"github.com/nuulabhq/goforest/plugin/manifest"
	"github.com/nuulabhq/goforest/tools"
)

const (
	path = "/plugins/park/trails/lookup"
	tool = "park__trails__lookup"
	args = `{"name":"cedar"}`
)

func trails() manifest.Manifest {
	return manifest.Manifest{
		SchemaVersion: 1, ID: "park/trails", Version: "v1.0.0", Forest: "v0.7.0", Description: "Trail conditions",
		Features: []string{"service", "rest", "sdk", "ai", "mcp"},
		Actions: []manifest.Action{{
			Name: "lookup", Description: "Check a trail",
			Input:  map[string]manifest.Field{"name": {Type: "string", Description: "Trail slug"}},
			Output: map[string]manifest.Field{"open": {Type: "boolean"}},
			REST:   path, SDK: true, AI: true, MCP: true, ReadOnly: true,
		}},
	}
}

type input struct {
	Name string `json:"name" validate:"required,max=32"`
}
type output struct {
	Open bool `json:"open"`
}

func lookup(_ context.Context, in input) (output, error) {
	if in.Name == "broken" {
		return output{}, errors.New("private upstream error")
	}
	return output{Open: in.Name == "cedar"}, nil
}

func newPlugin(t *testing.T, m manifest.Manifest, opts plugin.Options) *plugin.Plugin {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	p, err := plugin.Load(raw, opts)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func mount(t *testing.T, p *plugin.Plugin) *forest.App {
	t.Helper()
	mod, err := p.Module()
	if err != nil {
		t.Fatal(err)
	}
	app := forest.New([]*forest.Module{mod})
	if err := app.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close(context.Background()) })
	return app
}

func post(app *forest.App, path, data string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(data))
	request.Header.Set("Content-Type", "application/json; charset=utf-8")
	response := httptest.NewRecorder()
	app.ServeHTTP(response, request)
	return response
}

func TestSingleHandlerAcrossTransports(t *testing.T) {
	p := newPlugin(t, trails(), plugin.Options{})
	if err := plugin.Bind(p, "lookup", lookup); err != nil {
		t.Fatal(err)
	}
	if err := plugin.Bind(p, "lookup", lookup); err == nil {
		t.Fatal("duplicate binding")
	}
	ctx := t.Context()
	if out, err := p.Call(ctx, "lookup", json.RawMessage(args)); err != nil || string(out) != `{"open":true}` {
		t.Fatalf("%s: %v", out, err)
	}
	app := mount(t, p)
	res := post(app, path, args)
	if res.Code != 200 || res.Body.String() != `{"open":true}` {
		t.Fatalf("%d: %s", res.Code, res.Body.String())
	}
	reg := tools.NewRegistry()
	if err := p.RegisterAI(reg); err != nil {
		t.Fatal(err)
	}
	if err := p.RegisterAI(reg); err == nil {
		t.Fatal("replaced existing tool")
	}
	if out, err := reg.Execute(ctx, tool, args); err != nil || out != `{"open":true}` {
		t.Fatalf("%s: %v", out, err)
	}
	if _, err := reg.Execute(ctx, tool, `{"name":"broken"}`); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("internal error leaked to AI: %v", err)
	}
	srv := mcp.NewServer("park", "1", nil)
	if err := p.RegisterMCP(srv); err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewTestClient(ctx, srv)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	list, err := client.ListTools(ctx)
	if err != nil || len(list) != 1 || list[0].Name != tool || !list[0].Annotations.ReadOnlyHint || list[0].OutputSchema == nil {
		t.Fatalf("MCP metadata %v: %v", list, err)
	}
	for _, name := range []string{"cedar", "fir"} {
		var result output
		err := client.CallToolJSON(ctx, tool, input{Name: name}, &result)
		if err != nil || result.Open != (name == "cedar") {
			t.Fatalf("MCP result %+v: %v", result, err)
		}
	}
	if err := client.CallToolJSON(ctx, tool, input{"broken"}, nil); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("internal error leaked to MCP: %v", err)
	}
}

func TestContractIsStrictAcrossTransports(t *testing.T) {
	p := newPlugin(t, trails(), plugin.Options{})
	var calls atomic.Int32
	if err := plugin.Bind(p, "lookup", func(context.Context, input) (output, error) {
		calls.Add(1)
		return output{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	app := mount(t, p)
	reg := tools.NewRegistry()
	if err := p.RegisterAI(reg); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		``, `null`, `[]`, `{}`, `{"name":null}`, `{"name":""}`, `{"name":42}`, `{"name":{}}`, `{"NAME":"cedar"}`,
		`{"name":"cedar","name":"fir"}`, `{"name":"cedar","n\u0061me":"fir"}`, args + args,
		`{"name":"cedar","unexpected":true}`, `{"name":"` + string([]byte{0xff}) + `"}`,
	} {
		if w := post(app, path, invalid); w.Code != 400 {
			t.Errorf("REST %q returned %d", invalid, w.Code)
		}
		if _, err := reg.Execute(t.Context(), tool, invalid); !errors.Is(err, plugin.ErrInvalidInput) {
			t.Errorf("AI %q: %v", invalid, err)
		}
	}
	if w := post(app, path, args+strings.Repeat(" ", 1<<20)); w.Code != 413 {
		t.Errorf("body limit: %d", w.Code)
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(args)))
	if w.Code != 415 {
		t.Errorf("missing content type: %d", w.Code)
	}
	if calls.Load() != 0 {
		t.Errorf("invalid input reached handler %d times", calls.Load())
	}
}

func TestIndependentExportsAndMissingBindings(t *testing.T) {
	m := trails()
	private := m.Actions[0]
	private.Name, private.REST, private.SDK, private.AI, private.MCP = "local", "", false, false, false
	m.Actions = append(m.Actions, private)
	m.Actions[0].MCP = false
	p := newPlugin(t, m, plugin.Options{})
	reg := tools.NewRegistry()
	srv := mcp.NewServer("park", "1", nil)
	if err := plugin.Bind(p, "lookup", lookup); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Module(); err == nil || p.RegisterAI(reg) == nil || p.RegisterMCP(srv) == nil ||
		len(reg.List()) != 0 {
		t.Fatal("accepted incomplete bindings")
	}
	if err := plugin.Bind(p, "local", lookup); err != nil {
		t.Fatal(err)
	}
	if err := p.RegisterAI(reg); err != nil || len(reg.List()) != 1 {
		t.Fatalf("AI registry: %v", err)
	}
	if err := p.RegisterMCP(srv); err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewTestClient(t.Context(), srv)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if list, err := client.ListTools(t.Context()); err != nil || len(list) != 0 {
		t.Fatalf("unexpected MCP tools: %v, %v", list, err)
	}
	if w := post(mount(t, p), "/plugins/park/trails/local", args); w.Code != 404 {
		t.Fatalf("private HTTP route: %d", w.Code)
	}
	if _, err := p.Call(t.Context(), "local", json.RawMessage(args)); err != nil {
		t.Fatal(err)
	}
}

func TestAuthorizationAndApproval(t *testing.T) {
	m := trails()
	a := &m.Actions[0]
	a.ReadOnly, a.Permission, a.Approval = false, "trails.close", true
	var calls atomic.Int32
	handler := func(ctx context.Context, in input) (output, error) {
		calls.Add(1)
		return lookup(ctx, in)
	}
	check := func(ctx context.Context, inv plugin.Invocation) error {
		if inv.Permission != "trails.close" || inv.Plugin != m.ID || inv.Action != "lookup" ||
			string(inv.Input) != args || (inv.Transport == "rest") != (inv.Request != nil) {
			return errors.New("wrong context")
		}
		if inv.Transport == "mcp" && !mcp.FromContext(ctx).HasScope(inv.Permission) {
			return errors.New("missing scope")
		}
		inv.Input[0] = 'x' // these bytes must never affect the next callback or execution
		return nil
	}
	for _, test := range []struct {
		opts plugin.Options
		want error
	}{
		{plugin.Options{}, plugin.ErrForbidden},
		{plugin.Options{Authorize: check}, plugin.ErrApprovalRequired},
		{plugin.Options{Authorize: check, Approve: func(context.Context, plugin.Invocation) error {
			return errors.New("approval denied")
		}}, plugin.ErrApprovalRequired},
		{plugin.Options{Authorize: check, Approve: check}, nil},
	} {
		ctx := t.Context()
		p := newPlugin(t, m, test.opts)
		if err := plugin.Bind(p, "lookup", handler); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Call(ctx, "lookup", json.RawMessage(args)); !errors.Is(err, test.want) {
			t.Fatalf("local: %v, wanted %v", err, test.want)
		}
		reg := tools.NewRegistry()
		if err := p.RegisterAI(reg); err != nil {
			t.Fatal(err)
		}
		if _, err := reg.Execute(ctx, tool, args); !errors.Is(err, test.want) {
			t.Fatalf("AI: %v, wanted %v", err, test.want)
		}
		wantStatus := 403
		if test.want == nil {
			wantStatus = 200
		}
		if w := post(mount(t, p), path, args); w.Code != wantStatus {
			t.Fatalf("REST: %d (%s), wanted %d", w.Code, w.Body, wantStatus)
		}
		srv := mcp.NewServer("park", "1", nil)
		if err := p.RegisterMCP(srv); err != nil {
			t.Fatal(err)
		}
		client, err := mcp.NewTestClient(ctx, srv, mcp.WithTestScopes("trails.close"))
		if err != nil {
			t.Fatal(err)
		}
		list, err := client.ListTools(ctx)
		if err != nil || len(list) != 1 || !*list[0].Annotations.DestructiveHint || list[0].Meta["forest/approval"] != true {
			t.Fatalf("missing approval metadata: %v, %v", list, err)
		}
		err = client.CallToolJSON(ctx, tool, input{Name: "cedar"}, nil)
		client.Close()
		if (err == nil) != (test.want == nil) {
			t.Fatalf("MCP: %v, wanted %v", err, test.want)
		}
	}
	if calls.Load() != 4 {
		t.Errorf("expected four approved calls, got %d", calls.Load())
	}
}

func TestBindingDriftAndFrozenManifest(t *testing.T) {
	m := trails()
	p, err := plugin.New(m, plugin.Options{})
	if err != nil {
		t.Fatal(err)
	}
	delete(m.Actions[0].Input, "name")
	m.Actions[0].Permission = "denied"
	m.Forest = "v99.0.0"
	if _, err := plugin.New(m, plugin.Options{}); err == nil {
		t.Fatal("accepted incompatible version")
	}
	type wrong struct {
		Name int64 `json:"name"`
	}
	if plugin.Bind(p, "lookup", func(context.Context, wrong) (output, error) { return output{}, nil }) == nil ||
		plugin.Bind(p, "lookup", func(context.Context, input) (wrong, error) { return wrong{}, nil }) == nil ||
		plugin.Bind(p, "missing", lookup) == nil {
		t.Fatal("accepted type drift or undeclared action")
	}
	if err := plugin.Bind(p, "lookup", lookup); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Call(t.Context(), "lookup", json.RawMessage(args)); err != nil {
		t.Fatalf("manifest changed after New: %v", err)
	}
}

func TestNumericRangeAndOptionalFields(t *testing.T) {
	type point struct {
		ID     int64    `json:"id"`
		Rating *float64 `json:"rating,omitempty"`
	}
	m := trails()
	fields := map[string]manifest.Field{"id": {Type: "integer"}, "rating": {Type: "number", Optional: true}}
	m.Actions[0].Input, m.Actions[0].Output = fields, fields
	p := newPlugin(t, m, plugin.Options{})
	if err := plugin.Bind(p, "lookup", func(_ context.Context, pt point) (point, error) {
		pt.ID++
		return pt, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"id":2.1}`, `{"id":1,"rating":null}`, `{"id":9007199254740992}`, `{"id":1,"rating":1e9999}`} {
		if _, err := p.Call(t.Context(), "lookup", json.RawMessage(raw)); !errors.Is(err, plugin.ErrInvalidInput) {
			t.Errorf("%s: %v", raw, err)
		}
	}
	if _, err := p.Call(t.Context(), "lookup", json.RawMessage(`{"id":9007199254740991}`)); !errors.Is(err, plugin.ErrInvalidOutput) {
		t.Fatalf("out-of-range output: %v", err)
	}
	for _, raw := range []string{`{"id":1}`, `{"id":1,"rating":2.25}`} {
		if b, err := p.Call(t.Context(), "lookup", json.RawMessage(raw)); err != nil || string(b) != strings.Replace(raw, "1", "2", 1) {
			t.Fatalf("%s => %s: %v", raw, b, err)
		}
	}
}

// This helper is a separate server process. Never write test log lines onto
// the protocol stream. Its additional tool must not become a host action.
func TestPluginServerProcess(t *testing.T) {
	if os.Getenv("FOREST_TEST_PLUGIN_CHILD") != "1" {
		return
	}
	srv := mcp.NewServer("trails", "1", nil)
	mcp.AddTool(srv, tool, "Check a trail", func(ctx context.Context, in input) (map[string]bool, error) {
		if in.Name == "unexpected" {
			return map[string]bool{"extra": true}, nil
		}
		return map[string]bool{"open": in.Name == "cedar"}, nil
	})
	mcp.AddTool(srv, "unreviewed", "Another tool", lookup)
	if err := srv.ServeStdio(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestMCPProcessWithReviewedContract(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	client, err := mcp.Connect(ctx, mcp.ServerConfig{
		Name: "trails", Command: binary, Args: []string{"-test.run=^TestPluginServerProcess$"},
		Env: map[string]string{"FOREST_TEST_PLUGIN_CHILD": "1"}, Timeout: 15 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	p := newPlugin(t, trails(), plugin.Options{})
	if err := p.BindMCP(client); err != nil {
		t.Fatal(err)
	}
	if err := p.BindMCP(client); err == nil {
		t.Fatal("replaced existing handlers")
	}
	reg := tools.NewRegistry()
	if err := p.RegisterAI(reg); err != nil || len(reg.List()) != 1 {
		t.Fatalf("unexpected tools: %+v, %v", reg.List(), err)
	}
	if out, err := reg.Execute(ctx, tool, args); err != nil || out != `{"open":true}` {
		t.Fatalf("child returned %s, %v", out, err)
	}
	if _, err := p.Call(ctx, "lookup", json.RawMessage(`{"name":"unexpected"}`)); !errors.Is(err, plugin.ErrInvalidOutput) {
		t.Fatalf("accepted upstream drift: %v", err)
	}
	if _, err := p.Call(ctx, "unreviewed", json.RawMessage(args)); err == nil {
		t.Fatal("imported unreviewed action")
	}
}
