// Package memtools exposes a memory.Memory as tools: a toolhub provider for
// MCP clients and the Forest tool hub, and plain tools.Tool values for agent
// registries. Tools: memory_add, memory_search, memory_list, memory_update,
// memory_delete and memory_history.
package memtools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/mcp/toolhub"
	"github.com/nuulabhq/goforest/memory"
	"github.com/nuulabhq/goforest/tools"
)

// Config configures the tools.
type Config struct {
	// Name is the toolhub namespace. Default "memory".
	Name string
	// Scope is the default scope; tool arguments fill its empty fields.
	Scope memory.Scope
	// LockScope pins the non-empty fields of Scope: arguments cannot change
	// them, and update/delete/history only reach memories inside Scope. Use
	// it when the caller is not trusted with other users' memories.
	LockScope bool
	// ReadOnly hides memory_add, memory_update and memory_delete.
	ReadOnly bool
}

// New returns a toolhub provider for m.
func New(m memory.Memory, cfg Config) toolhub.Provider {
	if cfg.Name == "" {
		cfg.Name = "memory"
	}
	return toolhub.FuncProvider(cfg.Name, Funcs(m, cfg)...)
}

// Names lists every tool name (for docs and tests).
func Names() []string {
	return []string{"memory_add", "memory_search", "memory_list", "memory_update", "memory_delete", "memory_history"}
}

const scopeProps = `
	"user_id": {"type": "string", "description": "User the memories belong to"},
	"agent_id": {"type": "string", "description": "Agent the memories belong to"},
	"run_id": {"type": "string", "description": "Session or run id"},
	"namespace": {"type": "string", "description": "Free-form partition, e.g. an app or tenant"}`

const filterProps = `
	"filters": {"type": "object", "description": "Exact matches on metadata keys"},
	"categories": {"type": "array", "items": {"type": "string"}, "description": "Keep memories with any of these categories"},
	"as_of": {"type": "string", "format": "date-time", "description": "Point in time (RFC 3339): return what was valid then"},
	"include_invalid": {"type": "boolean", "description": "Also return superseded memories"}`

var (
	addSchema = `{"type": "object", "properties": {
	"text": {"type": "string", "description": "What to remember, or a user message to learn from"},
	"messages": {"type": "array", "description": "Conversation to learn from", "items": {"type": "object", "properties": {"role": {"type": "string"}, "content": {"type": "string"}}, "required": ["role", "content"]}},` + scopeProps + `,
	"metadata": {"type": "object", "description": "Arbitrary metadata stored with the memories"},
	"categories": {"type": "array", "items": {"type": "string"}},
	"infer": {"type": "boolean", "description": "Extract and reconcile facts with the LLM (default true when available); false stores the text verbatim"}
}}`
	searchSchema = `{"type": "object", "properties": {
	"query": {"type": "string", "description": "What to look for"},` + scopeProps + `,` + filterProps + `,
	"limit": {"type": "integer", "description": "Maximum results (default 10)"},
	"threshold": {"type": "number", "description": "Minimum score in [0,1]"}
}, "required": ["query"]}`
	listSchema = `{"type": "object", "properties": {` + scopeProps + `,` + filterProps + `,
	"limit": {"type": "integer", "description": "Maximum results (default 100)"},
	"offset": {"type": "integer"}
}}`
	updateSchema = `{"type": "object", "properties": {
	"id": {"type": "string"},
	"text": {"type": "string", "description": "New text"},
	"metadata": {"type": "object", "description": "Replaces the metadata"}
}, "required": ["id"]}`
	idSchema = `{"type": "object", "properties": {"id": {"type": "string"}}, "required": ["id"]}`
)

type scopeArgs struct {
	UserID    string `json:"user_id"`
	AgentID   string `json:"agent_id"`
	RunID     string `json:"run_id"`
	Namespace string `json:"namespace"`
}

type filterArgs struct {
	Filters        map[string]any `json:"filters"`
	Categories     []string       `json:"categories"`
	AsOf           string         `json:"as_of"`
	IncludeInvalid bool           `json:"include_invalid"`
}

func (f filterArgs) asOf() (*time.Time, error) {
	if f.AsOf == "" {
		return nil, nil
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02"} {
		if t, err := time.Parse(layout, f.AsOf); err == nil {
			return &t, nil
		}
	}
	return nil, memory.Invalidf("as_of must be an RFC 3339 time or a date (YYYY-MM-DD)")
}

type tk struct {
	m   memory.Memory
	cfg Config
}

func (t tk) scope(a scopeArgs) memory.Scope {
	s := memory.Scope{UserID: a.UserID, AgentID: a.AgentID, RunID: a.RunID, Namespace: a.Namespace}
	set := func(dst *string, def string) {
		if def != "" && (t.cfg.LockScope || *dst == "") {
			*dst = def
		}
	}
	set(&s.UserID, t.cfg.Scope.UserID)
	set(&s.AgentID, t.cfg.Scope.AgentID)
	set(&s.RunID, t.cfg.Scope.RunID)
	set(&s.Namespace, t.cfg.Scope.Namespace)
	return s
}

// guard checks that id is inside the locked scope.
func (t tk) guard(ctx context.Context, id string) error {
	if id == "" {
		return memory.Invalidf("id is required")
	}
	if !t.cfg.LockScope || t.cfg.Scope.IsZero() {
		return nil
	}
	it, err := t.m.Get(ctx, id)
	if err != nil {
		return err
	}
	if !t.cfg.Scope.Contains(it.Scope) {
		return memory.ErrNotFound
	}
	return nil
}

func decode(args json.RawMessage, v any) error {
	if len(args) == 0 || string(args) == "null" {
		return nil
	}
	if err := json.Unmarshal(args, v); err != nil {
		return memory.Invalidf("arguments must be a JSON object: %v", err)
	}
	return nil
}

// Funcs returns the tools as toolhub functions (to combine with others).
func Funcs(m memory.Memory, cfg Config) []toolhub.Func {
	t := tk{m: m, cfg: cfg}
	out := []toolhub.Func{
		{
			Name:        "memory_search",
			Description: "Search long-term memory for facts and preferences relevant to a query. Returns the best matches with scores.",
			InputSchema: json.RawMessage(searchSchema),
			ReadOnly:    true,
			Handler:     t.search,
		},
		{
			Name:        "memory_list",
			Description: "List stored long-term memories for a user, agent, run or namespace, newest first.",
			InputSchema: json.RawMessage(listSchema),
			ReadOnly:    true,
			Handler:     t.list,
		},
		{
			Name:        "memory_history",
			Description: "Show how a memory changed over time (added, updated, invalidated).",
			InputSchema: json.RawMessage(idSchema),
			ReadOnly:    true,
			Handler:     t.history,
		},
	}
	if cfg.ReadOnly {
		return out
	}
	return append(out,
		toolhub.Func{
			Name:        "memory_add",
			Description: "Remember facts, preferences or events from text or a conversation. Extracts atomic facts and reconciles them with what is already known (adding, updating or invalidating memories).",
			InputSchema: json.RawMessage(addSchema),
			Handler:     t.add,
		},
		toolhub.Func{
			Name:        "memory_update",
			Description: "Change the text or metadata of a memory by id. The previous text is kept in its history.",
			InputSchema: json.RawMessage(updateSchema),
			Handler:     t.update,
		},
		toolhub.Func{
			Name:        "memory_delete",
			Description: "Permanently delete a memory and its history by id.",
			InputSchema: json.RawMessage(idSchema),
			Destructive: true,
			Handler:     t.delete,
		},
	)
}

func (t tk) add(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Text     string           `json:"text"`
		Messages []memory.Message `json:"messages"`
		scopeArgs
		Metadata   map[string]any `json:"metadata"`
		Categories []string       `json:"categories"`
		Infer      *bool          `json:"infer"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	return t.m.Add(ctx, memory.AddRequest{Text: a.Text, Messages: a.Messages, Scope: t.scope(a.scopeArgs), Metadata: a.Metadata, Categories: a.Categories, Infer: a.Infer})
}

func (t tk) search(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Query string `json:"query"`
		scopeArgs
		filterArgs
		Limit     int     `json:"limit"`
		Threshold float64 `json:"threshold"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	asOf, err := a.asOf()
	if err != nil {
		return nil, err
	}
	hits, err := t.m.Search(ctx, memory.SearchRequest{Query: a.Query, Scope: t.scope(a.scopeArgs), Limit: a.Limit, Threshold: a.Threshold,
		Filters: a.Filters, Categories: a.Categories, AsOf: asOf, IncludeInvalid: a.IncludeInvalid})
	if err != nil {
		return nil, err
	}
	return map[string]any{"results": nonNil(hits)}, nil
}

func (t tk) list(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		scopeArgs
		filterArgs
		Limit  int `json:"limit"`
		Offset int `json:"offset"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	asOf, err := a.asOf()
	if err != nil {
		return nil, err
	}
	items, err := t.m.List(ctx, memory.ListRequest{Scope: t.scope(a.scopeArgs), Filters: a.Filters, Categories: a.Categories,
		AsOf: asOf, IncludeInvalid: a.IncludeInvalid, Limit: a.Limit, Offset: a.Offset})
	if err != nil {
		return nil, err
	}
	return map[string]any{"results": nonNil(items)}, nil
}

func (t tk) update(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		ID       string         `json:"id"`
		Text     string         `json:"text"`
		Metadata map[string]any `json:"metadata"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := t.guard(ctx, a.ID); err != nil {
		return nil, err
	}
	return t.m.Update(ctx, a.ID, a.Text, a.Metadata)
}

func (t tk) delete(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := t.guard(ctx, a.ID); err != nil {
		return nil, err
	}
	if err := t.m.Delete(ctx, a.ID); err != nil {
		return nil, err
	}
	return map[string]any{"deleted": true, "id": a.ID}, nil
}

func (t tk) history(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := t.guard(ctx, a.ID); err != nil {
		return nil, err
	}
	evs, err := t.m.History(ctx, a.ID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"results": nonNil(evs)}, nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// Tools returns the same tools as tools.Tool values for an agent's
// tools.Registry. Results are JSON strings.
func Tools(m memory.Memory, cfg Config) []*tools.Tool {
	var out []*tools.Tool
	for _, f := range Funcs(m, cfg) {
		f := f
		var schema tools.Schema
		_ = json.Unmarshal(f.InputSchema, &schema)
		out = append(out, &tools.Tool{
			Name:        f.Name,
			Description: f.Description,
			Parameters:  schema,
			Execute: func(ctx context.Context, input string) (string, error) {
				input = strings.TrimSpace(input)
				if input == "" {
					input = "{}"
				}
				v, err := f.Handler(ctx, json.RawMessage(input))
				if err != nil {
					return "", err
				}
				b, err := json.Marshal(v)
				if err != nil {
					return "", fmt.Errorf("memtools: %w", err)
				}
				return string(b), nil
			},
		})
	}
	return out
}

// Register adds the tools to an agent's registry.
func Register(reg *tools.Registry, m memory.Memory, cfg Config) error {
	for _, t := range Tools(m, cfg) {
		if err := reg.Register(t); err != nil {
			return err
		}
	}
	return nil
}
