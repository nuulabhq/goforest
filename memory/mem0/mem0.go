// Package mem0 implements memory.Memory on top of Mem0
// (https://github.com/mem0ai/mem0): either a self-hosted Mem0 OSS REST server
// or the hosted Mem0 Platform API.
//
// Self-hosted server (the routes of mem0's server/main.py):
//
//	POST /memories, GET /memories, GET|PUT|DELETE /memories/{id},
//	GET /memories/{id}/history, POST /search, DELETE /memories
//	auth: "X-API-Key: <key>" (per-user m0sk_ key or ADMIN_API_KEY), or
//	"Authorization: Bearer <jwt>"
//
// Platform (https://api.mem0.ai):
//
//	POST /v3/memories/add/, POST /v3/memories/search/, POST /v3/memories/,
//	GET|PUT|DELETE /v1/memories/{id}/, GET /v1/memories/{id}/history/,
//	DELETE /v1/memories/
//	auth: "Authorization: Token <key>"
//
// Differences from the native engine: Mem0 has no point-in-time queries
// (SearchRequest.AsOf / ListRequest.AsOf return ErrInvalid), IncludeInvalid
// maps to Mem0's show_expired, and inferred adds on the Platform are
// asynchronous (AddResult.Status "PENDING" with an EventID). Scope.Namespace
// maps to app_id on the Platform and to a "namespace" metadata key on a
// self-hosted server; Categories are sent as a "categories" metadata key on a
// self-hosted server.
package mem0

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
	"time"

	"github.com/nuulabhq/goforest/memory"
)

// PlatformURL is the hosted Mem0 API.
const PlatformURL = "https://api.mem0.ai"

// Config configures the client.
type Config struct {
	// BaseURL of a self-hosted Mem0 server (e.g. "http://localhost:8888"), or
	// empty for the Platform.
	BaseURL string
	// APIKey: on the Platform it is sent as "Authorization: Token <key>"; on
	// a self-hosted server as "X-API-Key: <key>".
	APIKey string
	// BearerToken is sent as "Authorization: Bearer <token>" to a
	// self-hosted server (dashboard JWT login) instead of APIKey.
	BearerToken string
	// Platform forces the Platform API shape. It is implied when BaseURL is
	// empty or points at api.mem0.ai.
	Platform bool
	// HTTPClient overrides the client. Default: 60 s timeout.
	HTTPClient *http.Client
}

// Client is a Mem0 backend for memory.Memory.
type Client struct {
	base     string
	key      string
	bearer   string
	platform bool
	http     *http.Client
}

var _ memory.Memory = (*Client)(nil)

// New returns a Mem0 client.
func New(cfg Config) (*Client, error) {
	base := strings.TrimRight(cfg.BaseURL, "/")
	platform := cfg.Platform
	if base == "" {
		base = PlatformURL
		platform = true
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("mem0: invalid base URL %q", cfg.BaseURL)
	}
	if u.Hostname() == "api.mem0.ai" {
		platform = true
	}
	if platform && cfg.APIKey == "" {
		return nil, errors.New("mem0: the Mem0 Platform needs an API key")
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	return &Client{base: base, key: cfg.APIKey, bearer: cfg.BearerToken, platform: platform, http: hc}, nil
}

// Platform reports whether the client talks to the Platform API.
func (c *Client) Platform() bool { return c.platform }

// APIError is a non-2xx reply from Mem0.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string   { return fmt.Sprintf("mem0: HTTP %d: %s", e.Status, e.Message) }
func (e *APIError) StatusCode() int { return e.Status }

// Is maps 404 to memory.ErrNotFound and 400/422 to memory.ErrInvalid.
func (e *APIError) Is(target error) bool {
	switch target {
	case memory.ErrNotFound:
		return e.Status == http.StatusNotFound
	case memory.ErrInvalid:
		return e.Status == http.StatusBadRequest || e.Status == http.StatusUnprocessableEntity
	}
	return false
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	switch {
	case c.platform:
		req.Header.Set("Authorization", "Token "+c.key)
	case c.bearer != "":
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	case c.key != "":
		req.Header.Set("X-API-Key", c.key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("mem0: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return fmt.Errorf("mem0: %w", err)
	}
	if resp.StatusCode >= 300 {
		return &APIError{Status: resp.StatusCode, Message: errorMessage(data)}
	}
	if out == nil {
		return nil
	}
	if len(bytes.TrimSpace(data)) == 0 || string(bytes.TrimSpace(data)) == "null" {
		return errNull
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("mem0: decode %s %s: %w", method, path, err)
	}
	return nil
}

var errNull = fmt.Errorf("%w (mem0 returned null)", memory.ErrNotFound)

// errorMessage extracts FastAPI {"detail"}, {"error"} or {"message"} bodies.
func errorMessage(data []byte) string {
	var m map[string]any
	if json.Unmarshal(data, &m) == nil {
		for _, k := range []string{"detail", "error", "message"} {
			if v, ok := m[k]; ok && v != nil {
				if s, ok := v.(string); ok {
					return s
				}
				b, _ := json.Marshal(v)
				return string(b)
			}
		}
	}
	s := strings.TrimSpace(string(data))
	if len(s) > 500 {
		s = s[:500]
	}
	return s
}

// ---------------------------------------------------------------- wire types

type wireItem struct {
	ID         string         `json:"id"`
	Memory     string         `json:"memory"`
	Hash       string         `json:"hash"`
	UserID     string         `json:"user_id"`
	AgentID    string         `json:"agent_id"`
	RunID      string         `json:"run_id"`
	SessionID  string         `json:"session_id"`
	AppID      string         `json:"app_id"`
	Metadata   map[string]any `json:"metadata"`
	Categories []string       `json:"categories"`
	Score      float64        `json:"score"`
	CreatedAt  string         `json:"created_at"`
	UpdatedAt  string         `json:"updated_at"`
}

func (w wireItem) item() memory.Item {
	it := memory.Item{
		ID:         w.ID,
		Text:       w.Memory,
		Hash:       w.Hash,
		Scope:      memory.Scope{UserID: w.UserID, AgentID: w.AgentID, RunID: w.RunID, Namespace: w.AppID},
		Categories: w.Categories,
		Version:    1,
	}
	if it.RunID == "" {
		it.RunID = w.SessionID
	}
	if len(w.Metadata) > 0 {
		it.Metadata = map[string]any{}
		for k, v := range w.Metadata {
			switch k {
			case "namespace":
				if s, ok := v.(string); ok && it.Namespace == "" {
					it.Namespace = s
					continue
				}
			case "categories":
				if len(it.Categories) == 0 {
					if list, ok := v.([]any); ok {
						for _, x := range list {
							if s, ok := x.(string); ok {
								it.Categories = append(it.Categories, s)
							}
						}
						continue
					}
				}
			}
			it.Metadata[k] = v
		}
		if len(it.Metadata) == 0 {
			it.Metadata = nil
		}
	}
	it.CreatedAt = parseTime(w.CreatedAt)
	it.UpdatedAt = parseTime(w.UpdatedAt)
	if it.UpdatedAt.IsZero() {
		it.UpdatedAt = it.CreatedAt
	}
	it.ValidFrom = it.CreatedAt
	return it
}

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999", "2006-01-02 15:04:05.999999-07:00", "2006-01-02 15:04:05.999999", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

type results struct {
	Results []wireItem `json:"results"`
}

// UnmarshalJSON accepts {"results": [...]} and a bare list.
func (r *results) UnmarshalJSON(b []byte) error {
	var list []wireItem
	if json.Unmarshal(b, &list) == nil {
		r.Results = list
		return nil
	}
	var obj struct {
		Results  []wireItem `json:"results"`
		Memories []wireItem `json:"memories"`
	}
	if err := json.Unmarshal(b, &obj); err != nil {
		return err
	}
	r.Results = append(obj.Results, obj.Memories...)
	return nil
}

func eventType(s string) memory.EventType {
	switch strings.ToUpper(s) {
	case "ADD":
		return memory.EventAdd
	case "UPDATE":
		return memory.EventUpdate
	case "DELETE":
		return memory.EventDelete
	case "INVALIDATE":
		return memory.EventInvalidate
	}
	return memory.EventNoop
}

func (c *Client) scopeBody(s memory.Scope, body map[string]any, meta map[string]any) {
	if s.UserID != "" {
		body["user_id"] = s.UserID
	}
	if s.AgentID != "" {
		body["agent_id"] = s.AgentID
	}
	if s.RunID != "" {
		body["run_id"] = s.RunID
	}
	if s.Namespace != "" {
		if c.platform {
			body["app_id"] = s.Namespace
		} else {
			meta["namespace"] = s.Namespace
		}
	}
}

func needEntity(s memory.Scope, op string) error {
	if s.UserID == "" && s.AgentID == "" && s.RunID == "" {
		return memory.Invalidf("mem0 %s requires user_id, agent_id or run_id", op)
	}
	return nil
}

// ---------------------------------------------------------------- Memory

// Add implements memory.Memory.
func (c *Client) Add(ctx context.Context, req memory.AddRequest) (*memory.AddResult, error) {
	if err := needEntity(req.Scope, "add"); err != nil {
		return nil, err
	}
	msgs := []memory.Message{}
	for _, m := range req.AllMessages() {
		if strings.TrimSpace(m.Content) == "" {
			continue
		}
		if m.Role == "" {
			m.Role = "user"
		}
		msgs = append(msgs, m)
	}
	if len(msgs) == 0 {
		return nil, memory.Invalidf("messages or text is required")
	}
	meta := map[string]any{}
	for k, v := range req.Metadata {
		meta[k] = v
	}
	body := map[string]any{"messages": msgs}
	c.scopeBody(req.Scope, body, meta)
	if req.Infer != nil {
		body["infer"] = *req.Infer
	}
	if len(req.Categories) > 0 && !c.platform {
		meta["categories"] = req.Categories
	}
	if c.platform && strings.TrimSpace(req.Instructions) != "" {
		body["custom_instructions"] = req.Instructions
	}
	if req.ValidFrom != nil && c.platform {
		body["timestamp"] = req.ValidFrom.Unix()
	}
	if len(meta) > 0 {
		body["metadata"] = meta
	}
	path := "/memories"
	if c.platform {
		path = "/v3/memories/add/"
	}
	var raw struct {
		Results []struct {
			ID             string          `json:"id"`
			Memory         string          `json:"memory"`
			Data           json.RawMessage `json:"data"`
			Event          string          `json:"event"`
			PreviousMemory string          `json:"previous_memory"`
		} `json:"results"`
		EventID string `json:"event_id"`
		Status  string `json:"status"`
	}
	if err := c.do(ctx, http.MethodPost, path, nil, body, &raw); err != nil {
		return nil, err
	}
	out := &memory.AddResult{Results: []memory.Change{}, EventID: raw.EventID, Status: raw.Status}
	for _, r := range raw.Results {
		text := r.Memory
		if text == "" && len(r.Data) > 0 {
			var d struct {
				Memory string `json:"memory"`
			}
			_ = json.Unmarshal(r.Data, &d)
			text = d.Memory
		}
		out.Results = append(out.Results, memory.Change{ID: r.ID, Text: text, Event: eventType(r.Event), PreviousText: r.PreviousMemory})
	}
	return out, nil
}

// platformFilters renders scope, metadata and categories as a v3 filter.
func platformFilters(s memory.Scope, meta map[string]any, cats []string) map[string]any {
	var and []any
	for _, kv := range [...]struct{ k, v string }{{"user_id", s.UserID}, {"agent_id", s.AgentID}, {"run_id", s.RunID}, {"app_id", s.Namespace}} {
		if kv.v != "" {
			and = append(and, map[string]any{kv.k: kv.v})
		}
	}
	if len(meta) > 0 {
		and = append(and, map[string]any{"metadata": meta})
	}
	if len(cats) > 0 {
		and = append(and, map[string]any{"categories": map[string]any{"in": cats}})
	}
	return map[string]any{"AND": and}
}

// ossFilters renders the filters of a self-hosted search.
func ossFilters(s memory.Scope, meta map[string]any) map[string]any {
	f := map[string]any{}
	for k, v := range meta {
		f[k] = v
	}
	if s.UserID != "" {
		f["user_id"] = s.UserID
	}
	if s.AgentID != "" {
		f["agent_id"] = s.AgentID
	}
	if s.RunID != "" {
		f["run_id"] = s.RunID
	}
	if s.Namespace != "" {
		f["namespace"] = s.Namespace
	}
	return f
}

func hasCategory(it memory.Item, cats []string) bool {
	if len(cats) == 0 {
		return true
	}
	for _, c := range cats {
		for _, h := range it.Categories {
			if strings.EqualFold(c, h) {
				return true
			}
		}
	}
	return false
}

// Search implements memory.Memory.
func (c *Client) Search(ctx context.Context, req memory.SearchRequest) ([]memory.Hit, error) {
	if strings.TrimSpace(req.Query) == "" {
		return nil, memory.Invalidf("query is required")
	}
	if req.AsOf != nil {
		return nil, memory.Invalidf("the mem0 backend does not support as_of")
	}
	if err := needEntity(req.Scope, "search"); err != nil {
		return nil, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 10
	}
	body := map[string]any{"query": req.Query, "top_k": limit, "threshold": req.Threshold}
	if req.IncludeInvalid {
		body["show_expired"] = true
	}
	path := "/search"
	if c.platform {
		path = "/v3/memories/search/"
		body["filters"] = platformFilters(req.Scope, req.Filters, req.Categories)
	} else {
		body["filters"] = ossFilters(req.Scope, req.Filters)
	}
	var res results
	if err := c.do(ctx, http.MethodPost, path, nil, body, &res); err != nil {
		return nil, err
	}
	hits := []memory.Hit{}
	for _, w := range res.Results {
		it := w.item()
		if !c.platform && !hasCategory(it, req.Categories) {
			continue
		}
		hits = append(hits, memory.Hit{Item: it, Score: w.Score, VectorScore: w.Score})
	}
	return hits, nil
}

// List implements memory.Memory.
func (c *Client) List(ctx context.Context, req memory.ListRequest) ([]memory.Item, error) {
	if req.AsOf != nil {
		return nil, memory.Invalidf("the mem0 backend does not support as_of")
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 100
	}
	offset := max(req.Offset, 0)
	var res results
	if c.platform {
		if req.Scope.IsZero() {
			return nil, memory.Invalidf("mem0 list requires a scope")
		}
		page, size, skip := 1, limit, 0
		if offset%limit == 0 {
			page = offset/limit + 1
		} else {
			size, skip = offset+limit, offset
		}
		size = min(size, 200)
		body := map[string]any{"filters": platformFilters(req.Scope, req.Filters, req.Categories)}
		if req.IncludeInvalid {
			body["show_expired"] = true
		}
		q := url.Values{"page": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(size)}}
		if err := c.do(ctx, http.MethodPost, "/v3/memories/", q, body, &res); err != nil {
			return nil, err
		}
		items := make([]memory.Item, 0, len(res.Results))
		for i, w := range res.Results {
			if i >= skip {
				items = append(items, w.item())
			}
		}
		if len(items) > limit {
			items = items[:limit]
		}
		return items, nil
	}

	q := url.Values{"top_k": {strconv.Itoa(min(offset+limit, 1000))}}
	for _, kv := range [...]struct{ k, v string }{{"user_id", req.Scope.UserID}, {"agent_id", req.Scope.AgentID}, {"run_id", req.Scope.RunID}} {
		if kv.v != "" {
			q.Set(kv.k, kv.v)
		}
	}
	if req.IncludeInvalid {
		q.Set("show_expired", "true")
	}
	if err := c.do(ctx, http.MethodGet, "/memories", q, nil, &res); err != nil {
		return nil, err
	}
	items := []memory.Item{}
	for _, w := range res.Results {
		it := w.item()
		if req.Scope.Namespace != "" && it.Namespace != req.Scope.Namespace {
			continue
		}
		if !hasCategory(it, req.Categories) || !metaMatch(it, req.Filters) {
			continue
		}
		items = append(items, it)
	}
	memory.SortByUpdated(items)
	if offset >= len(items) {
		return []memory.Item{}, nil
	}
	items = items[offset:]
	if len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

func metaMatch(it memory.Item, f map[string]any) bool {
	for k, want := range f {
		got, ok := it.Metadata[k]
		a, _ := json.Marshal(got)
		b, _ := json.Marshal(want)
		if !ok || string(a) != string(b) {
			return false
		}
	}
	return true
}

func (c *Client) itemPath(id string) string {
	if c.platform {
		return "/v1/memories/" + url.PathEscape(id) + "/"
	}
	return "/memories/" + url.PathEscape(id)
}

// Get implements memory.Memory.
func (c *Client) Get(ctx context.Context, id string) (*memory.Item, error) {
	if id == "" {
		return nil, memory.Invalidf("id is required")
	}
	var w wireItem
	if err := c.do(ctx, http.MethodGet, c.itemPath(id), nil, nil, &w); err != nil {
		return nil, err
	}
	if w.ID == "" {
		return nil, memory.ErrNotFound
	}
	it := w.item()
	return &it, nil
}

// Update implements memory.Memory. Mem0 replaces the text in place (its
// history keeps the old text); it does not keep superseded versions.
func (c *Client) Update(ctx context.Context, id, text string, metadata map[string]any) (*memory.Item, error) {
	if id == "" {
		return nil, memory.Invalidf("id is required")
	}
	text = strings.TrimSpace(text)
	if text == "" && metadata == nil {
		return nil, memory.Invalidf("text or metadata is required")
	}
	body := map[string]any{}
	if text != "" {
		body["text"] = text
	}
	if metadata != nil {
		body["metadata"] = metadata
	}
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodPut, c.itemPath(id), nil, body, &raw); err != nil {
		return nil, err
	}
	var w wireItem
	if json.Unmarshal(raw, &w) == nil && w.ID != "" && w.Memory != "" {
		it := w.item()
		return &it, nil
	}
	return c.Get(ctx, id)
}

// Delete implements memory.Memory.
func (c *Client) Delete(ctx context.Context, id string) error {
	if id == "" {
		return memory.Invalidf("id is required")
	}
	return c.do(ctx, http.MethodDelete, c.itemPath(id), nil, nil, nil)
}

// History implements memory.Memory.
func (c *Client) History(ctx context.Context, id string) ([]memory.Event, error) {
	if id == "" {
		return nil, memory.Invalidf("id is required")
	}
	path := c.itemPath(id) + "/history"
	if c.platform {
		path = c.itemPath(id) + "history/"
	}
	var raw []struct {
		ID        string `json:"id"`
		MemoryID  string `json:"memory_id"`
		OldMemory string `json:"old_memory"`
		NewMemory string `json:"new_memory"`
		Event     string `json:"event"`
		CreatedAt string `json:"created_at"`
		UpdatedAt string `json:"updated_at"`
		IsDeleted bool   `json:"is_deleted"`
	}
	if err := c.do(ctx, http.MethodGet, path, nil, nil, &raw); err != nil {
		if errors.Is(err, errNull) {
			return []memory.Event{}, nil
		}
		return nil, err
	}
	out := make([]memory.Event, 0, len(raw))
	for _, r := range raw {
		ev := memory.Event{ID: r.ID, MemoryID: r.MemoryID, Type: eventType(r.Event), OldText: r.OldMemory, NewText: r.NewMemory, CreatedAt: parseTime(r.CreatedAt)}
		if ev.MemoryID == "" {
			ev.MemoryID = id
		}
		if ev.CreatedAt.IsZero() {
			ev.CreatedAt = parseTime(r.UpdatedAt)
		}
		if r.IsDeleted && ev.Type != memory.EventDelete {
			ev.Reason = "deleted"
		}
		out = append(out, ev)
	}
	return out, nil
}

// DeleteAll implements memory.Memory. On the Platform the deletion runs
// asynchronously after the call returns.
func (c *Client) DeleteAll(ctx context.Context, scope memory.Scope) error {
	if err := needEntity(scope, "delete all"); err != nil {
		if !(c.platform && scope.Namespace != "") {
			return err
		}
	}
	q := url.Values{}
	for _, kv := range [...]struct{ k, v string }{{"user_id", scope.UserID}, {"agent_id", scope.AgentID}, {"run_id", scope.RunID}} {
		if kv.v != "" {
			q.Set(kv.k, kv.v)
		}
	}
	path := "/memories"
	if c.platform {
		path = "/v1/memories/"
		if scope.Namespace != "" {
			q.Set("app_id", scope.Namespace)
		}
	} else if scope.Namespace != "" {
		return memory.Invalidf("a self-hosted mem0 server cannot delete by namespace")
	}
	return c.do(ctx, http.MethodDelete, path, q, nil, nil)
}
