package toolhub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/nuulabhq/goforest/trace"
)

// Runner executes code-mode scripts against the tool API. It's optional: the
// HTTP handler serves POST /run only when one is provided (see package codemode).
type Runner interface {
	Run(ctx context.Context, code string, opts RunOptions) (*RunResult, error)
}

// RunOptions configure one code-mode execution.
type RunOptions struct {
	TimeoutMs      int `json:"timeout_ms,omitempty"`
	MaxCalls       int `json:"max_calls,omitempty"`
	MaxOutputBytes int `json:"max_output_bytes,omitempty"`
}

// RunResult is the outcome of a code-mode script.
type RunResult struct {
	Result     json.RawMessage `json:"result,omitempty"`
	Logs       []string        `json:"logs,omitempty"`
	Calls      int             `json:"calls"`
	Truncated  bool            `json:"truncated,omitempty"`
	Error      string          `json:"error,omitempty"`
	DurationMs int64           `json:"duration_ms"`
}

// Handler serves the tool API over HTTP:
//
//	GET  /tools?q=&limit=     search (empty q lists all)
//	GET  /tools/{name}        describe one tool (full schema)
//	POST /tools/{name}/call   call one tool; body = arguments object
//	POST /tools/batch         run a BatchRequest
//	POST /tools/run           run a code-mode script (when runner != nil)
//
// Qualified tool names always contain a dot, so they never collide with
// "batch" or "run". Mount under a prefix with http.StripPrefix, e.g.
// http.StripPrefix("/api", toolhub.Handler(...)) serves /api/tools/...
func Handler(api API, runner Runner) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tools", func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		res, err := api.Search(r.Context(), r.URL.Query().Get("q"), limit)
		if err != nil && len(res) == 0 {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"tools": nonNil(res)})
	})
	mux.HandleFunc("GET /tools/{name}", func(w http.ResponseWriter, r *http.Request) {
		res, err := api.Describe(r.Context(), r.PathValue("name"))
		if err != nil || len(res) == 0 {
			writeErr(w, errOr(err, ErrToolNotFound))
			return
		}
		writeJSON(w, http.StatusOK, res[0])
	})
	mux.HandleFunc("POST /tools/{name}/call", func(w http.ResponseWriter, r *http.Request) {
		args, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			writeErr(w, err)
			return
		}
		if len(bytes.TrimSpace(args)) == 0 {
			args = []byte(`{}`)
		}
		if !json.Valid(args) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "body must be a JSON object of tool arguments"})
			return
		}
		out, err := api.Call(r.Context(), r.PathValue("name"), args)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]json.RawMessage{"output": out})
	})
	mux.HandleFunc("POST /tools/batch", func(w http.ResponseWriter, r *http.Request) {
		var req BatchRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid batch request: " + err.Error()})
			return
		}
		res, err := api.Batch(r.Context(), req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /tools/run", func(w http.ResponseWriter, r *http.Request) {
		if runner == nil {
			writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "code mode is not enabled on this server"})
			return
		}
		var req struct {
			Code string `json:"code"`
			RunOptions
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil || strings.TrimSpace(req.Code) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "body must be {\"code\": \"...\"}"})
			return
		}
		res, err := runner.Run(r.Context(), req.Code, req.RunOptions)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	switch {
	case isNotFound(err):
		status = http.StatusNotFound
	case errors.Is(err, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func errOr(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

/* ───────────────────────── remote client ───────────────────────── */

// Client talks to a remote tool API served by Handler. It implements API and Runner.
type Client struct {
	BaseURL    string            // the prefix Handler is mounted at, e.g. "http://localhost:8080/api"
	Headers    map[string]string // e.g. Authorization
	HTTPClient *http.Client
}

var (
	_ API    = (*Hub)(nil)
	_ API    = (*Client)(nil)
	_ Runner = (*Client)(nil)
)

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		if raw, ok := body.(json.RawMessage); ok {
			rdr = bytes.NewReader(raw)
		} else {
			b, err := json.Marshal(body)
			if err != nil {
				return err
			}
			rdr = bytes.NewReader(b)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
	trace.InjectHeader(ctx, req.Header) // the server's http span continues this trace
	hc := c.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			if resp.StatusCode == http.StatusNotFound {
				return fmt.Errorf("%w: %s", ErrToolNotFound, e.Error)
			}
			return fmt.Errorf("toolhub: %s (HTTP %d)", e.Error, resp.StatusCode)
		}
		return fmt.Errorf("toolhub: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// Search implements API.
func (c *Client) Search(ctx context.Context, query string, limit int) ([]ToolSummary, error) {
	q := url.Values{}
	if query != "" {
		q.Set("q", query)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var res struct {
		Tools []ToolSummary `json:"tools"`
	}
	path := "/tools"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	err := c.do(ctx, http.MethodGet, path, nil, &res)
	return res.Tools, err
}

// Describe implements API.
func (c *Client) Describe(ctx context.Context, names ...string) ([]ToolInfo, error) {
	out := make([]ToolInfo, 0, len(names))
	var errs []error
	for _, n := range names {
		var t ToolInfo
		if err := c.do(ctx, http.MethodGet, "/tools/"+url.PathEscape(n), nil, &t); err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, t)
	}
	return out, errors.Join(errs...)
}

// Call implements API.
func (c *Client) Call(ctx context.Context, name string, args json.RawMessage) (out json.RawMessage, err error) {
	ctx, span := startCallSpan(ctx, name, args, true)
	defer func() { endCallSpan(span, out, err) }()
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	var res struct {
		Output json.RawMessage `json:"output"`
	}
	err = c.do(ctx, http.MethodPost, "/tools/"+url.PathEscape(name)+"/call", args, &res)
	return res.Output, err
}

// Batch implements API.
func (c *Client) Batch(ctx context.Context, req BatchRequest) (out *BatchResult, err error) {
	ctx, span := startBatchSpan(ctx, req, true)
	defer func() { endBatchSpan(span, out, err) }()
	var res BatchResult
	if err := c.do(ctx, http.MethodPost, "/tools/batch", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// Run implements Runner.
func (c *Client) Run(ctx context.Context, code string, opts RunOptions) (*RunResult, error) {
	body := struct {
		Code string `json:"code"`
		RunOptions
	}{code, opts}
	var res RunResult
	if err := c.do(ctx, http.MethodPost, "/tools/run", body, &res); err != nil {
		return nil, err
	}
	return &res, nil
}
