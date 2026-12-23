// Package foresttools exposes the Forest platform (agents, AI, workflows,
// queues, connectors, workspace) as tools that MCP clients such as Claude,
// ChatGPT/OpenAI, Cursor or Codex can call. Every tool is a thin call to the
// Forest REST API, so the same tools work against a local server, a remote
// deployment or in-process (see InProcess).
package foresttools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"

	"github.com/nuulabhq/goforest/mcp/toolhub"
)

// Config points the tools at a Forest server.
type Config struct {
	// BaseURL of the Forest server, e.g. "http://localhost:8080".
	BaseURL string
	// APIKey is sent as "Authorization: Bearer <key>" when set.
	APIKey string
	// HTTPClient overrides the client (see InProcess).
	HTTPClient *http.Client
	// Name is the hub namespace. Default "forest".
	Name string
	// ReadOnly hides tools that change state.
	ReadOnly bool
}

// InProcess returns an HTTP client that serves requests with h directly, with
// no network hop. Use it when mounting the MCP endpoint inside the Forest server.
func InProcess(h http.Handler) *http.Client {
	return &http.Client{Transport: handlerTransport{h}}
}

type handlerTransport struct{ h http.Handler }

// RoundTrip turns the outgoing client request into an incoming server request
// (non-nil body, RequestURI, RemoteAddr) and records the handler's response.
func (t handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	in := r.Clone(r.Context())
	if in.Body == nil {
		in.Body = http.NoBody
	}
	in.RequestURI = r.URL.RequestURI()
	in.RemoteAddr = "127.0.0.1:0"
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, in)
	return rec.Result(), nil
}

// New returns a toolhub provider for the Forest REST API.
func New(cfg Config) toolhub.Provider {
	if cfg.Name == "" {
		cfg.Name = "forest"
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = http.DefaultClient
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = "http://localhost:8080"
	}
	defs := make(map[string]def, len(catalog))
	for _, d := range catalog {
		if cfg.ReadOnly && !d.readOnly {
			continue
		}
		defs[d.name] = d
	}
	return &provider{cfg: cfg, defs: defs}
}

type def struct {
	name        string
	description string
	method      string
	path        string   // "{field}" placeholders are filled from args
	query       []string // args sent as query parameters
	body        bool     // send remaining args as the JSON body
	bodyField   string   // send only this arg as the body (e.g. job data)
	schema      string
	readOnly    bool
	destructive bool
}

type provider struct {
	cfg  Config
	defs map[string]def
}

func (p *provider) Name() string { return p.cfg.Name }

func (p *provider) Tools(context.Context) ([]toolhub.ProviderTool, error) {
	out := make([]toolhub.ProviderTool, 0, len(p.defs))
	for _, d := range p.defs {
		out = append(out, toolhub.ProviderTool{
			Name:        d.name,
			Description: d.description,
			InputSchema: json.RawMessage(d.schema),
			ReadOnly:    d.readOnly,
			Destructive: d.destructive,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (p *provider) Call(ctx context.Context, tool string, raw json.RawMessage) (json.RawMessage, error) {
	d, ok := p.defs[tool]
	if !ok {
		return nil, fmt.Errorf("%w: %s.%s", toolhub.ErrToolNotFound, p.cfg.Name, tool)
	}
	args := map[string]any{}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, fmt.Errorf("forest.%s: arguments must be a JSON object: %w", tool, err)
		}
	}

	path := d.path
	for {
		start := strings.IndexByte(path, '{')
		if start < 0 {
			break
		}
		end := strings.IndexByte(path[start:], '}') + start
		field := path[start+1 : end]
		v, ok := args[field]
		if !ok || fmt.Sprint(v) == "" {
			return nil, fmt.Errorf("forest.%s: %q is required", tool, field)
		}
		path = path[:start] + url.PathEscape(fmt.Sprint(v)) + path[end+1:]
		delete(args, field)
	}
	q := url.Values{}
	for _, field := range d.query {
		if v, ok := args[field]; ok && v != nil && fmt.Sprint(v) != "" {
			q.Set(field, fmt.Sprint(v))
		}
		delete(args, field)
	}
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}

	var body io.Reader
	switch {
	case d.bodyField != "":
		v := args[d.bodyField]
		if v == nil {
			v = map[string]any{}
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	case d.body:
		b, err := json.Marshal(args)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, d.method, strings.TrimRight(p.cfg.BaseURL, "/")+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if p.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}
	resp, err := p.cfg.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("forest.%s: %w", tool, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		var e struct {
			Error string `json:"error"`
		}
		msg := strings.TrimSpace(string(data))
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return nil, fmt.Errorf("forest.%s: HTTP %d: %s", tool, resp.StatusCode, msg)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return json.RawMessage(`{"ok":true}`), nil
	}
	return toolhub.TextToJSON(string(data)), nil
}

// Names lists every tool name in the catalog (for docs and tests).
func Names() []string {
	out := make([]string, len(catalog))
	for i, d := range catalog {
		out[i] = d.name
	}
	return out
}

const (
	noArgs = `{"type":"object","properties":{}}`
	idArg  = `{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`
)

var catalog = []def{
	// ── Health & agents
	{name: "health", description: "Check that the Forest server is up.", method: "GET", path: "/health", schema: noArgs, readOnly: true},
	{name: "agents_list", description: "List server-managed agents and their status.", method: "GET", path: "/api/agents", schema: noArgs, readOnly: true},
	{name: "agent_create", description: "Create a server-managed agent (uses the server's model and tools).", method: "POST", path: "/api/agents", body: true,
		schema: `{"type":"object","properties":{"id":{"type":"string","description":"agent id; generated when omitted"},"max_iterations":{"type":"integer"}}}`},
	{name: "agent_run", description: "Run a task on an agent and wait for its final answer.", method: "POST", path: "/api/agents/{id}/run", body: true,
		schema: `{"type":"object","properties":{"id":{"type":"string","description":"agent id"},"task":{"type":"string"},"timeout":{"type":"integer","description":"seconds"}},"required":["id","task"]}`},
	{name: "agent_status", description: "Get an agent's status.", method: "GET", path: "/api/agents/{id}", schema: idArg, readOnly: true},
	{name: "agent_stop", description: "Stop an agent's running task.", method: "POST", path: "/api/agents/{id}/stop", schema: idArg},

	// ── AI
	{name: "ai_generate", description: "Generate text with any configured model (provider/model spec, e.g. openai/gpt-4o-mini), optionally with routing fallbacks.", method: "POST", path: "/api/ai/generate", body: true,
		schema: `{"type":"object","properties":{"model":{"type":"string"},"system":{"type":"string"},"prompt":{"type":"string"},"max_steps":{"type":"integer"},"gateway":{"type":"object","description":"routing: order, only, sort, fallbacks"}},"required":["prompt"]}`, readOnly: true},
	{name: "ai_embed", description: "Embed one text (value) or many (values).", method: "POST", path: "/api/ai/embed", body: true,
		schema: `{"type":"object","properties":{"value":{"type":"string"},"values":{"type":"array","items":{"type":"string"}}}}`, readOnly: true},
	{name: "gateway_providers", description: "List AI gateway providers with health, latency, cost and cooldown state.", method: "GET", path: "/api/gateway/providers", schema: noArgs, readOnly: true},

	// ── Workflows
	{name: "workflows_list", description: "List workflow runs.", method: "GET", path: "/api/workflows", schema: noArgs, readOnly: true},
	{name: "workflow_start", description: "Start a registered workflow by name with an input object.", method: "POST", path: "/api/workflows/{name}/start", body: true,
		schema: `{"type":"object","properties":{"name":{"type":"string","description":"registered workflow name"},"input":{"type":"object"}},"required":["name"]}`},
	{name: "workflow_status", description: "Get a workflow run's status, current step and results.", method: "GET", path: "/api/workflows/{id}", schema: idArg, readOnly: true},
	{name: "workflow_signal", description: "Send a named signal (with data) to a waiting workflow run.", method: "POST", path: "/api/workflows/{id}/signal", body: true,
		schema: `{"type":"object","properties":{"id":{"type":"string","description":"run id"},"signal":{"type":"string"},"data":{}},"required":["id","signal"]}`},
	{name: "workflow_resume_hook", description: "Resume a durable workflow paused on a hook, using its token.", method: "POST", path: "/api/workflows/hooks/{token}", bodyField: "payload",
		schema: `{"type":"object","properties":{"token":{"type":"string"},"payload":{"type":"object"}},"required":["token"]}`},

	// ── Queue
	{name: "queue_stats", description: "Queue statistics: pending, running, completed, failed, DLQ size.", method: "GET", path: "/api/queue/stats", schema: noArgs, readOnly: true},
	{name: "queue_enqueue", description: "Enqueue a background job.", method: "POST", path: "/api/queue/enqueue", body: true,
		schema: `{"type":"object","properties":{"name":{"type":"string","description":"job type"},"data":{"type":"object"},"priority":{"type":"integer"},"delay_ms":{"type":"integer"}},"required":["name"]}`},
	{name: "jobs_list", description: "List jobs, optionally filtered by status (pending, running, completed, failed).", method: "GET", path: "/api/jobs", query: []string{"status"},
		schema: `{"type":"object","properties":{"status":{"type":"string"}}}`, readOnly: true},
	{name: "job_get", description: "Get one job by id.", method: "GET", path: "/api/jobs/{id}", schema: idArg, readOnly: true},
	{name: "job_retry", description: "Retry a failed job.", method: "POST", path: "/api/jobs/{id}/retry", schema: idArg},
	{name: "dlq_list", description: "List dead-lettered jobs.", method: "GET", path: "/api/dlq", schema: noArgs, readOnly: true},
	{name: "dlq_retry", description: "Move a dead-lettered job back to the queue.", method: "POST", path: "/api/dlq/{id}/retry", schema: idArg},
	{name: "events_list", description: "Recent job events, optionally for one job.", method: "GET", path: "/api/events", query: []string{"job_id", "limit"},
		schema: `{"type":"object","properties":{"job_id":{"type":"string"},"limit":{"type":"integer"}}}`, readOnly: true},

	// ── Connect
	{name: "connect_discover", description: "Search the connector catalog (github, slack, linear, notion, stripe, ...).", method: "GET", path: "/api/connect/discover", query: []string{"q"},
		schema: `{"type":"object","properties":{"q":{"type":"string"}}}`, readOnly: true},
	{name: "connectors_list", description: "List configured connectors.", method: "GET", path: "/api/connect/connectors", schema: noArgs, readOnly: true},

	// ── Workspace
	{name: "workspace_run", description: "Run one turn of the workspace assistant (keeps session history and memory).", method: "POST", path: "/api/workspace/run", body: true,
		schema: `{"type":"object","properties":{"message":{"type":"string"},"session_id":{"type":"string"},"principal":{"type":"string"}},"required":["message"]}`},
	{name: "workspace_memory_recall", description: "Recall long-term memory entries.", method: "GET", path: "/api/workspace/memory", query: []string{"slot", "principal", "query"},
		schema: `{"type":"object","properties":{"slot":{"type":"string"},"principal":{"type":"string"},"query":{"type":"string"}}}`, readOnly: true},
	{name: "workspace_memory_save", description: "Save a long-term memory entry.", method: "POST", path: "/api/workspace/memory", body: true,
		schema: `{"type":"object","properties":{"slot":{"type":"string"},"principal":{"type":"string"},"key":{"type":"string"},"value":{"type":"string"}},"required":["key","value"]}`},
}
