package customtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp/codemode"
	"github.com/nuulabhq/goforest/mcp/toolhub"
)

func echoServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var decoded any
		_ = json.Unmarshal(body, &decoded)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/error") {
			w.WriteHeader(http.StatusTeapot)
			_, _ = w.Write([]byte(`{"error":"no coffee"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"method": r.Method, "path": r.URL.Path, "query": r.URL.Query(),
			"auth": r.Header.Get("Authorization"), "body": decoded,
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestHTTPToolTemplatesAndInferredSchema(t *testing.T) {
	srv := echoServer(t)
	t.Setenv("CRM_TOKEN", "s3cret")
	store := NewMemoryStore()
	p := NewProvider(store, Options{HTTPClient: srv.Client(), AllowedEnv: []string{"CRM_TOKEN"}})

	d, err := store.Create(Definition{
		Name: "update_customer", Description: "Update a customer", Kind: KindHTTP,
		HTTP: &HTTPSpec{
			Method:  "patch",
			URL:     srv.URL + "/customers/{{id}}",
			Query:   map[string]string{"notify": "{{notify}}"},
			Headers: map[string]string{"Authorization": "Bearer {{env.CRM_TOKEN}}"},
			Body:    json.RawMessage(`{"tier":"{{tier}}","limits":"{{limits}}","note":"set by {{actor.name}}"}`),
			Select:  []string{"method", "path", "query.notify.0", "auth", "body"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.HTTP.Method != "PATCH" || d.ReadOnly {
		t.Fatalf("normalize: %+v", d.HTTP)
	}
	var schema map[string]any
	_ = json.Unmarshal(d.InputSchema, &schema)
	if got := schema["required"]; len(got.([]any)) != 5 { // actor, id, limits, notify, tier
		t.Fatalf("inferred required = %v", got)
	}

	out, err := p.Call(context.Background(), "update_customer", json.RawMessage(
		`{"id":"a b","notify":true,"tier":"gold","limits":{"seats":5},"actor":{"name":"Ada"}}`))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	_ = json.Unmarshal(out, &got)
	if got["method"] != "PATCH" || got["path"] != "/customers/a b" || got["query.notify.0"] != "true" || got["auth"] != "Bearer s3cret" {
		t.Fatalf("request mapping wrong: %s", out)
	}
	body := got["body"].(map[string]any)
	if body["tier"] != "gold" || body["note"] != "set by Ada" {
		t.Fatalf("body = %v", body)
	}
	if limits, ok := body["limits"].(map[string]any); !ok || limits["seats"] != float64(5) {
		t.Fatalf("exact placeholder should keep JSON type, got %#v", body["limits"])
	}
}

func TestHTTPToolGuardrails(t *testing.T) {
	srv := echoServer(t)
	store := NewMemoryStore()
	_, _ = store.Create(Definition{Name: "leak", Description: "x", Kind: KindHTTP,
		HTTP: &HTTPSpec{URL: srv.URL + "/x", Headers: map[string]string{"X": "{{env.HOME}}"}}})
	_, _ = store.Create(Definition{Name: "local", Description: "x", Kind: KindHTTP, HTTP: &HTTPSpec{URL: srv.URL + "/x"}})
	_, _ = store.Create(Definition{Name: "teapot", Description: "x", Kind: KindHTTP, HTTP: &HTTPSpec{URL: srv.URL + "/error"}})

	withClient := NewProvider(store, Options{HTTPClient: srv.Client()})
	if _, err := withClient.Call(context.Background(), "leak", nil); err == nil || !strings.Contains(err.Error(), "allow-list") {
		t.Fatalf("env not on allow-list must be refused: %v", err)
	}
	if _, err := withClient.Call(context.Background(), "teapot", nil); err == nil || !strings.Contains(err.Error(), "418") {
		t.Fatalf("HTTP errors must surface: %v", err)
	}

	// Default transport refuses loopback (the test server) to prevent SSRF.
	guarded := NewProvider(store, Options{})
	if _, err := guarded.Call(context.Background(), "local", nil); err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Fatalf("loopback must be refused by default: %v", err)
	}
	open := NewProvider(store, Options{AllowPrivateNetwork: true})
	if _, err := open.Call(context.Background(), "local", nil); err != nil {
		t.Fatalf("AllowPrivateNetwork should permit loopback: %v", err)
	}
	hosts := NewProvider(store, Options{HTTPClient: srv.Client(), AllowedHosts: []string{"*.example.com"}})
	if _, err := hosts.Call(context.Background(), "local", nil); err == nil || !strings.Contains(err.Error(), "allow-list") {
		t.Fatalf("host allow-list must apply: %v", err)
	}
}

func TestScriptToolsComposeAndNestingIsBounded(t *testing.T) {
	store := NewMemoryStore()
	p := NewProvider(store, Options{MaxDepth: 3})
	h := toolhub.New()
	_ = h.Add(toolhub.FuncProvider("math", toolhub.Func{Name: "double", Description: "x2",
		Handler: func(_ context.Context, a json.RawMessage) (any, error) {
			var in struct{ N float64 }
			_ = json.Unmarshal(a, &in)
			return in.N * 2, nil
		}}))
	_ = h.Add(p)
	p.SetScriptRunner(codemode.New(h, codemode.Options{}))

	_, err := store.Create(Definition{Name: "quadruple", Description: "x4", Kind: KindScript,
		Script: &ScriptSpec{Code: `const d = await tools.math.double({ n: args.n }); return await tools.math.double({ n: d });`}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := h.Call(context.Background(), "custom.quadruple", json.RawMessage(`{"n":3}`))
	if err != nil || string(out) != "12" {
		t.Fatalf("script tool: %v %s", err, out)
	}

	_, _ = store.Create(Definition{Name: "recurse", Description: "calls itself", Kind: KindScript,
		Script: &ScriptSpec{Code: `return await tools.custom.recurse({})`}})
	if _, err := h.Call(context.Background(), "custom.recurse", nil); err == nil || !strings.Contains(err.Error(), "depth") {
		t.Fatalf("recursion must be bounded: %v", err)
	}
}

func TestValidation(t *testing.T) {
	bad := []Definition{
		{Name: "Bad Name", Description: "x", Kind: KindHTTP, HTTP: &HTTPSpec{URL: "https://a"}},
		{Name: "ok", Kind: KindHTTP, HTTP: &HTTPSpec{URL: "https://a"}},
		{Name: "ok", Description: "x", Kind: "shell"},
		{Name: "ok", Description: "x", Kind: KindHTTP},
		{Name: "ok", Description: "x", Kind: KindHTTP, HTTP: &HTTPSpec{URL: "file:///etc/passwd"}},
		{Name: "ok", Description: "x", Kind: KindHTTP, HTTP: &HTTPSpec{URL: "https://a", Method: "TRACE"}},
		{Name: "ok", Description: "x", Kind: KindScript, Script: &ScriptSpec{}},
		{Name: "ok", Description: "x", Kind: KindScript, Script: &ScriptSpec{Code: "1"}, InputSchema: json.RawMessage(`{"type":"array"}`)},
	}
	for i, d := range bad {
		if err := Normalize(&d); err == nil {
			t.Errorf("case %d should fail validation", i)
		}
	}
}

func TestStorePersistsAtomically(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "tools.json")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	changes := 0
	s.OnChange(func() { changes++ })
	def := Definition{Name: "ping", Description: "Ping", Kind: KindHTTP, HTTP: &HTTPSpec{URL: "https://example.com/ping"}}
	if _, err := s.Create(def); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(def); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate create: %v", err)
	}
	def.Description = "Ping v2"
	if _, err := s.Update("ping", def); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Get("ping")
	if err != nil || got.Description != "Ping v2" || got.CreatedAt.IsZero() || got.UpdatedAt.Before(got.CreatedAt) {
		t.Fatalf("reloaded = %+v, %v", got, err)
	}
	if err := reopened.Delete("ping"); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Delete("ping"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("double delete: %v", err)
	}
	if changes != 2 {
		t.Fatalf("OnChange fired %d times, want 2", changes)
	}
}

func TestManagementHandler(t *testing.T) {
	srv := echoServer(t)
	p := NewProvider(NewMemoryStore(), Options{HTTPClient: srv.Client()})
	api := httptest.NewServer(Handler(p))
	defer api.Close()

	do := func(method, path, body string) (int, map[string]any) {
		req, _ := http.NewRequest(method, api.URL+path, bytes.NewBufferString(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	def := `{"name":"status","description":"Service status","kind":"http","http":{"url":"` + srv.URL + `/status"}}`
	if code, _ := do("POST", "/definitions", def); code != 201 {
		t.Fatalf("create = %d", code)
	}
	if code, _ := do("POST", "/definitions", def); code != 409 {
		t.Fatalf("duplicate = %d", code)
	}
	if code, out := do("POST", "/definitions", `{"name":"x","unknown_field":1}`); code != 400 {
		t.Fatalf("unknown fields must be rejected: %d %v", code, out)
	}
	if code, out := do("GET", "/definitions", ""); code != 200 || len(out["tools"].([]any)) != 1 {
		t.Fatalf("list = %d %v", code, out)
	}
	if code, out := do("POST", "/definitions/status/test", `{}`); code != 200 || out["output"].(map[string]any)["path"] != "/status" {
		t.Fatalf("test = %d %v", code, out)
	}
	if code, _ := do("DELETE", "/definitions/status", ""); code != 200 {
		t.Fatalf("delete = %d", code)
	}
	if code, _ := do("GET", "/definitions/status", ""); code != 404 {
		t.Fatalf("get deleted = %d", code)
	}
}

func TestHTTPRefusesScriptToolsWithoutRuntime(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "tools.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(NewProvider(store, Options{}))
	body := `{"name":"double","kind":"script","description":"x","script":{"code":"return args.n*2"}}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/definitions", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "code mode is off") {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	if len(store.List()) != 0 {
		t.Fatal("script tool was saved")
	}
}
