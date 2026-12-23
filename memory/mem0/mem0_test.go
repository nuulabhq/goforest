package mem0_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nuulabhq/goforest/memory"
	"github.com/nuulabhq/goforest/memory/mem0"
)

var ctx = context.Background()

type rec struct {
	ID        string         `json:"id"`
	Memory    string         `json:"memory"`
	Hash      string         `json:"hash"`
	UserID    string         `json:"user_id,omitempty"`
	AgentID   string         `json:"agent_id,omitempty"`
	RunID     string         `json:"run_id,omitempty"`
	AppID     string         `json:"app_id,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
	CreatedAt string         `json:"created_at"`
	UpdatedAt *string        `json:"updated_at"`
	Score     *float64       `json:"score,omitempty"`
}

type hist struct {
	ID        string  `json:"id"`
	MemoryID  string  `json:"memory_id"`
	OldMemory *string `json:"old_memory"`
	NewMemory string  `json:"new_memory"`
	Event     string  `json:"event"`
	CreatedAt string  `json:"created_at"`
	UpdatedAt *string `json:"updated_at"`
	IsDeleted bool    `json:"is_deleted"`
}

// fakeMem0 mimics mem0's server/main.py (OSS) or the Platform API.
type fakeMem0 struct {
	t        *testing.T
	platform bool
	mu       sync.Mutex
	n        int
	mems     map[string]*rec
	history  map[string][]hist
	last     map[string]any // last JSON body
	lastPath string
}

func newFake(t *testing.T, platform bool) (*fakeMem0, *httptest.Server) {
	f := &fakeMem0{t: t, platform: platform, mems: map[string]*rec{}, history: map[string][]hist{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeMem0) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.platform {
		if r.Header.Get("Authorization") != "Token plat-key" {
			writeJSON(w, 401, map[string]any{"detail": "Invalid token"})
			return
		}
	} else if r.Header.Get("X-API-Key") != "m0sk_test" {
		writeJSON(w, 401, map[string]any{"detail": "Authentication required. Provide a Bearer token or X-API-Key header."})
		return
	}
	f.last = nil
	f.lastPath = r.Method + " " + r.URL.Path
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&f.last)
	}
	path := r.URL.Path
	if f.platform {
		f.servePlatform(w, r, path)
	} else {
		f.serveOSS(w, r, path)
	}
}

func (f *fakeMem0) add(body map[string]any, appID string) []map[string]any {
	var out []map[string]any
	meta, _ := body["metadata"].(map[string]any)
	for _, m := range body["messages"].([]any) {
		msg := m.(map[string]any)
		if msg["role"] == "system" {
			continue
		}
		f.n++
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", f.n)
		str := func(k string) string { s, _ := body[k].(string); return s }
		f.mems[id] = &rec{ID: id, Memory: msg["content"].(string), Hash: "h" + id, UserID: str("user_id"), AgentID: str("agent_id"), RunID: str("run_id"), AppID: appID, Metadata: meta, CreatedAt: "2026-07-26T10:29:36.630547-07:00"}
		f.history[id] = append(f.history[id], hist{ID: "h" + id, MemoryID: id, NewMemory: msg["content"].(string), Event: "ADD", CreatedAt: "2026-07-26T17:29:36.630547"})
		out = append(out, map[string]any{"id": id, "memory": msg["content"], "event": "ADD"})
	}
	return out
}

func (f *fakeMem0) match(m *rec, filters map[string]any) bool {
	for k, v := range filters {
		var got any
		switch k {
		case "user_id":
			got = m.UserID
		case "agent_id":
			got = m.AgentID
		case "run_id":
			got = m.RunID
		default:
			got = m.Metadata[k]
		}
		if fmt.Sprint(got) != fmt.Sprint(v) {
			return false
		}
	}
	return true
}

func (f *fakeMem0) search(query string, filters map[string]any) []rec {
	out := []rec{}
	for _, m := range f.mems {
		if !f.match(m, filters) || !strings.Contains(strings.ToLower(m.Memory), strings.ToLower(query)) {
			continue
		}
		c := *m
		s := 0.9
		c.Score = &s
		out = append(out, c)
	}
	return out
}

func (f *fakeMem0) serveOSS(w http.ResponseWriter, r *http.Request, path string) {
	q := r.URL.Query()
	id := strings.TrimPrefix(path, "/memories/")
	id = strings.TrimSuffix(id, "/history")
	switch {
	case r.Method == "POST" && path == "/memories":
		if f.last["user_id"] == nil && f.last["agent_id"] == nil && f.last["run_id"] == nil {
			writeJSON(w, 400, map[string]any{"detail": "At least one identifier (user_id, agent_id, run_id) is required."})
			return
		}
		writeJSON(w, 200, map[string]any{"results": f.add(f.last, "")})
	case r.Method == "POST" && path == "/search":
		if _, ok := f.last["limit"]; ok {
			f.t.Errorf("OSS search has no limit field (use top_k)")
		}
		filters, _ := f.last["filters"].(map[string]any)
		writeJSON(w, 200, map[string]any{"results": f.search(f.last["query"].(string), filters)})
	case r.Method == "GET" && path == "/memories":
		filters := map[string]any{}
		for _, k := range []string{"user_id", "agent_id", "run_id"} {
			if v := q.Get(k); v != "" {
				filters[k] = v
			}
		}
		out := []rec{}
		for _, m := range f.mems {
			if f.match(m, filters) {
				out = append(out, *m)
			}
		}
		top, _ := strconv.Atoi(q.Get("top_k"))
		if top > 0 && len(out) > top {
			out = out[:top]
		}
		writeJSON(w, 200, map[string]any{"results": out})
	case r.Method == "DELETE" && path == "/memories":
		if q.Get("user_id") == "" && q.Get("agent_id") == "" && q.Get("run_id") == "" {
			writeJSON(w, 400, map[string]any{"detail": "At least one identifier is required."})
			return
		}
		for k, m := range f.mems {
			if (q.Get("user_id") == "" || m.UserID == q.Get("user_id")) && (q.Get("agent_id") == "" || m.AgentID == q.Get("agent_id")) {
				delete(f.mems, k)
			}
		}
		writeJSON(w, 200, map[string]any{"message": "All relevant memories deleted"})
	case r.Method == "GET" && strings.HasSuffix(path, "/history"):
		writeJSON(w, 200, f.history[id])
	case r.Method == "GET":
		m, ok := f.mems[id]
		if !ok {
			writeJSON(w, 200, nil) // mem0 returns null for unknown ids
			return
		}
		writeJSON(w, 200, m)
	case r.Method == "PUT":
		m, ok := f.mems[id]
		if !ok {
			writeJSON(w, 404, map[string]any{"detail": "Memory not found"})
			return
		}
		if t, ok := f.last["text"].(string); ok {
			old := m.Memory
			m.Memory = t
			f.history[id] = append(f.history[id], hist{ID: "u" + id, MemoryID: id, OldMemory: &old, NewMemory: t, Event: "UPDATE", CreatedAt: "2026-07-27T10:00:00"})
		}
		if md, ok := f.last["metadata"].(map[string]any); ok {
			m.Metadata = md
		}
		writeJSON(w, 200, map[string]any{"message": "Memory updated successfully!"})
	case r.Method == "DELETE":
		if _, ok := f.mems[id]; !ok {
			writeJSON(w, 404, map[string]any{"detail": "Memory not found"})
			return
		}
		delete(f.mems, id)
		writeJSON(w, 200, map[string]any{"message": "Memory deleted successfully"})
	default:
		writeJSON(w, 404, map[string]any{"detail": "Not Found"})
	}
}

// flatten turns {"AND":[{"user_id":"x"},{"metadata":{...}}]} into plain filters.
func flatten(t *testing.T, filters map[string]any) (map[string]any, string) {
	out := map[string]any{}
	app := ""
	and, ok := filters["AND"].([]any)
	if !ok {
		t.Errorf("platform filters must use AND: %v", filters)
		return out, app
	}
	for _, c := range and {
		for k, v := range c.(map[string]any) {
			switch k {
			case "metadata":
				for mk, mv := range v.(map[string]any) {
					out[mk] = mv
				}
			case "app_id":
				app = v.(string)
			case "categories":
			default:
				out[k] = v
			}
		}
	}
	return out, app
}

func (f *fakeMem0) servePlatform(w http.ResponseWriter, r *http.Request, path string) {
	switch {
	case r.Method == "POST" && path == "/v3/memories/add/":
		app, _ := f.last["app_id"].(string)
		if infer, ok := f.last["infer"].(bool); ok && !infer {
			var res []map[string]any
			for _, x := range f.add(f.last, app) {
				res = append(res, map[string]any{"id": x["id"], "data": map[string]any{"memory": x["memory"]}, "event": "ADD"})
			}
			writeJSON(w, 200, map[string]any{"message": "ok", "results": res, "status": "SUCCEEDED"})
			return
		}
		f.add(f.last, app)
		writeJSON(w, 200, map[string]any{"event_id": "evt-1", "status": "PENDING"})
	case r.Method == "POST" && path == "/v3/memories/search/":
		if _, ok := f.last["user_id"]; ok {
			writeJSON(w, 400, map[string]any{"error": "400 Bad Request", "details": map[string]any{"message": "entity ids must be inside filters"}})
			return
		}
		filters, app := flatten(f.t, f.last["filters"].(map[string]any))
		hits := []rec{}
		for _, h := range f.search(f.last["query"].(string), filters) {
			if app == "" || h.AppID == app {
				hits = append(hits, h)
			}
		}
		writeJSON(w, 200, map[string]any{"results": hits})
	case r.Method == "POST" && path == "/v3/memories/":
		filters, _ := flatten(f.t, f.last["filters"].(map[string]any))
		out := []rec{}
		for _, m := range f.mems {
			if f.match(m, filters) {
				out = append(out, *m)
			}
		}
		writeJSON(w, 200, map[string]any{"count": len(out), "next": nil, "previous": nil, "results": out})
	case r.Method == "DELETE" && path == "/v1/memories/":
		for k, m := range f.mems {
			if m.UserID == r.URL.Query().Get("user_id") {
				delete(f.mems, k)
			}
		}
		writeJSON(w, 200, map[string]any{"message": "Delete in progress. This may take some time.", "event_id": "evt-2"})
	case strings.HasPrefix(path, "/v1/memories/") && strings.HasSuffix(path, "/history/"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/memories/"), "/history/")
		writeJSON(w, 200, f.history[id])
	case strings.HasPrefix(path, "/v1/memories/") && strings.HasSuffix(path, "/"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/memories/"), "/")
		m, ok := f.mems[id]
		if !ok {
			writeJSON(w, 404, map[string]any{"error": "Memory not found!"})
			return
		}
		switch r.Method {
		case "GET":
			writeJSON(w, 200, m)
		case "PUT":
			if t, ok := f.last["text"].(string); ok {
				m.Memory = t
			}
			upd := "2026-07-28T00:00:00Z"
			m.UpdatedAt = &upd
			writeJSON(w, 200, m)
		case "DELETE":
			delete(f.mems, id)
			writeJSON(w, 200, map[string]any{"message": "Memory deleted successfully!"})
		}
	default:
		writeJSON(w, 404, map[string]any{"detail": "Not Found"})
	}
}

func TestOSSServer(t *testing.T) {
	f, srv := newFake(t, false)
	c, err := mem0.New(mem0.Config{BaseURL: srv.URL + "/", APIKey: "m0sk_test"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Platform() {
		t.Fatal("self-hosted URL must not be treated as platform")
	}
	alice := memory.Scope{UserID: "alice", Namespace: "travel"}
	res, err := c.Add(ctx, memory.AddRequest{
		Messages:   []memory.Message{{Role: "system", Content: "ignored"}, {Role: "user", Content: "I prefer window seats"}},
		Scope:      alice,
		Metadata:   map[string]any{"src": "chat"},
		Categories: []string{"travel"},
		Infer:      memory.Bool(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 1 || res.Results[0].Event != memory.EventAdd || res.Results[0].Text != "I prefer window seats" {
		t.Fatalf("add: %+v", res)
	}
	if f.last["infer"] != false || f.last["user_id"] != "alice" {
		t.Fatalf("add body: %v", f.last)
	}
	meta := f.last["metadata"].(map[string]any)
	if meta["namespace"] != "travel" || meta["src"] != "chat" {
		t.Fatalf("namespace/categories must travel in metadata: %v", meta)
	}
	id := res.Results[0].ID
	_, _ = c.Add(ctx, memory.AddRequest{Text: "I prefer window seats too", Scope: memory.Scope{UserID: "bob"}})

	hits, err := c.Search(ctx, memory.SearchRequest{Query: "window", Scope: alice, Limit: 3, Categories: []string{"travel"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].ID != id || hits[0].Score != 0.9 || hits[0].Namespace != "travel" || hits[0].Categories[0] != "travel" || hits[0].Metadata["src"] != "chat" {
		t.Fatalf("search: %+v", hits)
	}
	if f.last["top_k"] != float64(3) || f.last["filters"].(map[string]any)["user_id"] != "alice" {
		t.Fatalf("search body: %v", f.last)
	}
	if _, err := c.Search(ctx, memory.SearchRequest{Query: "x", Scope: alice, AsOf: &hits[0].CreatedAt}); !errors.Is(err, memory.ErrInvalid) {
		t.Fatalf("as_of must be rejected: %v", err)
	}

	items, err := c.List(ctx, memory.ListRequest{Scope: memory.Scope{UserID: "alice"}})
	if err != nil || len(items) != 1 {
		t.Fatalf("list: %v %+v", err, items)
	}
	if items[0].CreatedAt.IsZero() || items[0].CreatedAt.Hour() != 17 {
		t.Fatalf("timestamp parsing: %v", items[0].CreatedAt)
	}

	it, err := c.Update(ctx, id, "Prefers aisle seats", nil)
	if err != nil || it.Text != "Prefers aisle seats" {
		t.Fatalf("update: %v %+v", err, it)
	}
	if f.lastPath != "GET /memories/"+id {
		t.Fatalf("OSS update replies with a message only; the client must re-read the memory (last call %s)", f.lastPath)
	}
	evs, err := c.History(ctx, id)
	if err != nil || len(evs) != 2 || evs[0].Type != memory.EventAdd || evs[1].Type != memory.EventUpdate || evs[1].OldText != "I prefer window seats" {
		t.Fatalf("history: %v %+v", err, evs)
	}

	if _, err := c.Get(ctx, "nope"); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("get null: %v", err)
	}
	if err := c.Delete(ctx, "nope"); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("delete missing: %v", err)
	}
	if err := c.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteAll(ctx, memory.Scope{UserID: "bob"}); err != nil {
		t.Fatal(err)
	}
	if f.lastPath != "DELETE /memories" {
		t.Fatalf("delete all path: %s", f.lastPath)
	}
	if len(f.mems) != 0 {
		t.Fatalf("left: %v", f.mems)
	}
	if _, err := c.Add(ctx, memory.AddRequest{Text: "x", Scope: memory.Scope{Namespace: "only"}}); !errors.Is(err, memory.ErrInvalid) {
		t.Fatalf("namespace-only add: %v", err)
	}

	bad, _ := mem0.New(mem0.Config{BaseURL: srv.URL, APIKey: "wrong"})
	_, err = bad.Get(ctx, id)
	var apiErr *mem0.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 401 || memory.StatusOf(err) != 401 || !strings.Contains(apiErr.Message, "X-API-Key") {
		t.Fatalf("auth error: %v", err)
	}
}

func TestPlatform(t *testing.T) {
	f, srv := newFake(t, true)
	if _, err := mem0.New(mem0.Config{}); err == nil {
		t.Fatal("platform without key must fail")
	}
	c, err := mem0.New(mem0.Config{BaseURL: srv.URL, APIKey: "plat-key", Platform: true})
	if err != nil {
		t.Fatal(err)
	}
	u := memory.Scope{UserID: "alice", Namespace: "app1"}
	res, err := c.Add(ctx, memory.AddRequest{Text: "Loves cricket", Scope: u, Instructions: "sports only"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "PENDING" || res.EventID != "evt-1" || len(res.Results) != 0 {
		t.Fatalf("async add: %+v", res)
	}
	if f.last["app_id"] != "app1" || f.last["custom_instructions"] != "sports only" {
		t.Fatalf("add body: %v", f.last)
	}
	res, err = c.Add(ctx, memory.AddRequest{Text: "Plays cricket on weekends", Scope: u, Infer: memory.Bool(false)})
	if err != nil || len(res.Results) != 1 || res.Results[0].Text != "Plays cricket on weekends" {
		t.Fatalf("sync add: %v %+v", err, res)
	}

	hits, err := c.Search(ctx, memory.SearchRequest{Query: "cricket", Scope: u, Filters: map[string]any{}})
	if err != nil || len(hits) != 2 {
		t.Fatalf("search: %v %+v", err, hits)
	}
	if f.lastPath != "POST /v3/memories/search/" || f.last["threshold"] != float64(0) {
		t.Fatalf("search request: %s %v", f.lastPath, f.last)
	}

	items, err := c.List(ctx, memory.ListRequest{Scope: memory.Scope{UserID: "alice"}, Limit: 10})
	if err != nil || len(items) != 2 {
		t.Fatalf("list: %v %+v", err, items)
	}
	if _, err := c.List(ctx, memory.ListRequest{}); !errors.Is(err, memory.ErrInvalid) {
		t.Fatalf("unscoped platform list: %v", err)
	}

	id := items[0].ID
	it, err := c.Update(ctx, id, "Loves test cricket", map[string]any{"k": "v"})
	if err != nil || it.Text != "Loves test cricket" || it.UpdatedAt.Month() != 7 {
		t.Fatalf("update: %v %+v", err, it)
	}
	if f.lastPath != "PUT /v1/memories/"+id+"/" {
		t.Fatalf("update path: %s", f.lastPath)
	}
	if _, err := c.History(ctx, id); err != nil {
		t.Fatal(err)
	}
	if f.lastPath != "GET /v1/memories/"+id+"/history/" {
		t.Fatalf("history path: %s", f.lastPath)
	}
	if _, err := c.Get(ctx, "missing"); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("get missing: %v", err)
	}
	if err := c.DeleteAll(ctx, memory.Scope{UserID: "alice"}); err != nil {
		t.Fatal(err)
	}
	if len(f.mems) != 0 {
		t.Fatal("delete all did not reach the server")
	}
}

// The Mem0 backend plugs into the generic REST handler.
func TestHandlerOverMem0(t *testing.T) {
	_, srv := newFake(t, false)
	c, _ := mem0.New(mem0.Config{BaseURL: srv.URL, APIKey: "m0sk_test"})
	h := httptest.NewServer(memory.Handler(c))
	defer h.Close()
	resp, err := http.Get(h.URL + "/memories/unknown")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}
