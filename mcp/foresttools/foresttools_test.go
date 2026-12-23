package foresttools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp/toolhub"
)

type captured struct {
	method, path, query, auth string
	body                      map[string]any
}

func fakeAPI(t *testing.T, last *captured) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*last = captured{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, auth: r.Header.Get("Authorization")}
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			_ = json.Unmarshal(b, &last.body)
		}
		if r.URL.Path == "/api/jobs/missing" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"job not found"}`))
			return
		}
		if r.URL.Path == "/api/jobs/x/retry" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"path":"` + r.URL.Path + `"}`))
	})
}

func TestRequestMapping(t *testing.T) {
	var last captured
	p := New(Config{BaseURL: "http://forest.test", APIKey: "k", HTTPClient: InProcess(fakeAPI(t, &last))})
	ctx := context.Background()

	cases := []struct {
		tool, args          string
		method, path, query string
		wantBody            map[string]any
	}{
		{"agent_run", `{"id":"bot 1","task":"hi","timeout":5}`, "POST", "/api/agents/bot 1/run", "", map[string]any{"task": "hi", "timeout": float64(5)}},
		{"jobs_list", `{"status":"failed"}`, "GET", "/api/jobs", "status=failed", nil},
		{"events_list", `{"job_id":"j1","limit":10}`, "GET", "/api/events", "job_id=j1&limit=10", nil},
		{"workflow_resume_hook", `{"token":"tok","payload":{"approved":true}}`, "POST", "/api/workflows/hooks/tok", "", map[string]any{"approved": true}},
		{"workflow_resume_hook", `{"token":"tok"}`, "POST", "/api/workflows/hooks/tok", "", map[string]any{}},
		{"queue_enqueue", `{"name":"email","data":{"to":"a"},"delay_ms":500}`, "POST", "/api/queue/enqueue", "", map[string]any{"name": "email", "data": map[string]any{"to": "a"}, "delay_ms": float64(500)}},
	}
	for _, c := range cases {
		last = captured{}
		if _, err := p.Call(ctx, c.tool, json.RawMessage(c.args)); err != nil {
			t.Fatalf("%s: %v", c.tool, err)
		}
		if last.method != c.method || last.path != c.path || last.query != c.query || last.auth != "Bearer k" {
			t.Errorf("%s: got %s %s?%s auth=%q", c.tool, last.method, last.path, last.query, last.auth)
		}
		if c.wantBody != nil {
			got, _ := json.Marshal(last.body)
			want, _ := json.Marshal(c.wantBody)
			if string(got) != string(want) {
				t.Errorf("%s body = %s, want %s", c.tool, got, want)
			}
		}
	}
}

func TestErrorsAndEmptyBodies(t *testing.T) {
	var last captured
	p := New(Config{HTTPClient: InProcess(fakeAPI(t, &last))})
	_, err := p.Call(context.Background(), "job_get", json.RawMessage(`{"id":"missing"}`))
	if err == nil || !strings.Contains(err.Error(), "HTTP 404: job not found") {
		t.Fatalf("error mapping: %v", err)
	}
	if _, err := p.Call(context.Background(), "job_get", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), `"id" is required`) {
		t.Fatalf("missing path param: %v", err)
	}
	out, err := p.Call(context.Background(), "job_retry", json.RawMessage(`{"id":"x"}`))
	if err != nil || string(out) != `{"ok":true}` {
		t.Fatalf("empty 204 body = %s, %v", out, err)
	}
}

func TestReadOnlyHidesMutations(t *testing.T) {
	p := New(Config{ReadOnly: true})
	list, _ := p.Tools(context.Background())
	for _, tl := range list {
		if !tl.ReadOnly {
			t.Errorf("read-only provider exposed %s", tl.Name)
		}
	}
	if _, err := p.Call(context.Background(), "queue_enqueue", nil); err == nil {
		t.Fatal("mutating tool must be unavailable in read-only mode")
	}
}

func TestSchemasAreValidObjects(t *testing.T) {
	list, _ := New(Config{}).Tools(context.Background())
	if len(list) != len(Names()) {
		t.Fatalf("tools = %d, names = %d", len(list), len(Names()))
	}
	for _, tl := range list {
		var s map[string]any
		if err := json.Unmarshal(tl.InputSchema, &s); err != nil || s["type"] != "object" {
			t.Errorf("%s: invalid schema %s", tl.Name, tl.InputSchema)
		}
	}
	var _ toolhub.Provider = New(Config{})
}
