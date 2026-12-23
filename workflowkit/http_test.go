package workflowkit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

type apiClient struct {
	t    *testing.T
	base string
	auth string
}

func (c apiClient) do(method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, r)
	if c.auth != "" {
		req.Header.Set("Authorization", "Bearer "+c.auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestHTTPTenantTokens(t *testing.T) {
	k := testKit(t, Config{})
	srv := httptest.NewServer(k.Handler())
	defer srv.Close()
	admin := apiClient{t: t, base: srv.URL + "/api/workflow-kit"}

	status, tok := admin.do("POST", "/tokens", map[string]any{"tenant_id": "acme", "ttl_seconds": 600})
	if status != 201 || !strings.HasPrefix(tok["token"].(string), TokenPrefix) {
		t.Fatalf("mint: %d %v", status, tok)
	}
	acme := apiClient{t: t, base: srv.URL + "/api/workflow-kit", auth: tok["token"].(string)}
	_, tok2 := admin.do("POST", "/tokens", map[string]any{"tenant_id": "globex"})
	globex := apiClient{t: t, base: srv.URL + "/api/workflow-kit", auth: tok2["token"].(string)}
	_, tok3 := admin.do("POST", "/tokens", map[string]any{"tenant_id": "acme", "scopes": []string{"read"}})
	reader := apiClient{t: t, base: srv.URL + "/api/workflow-kit", auth: tok3["token"].(string)}

	// The tenant creates a workflow; tenant_id comes from the token.
	def := branchDef()
	def.Enabled = true
	status, created := acme.do("POST", "/workflows", def)
	if status != 201 {
		t.Fatalf("create: %d %v", status, created)
	}
	wf := created["workflow"].(map[string]any)
	id := wf["id"].(string)
	if wf["tenant_id"] != "acme" {
		t.Fatalf("tenant = %v", wf["tenant_id"])
	}

	// Another tenant can't see or touch it.
	if s, _ := globex.do("GET", "/workflows/"+id, nil); s != 404 {
		t.Fatalf("globex get: %d", s)
	}
	if s, body := globex.do("GET", "/workflows", nil); s != 200 || len(body["workflows"].([]any)) != 0 {
		t.Fatalf("globex list: %d %v", s, body)
	}
	if s, _ := globex.do("GET", "/workflows?tenant_id=acme", nil); s != 403 {
		t.Fatalf("globex naming acme: %d", s)
	}
	if s, _ := globex.do("DELETE", "/workflows/"+id, nil); s != 404 {
		t.Fatalf("globex delete: %d", s)
	}
	// Read-only tokens can read but not write or run.
	if s, _ := reader.do("GET", "/workflows/"+id, nil); s != 200 {
		t.Fatalf("reader get: %d", s)
	}
	if s, _ := reader.do("POST", "/workflows/"+id+"/disable", nil); s != 403 {
		t.Fatalf("reader disable: %d", s)
	}
	if s, _ := reader.do("POST", "/events", map[string]any{"name": "user.signup"}); s != 403 {
		t.Fatalf("reader event: %d", s)
	}
	// Tenant tokens can't mint tokens or manage remotes.
	if s, _ := acme.do("POST", "/tokens", map[string]any{"tenant_id": "acme"}); s != 403 {
		t.Fatalf("tenant minting: %d", s)
	}
	if s, _ := acme.do("GET", "/remotes", nil); s != 403 {
		t.Fatalf("tenant remotes: %d", s)
	}
	if s, _ := acme.do("GET", "/tenants", nil); s != 403 {
		t.Fatalf("tenant tenants: %d", s)
	}
	// Forged and expired tokens are rejected.
	forged := apiClient{t: t, base: acme.base, auth: acme.auth[:len(acme.auth)-2] + "xx"}
	if s, _ := forged.do("GET", "/workflows", nil); s != 401 {
		t.Fatalf("forged: %d", s)
	}
	old := &tokenSigner{secret: k.cfg.TokenSecret, now: func() time.Time { return time.Now().Add(-2 * time.Hour) }}
	expired, _ := old.mint(TokenRequest{TenantID: "acme", TTLSeconds: 60})
	if s, _ := (apiClient{t: t, base: acme.base, auth: expired.Token}).do("GET", "/workflows", nil); s != 401 {
		t.Fatalf("expired: %d", s)
	}

	// Validate endpoint returns issues and variables.
	status, v := acme.do("POST", "/workflows/validate", def)
	if status != 200 || v["valid"] != true || v["variables"].(map[string]any)["final"] == nil {
		t.Fatalf("validate: %d %v", status, v)
	}

	// Live updates over SSE, scoped to the tenant.
	req, _ := http.NewRequest("GET", srv.URL+"/api/workflow-kit/stream?workflow_id="+id, nil)
	req.Header.Set("Authorization", "Bearer "+acme.auth)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := bufio.NewScanner(resp.Body)
	readFrame := func() map[string]any {
		for lines.Scan() {
			if l := lines.Text(); strings.HasPrefix(l, "data: ") {
				var m map[string]any
				_ = json.Unmarshal([]byte(l[6:]), &m)
				return m
			}
		}
		t.Fatal("stream ended")
		return nil
	}
	if f := readFrame(); f["type"] != "ready" {
		t.Fatalf("first frame %v", f)
	}

	status, ev := acme.do("POST", "/events", map[string]any{"name": "user.signup", "data": map[string]any{"email": "a@b.co", "plan": "free"}})
	if status != 202 || len(ev["runs"].([]any)) != 1 {
		t.Fatalf("event: %d %v", status, ev)
	}
	runID := ev["runs"].([]any)[0].(string)
	sawNode, sawDone := false, false
	for !sawDone {
		f := readFrame()
		if f["run_id"] != runID {
			continue
		}
		if f["type"] == "node.updated" {
			sawNode = true
		}
		if run, ok := f["run"].(map[string]any); ok && run["status"] == RunCompleted {
			sawDone = true
		}
	}
	if !sawNode {
		t.Fatal("no node updates streamed")
	}
	if s, _ := globex.do("GET", "/runs/"+runID, nil); s != 404 {
		t.Fatalf("globex run: %d", s)
	}
	status, runs := acme.do("GET", "/runs?workflow_id="+id, nil)
	if status != 200 || len(runs["runs"].([]any)) != 1 {
		t.Fatalf("runs: %d %v", status, runs)
	}
	status, one := acme.do("GET", "/runs/"+runID, nil)
	if status != 200 || one["run"].(map[string]any)["workflow"] == nil {
		t.Fatalf("run: %d %v", status, one)
	}
	// Admin sees everything and needs tenant_id to create.
	if s, body := admin.do("GET", "/workflows", nil); s != 200 || len(body["workflows"].([]any)) != 1 {
		t.Fatalf("admin list: %d %v", s, body)
	}
	if s, _ := admin.do("POST", "/workflows", map[string]any{"name": "x"}); s != 400 {
		t.Fatalf("admin create without tenant: %d", s)
	}
	if s, _ := admin.do("POST", "/workflows?tenant_id=../etc", map[string]any{"name": "x"}); s != 400 {
		t.Fatalf("bad tenant id accepted: %d", s)
	}
	// Live workflow can't be saved with errors: 422 with issues by node.
	wf["nodes"].([]any)[0].(map[string]any)["action"] = "nope"
	s, body := acme.do("PUT", "/workflows/"+id, wf)
	if s != 422 || len(body["issues"].([]any)) == 0 {
		t.Fatalf("invalid live update: %d %v", s, body)
	}
}

func TestRemoteActions(t *testing.T) {
	secret := "s3cret-s3cret-s3cret"
	remote := httptest.NewServer(RemoteHandler(secret,
		Action{Kind: "crm.lookup", Name: "Look up contact", Category: "CRM",
			Input:  Schema{"type": "object", "required": []any{"email"}, "properties": map[string]any{"email": map[string]any{"type": "string"}}},
			Output: Schema{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}},
			Handler: func(ctx context.Context, c *Call) (any, error) {
				return map[string]any{"name": "Ada for " + c.Run.TenantID, "email": c.Input["email"]}, nil
			}},
	))
	defer remote.Close()
	k := testKit(t, Config{})
	if _, err := k.AddRemote(context.Background(), remote.URL, "too-short"); err == nil {
		t.Fatal("short secret accepted")
	}
	if _, err := k.AddRemote(context.Background(), remote.URL, "wrong-secret-wrong-secret"); err == nil {
		t.Fatal("wrong secret should fail the catalog sync")
	}
	ep, err := k.AddRemote(context.Background(), remote.URL, secret)
	if err != nil {
		t.Fatal(err)
	}
	if ep.Secret != "" || len(ep.Actions) != 1 {
		t.Fatalf("endpoint: %+v", ep)
	}
	a, ok := k.Registry().Get("crm.lookup")
	if !ok || a.Source != "remote:"+ep.ID {
		t.Fatalf("remote action not registered: %+v", a)
	}
	d := &Definition{Name: "Remote", Trigger: Trigger{Type: TriggerManual},
		Nodes: []Node{{ID: "look", Type: NodeAction, Action: "crm.lookup", Inputs: map[string]any{"email": "{{event.data.email}}"}}},
		Edges: []Edge{{From: TriggerSource, To: "look"}}}
	wf := create(t, k, "acme", d)
	run, _ := k.RunWorkflow(context.Background(), "acme", wf.ID, map[string]any{"email": "ada@x.io"})
	run = waitRun(t, k, run.ID)
	var out map[string]any
	_ = json.Unmarshal(run.Nodes["look"].Output, &out)
	if run.Status != RunCompleted || out["name"] != "Ada for acme" {
		t.Fatalf("remote run: %s %s %v", run.Status, run.Error, out)
	}
	if err := k.RemoveRemote(context.Background(), ep.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := k.Registry().Get("crm.lookup"); ok {
		t.Fatal("remote action kept after removal")
	}
}

// signatureVector is shared with sdk/workflow-kit's server tests, so the Go
// signer and the JavaScript verifier can't drift apart.
const signatureVector = "v1=33d9a140612e53b744d5c8f86c573dfb26163038442e59b4673c271921c969ac"

func TestRemoteSignatureChecks(t *testing.T) {
	if got := SignRequest("0123456789abcdef-secret", 1700000000, "dlv_test", []byte(`{"type":"catalog"}`)); got != signatureVector {
		t.Fatalf("signature vector changed: %s", got)
	}
	secret := "0123456789abcdef0123"
	h := RemoteHandler(secret)
	body := []byte(`{"type":"catalog"}`)
	send := func(ts int64, delivery, sig string) int {
		req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
		req.Header.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
		req.Header.Set(HeaderDelivery, delivery)
		req.Header.Set(HeaderSignature, sig)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	now := time.Now().Unix()
	if c := send(now, "d1", SignRequest(secret, now, "d1", body)); c != 200 {
		t.Fatalf("valid: %d", c)
	}
	if c := send(now, "d1", SignRequest(secret, now, "d1", body)); c != 401 {
		t.Fatalf("replayed delivery: %d", c)
	}
	if c := send(now, "d2", SignRequest("other-secret-xxxxxxx", now, "d2", body)); c != 401 {
		t.Fatalf("wrong secret: %d", c)
	}
	old := now - 600
	if c := send(old, "d3", SignRequest(secret, old, "d3", body)); c != 401 {
		t.Fatalf("stale timestamp: %d", c)
	}
	if c := send(now, "d4", SignRequest(secret, now, "d5", body)); c != 401 {
		t.Fatalf("delivery not covered by signature: %d", c)
	}
}
