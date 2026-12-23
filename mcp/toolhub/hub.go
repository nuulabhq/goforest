// Package toolhub is a tool API that sits between AI clients and tools.
//
// Instead of exposing every tool directly to a model (which costs tokens for
// every schema on every turn and forces one round trip per call), clients
// search the hub for relevant tools, fetch schemas only for the tools they
// need, and execute many calls in a single parallel batch whose outputs are
// projected and truncated before they reach the model. Providers plug in
// Forest tool registries, upstream MCP servers or any custom source.
package toolhub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Separator joins a provider name and a tool name into a qualified tool name,
// e.g. "github.search_issues".
const Separator = "."

// ErrToolNotFound is returned when a qualified tool name doesn't resolve.
var ErrToolNotFound = errors.New("toolhub: tool not found")

// ToolInfo describes a tool, including its full input schema.
type ToolInfo struct {
	// Name is the qualified name: "<source>.<tool>".
	Name        string          `json:"name"`
	Source      string          `json:"source"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	ReadOnly    bool            `json:"read_only,omitempty"`
	Destructive bool            `json:"destructive,omitempty"`
}

// ToolSummary is the compact form returned by Search: enough for a model to
// choose a tool without paying for full schemas.
type ToolSummary struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Args        []string `json:"args,omitempty"` // argument names; required ones end with "*"
	ReadOnly    bool     `json:"read_only,omitempty"`
	Score       float64  `json:"score,omitempty"`
}

// ProviderTool is a tool as reported by a Provider (unqualified name).
type ProviderTool struct {
	Name        string
	Description string
	InputSchema json.RawMessage
	ReadOnly    bool
	Destructive bool
}

// Provider is a source of tools.
type Provider interface {
	// Name is the provider's namespace, used as the prefix of qualified tool names.
	Name() string
	// Tools lists the provider's tools.
	Tools(ctx context.Context) ([]ProviderTool, error)
	// Call invokes a tool by its unqualified name with JSON arguments and
	// returns a JSON result.
	Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error)
}

// API is the tool API surface. It's implemented by *Hub (in-process) and by
// *Client (a remote hub over HTTP), so MCP servers and code mode can run
// against either.
type API interface {
	Search(ctx context.Context, query string, limit int) ([]ToolSummary, error)
	Describe(ctx context.Context, names ...string) ([]ToolInfo, error)
	Call(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error)
	Batch(ctx context.Context, req BatchRequest) (*BatchResult, error)
}

// Hub aggregates providers into one searchable, batch-callable tool API.
type Hub struct {
	mu        sync.RWMutex
	providers map[string]Provider
	order     []string
	limits    Limits
}

// Limits bound batch execution and result sizes.
type Limits struct {
	// MaxCallsPerBatch rejects batches larger than this. Default 50.
	MaxCallsPerBatch int
	// DefaultConcurrency is used when a batch doesn't set one. Default 8.
	DefaultConcurrency int
	// DefaultMaxOutputBytes caps each call's returned output. Default 4096.
	DefaultMaxOutputBytes int
}

// Option configures a Hub.
type Option func(*Hub)

// WithLimits overrides the default limits. Zero fields keep their defaults.
func WithLimits(l Limits) Option {
	return func(h *Hub) {
		if l.MaxCallsPerBatch > 0 {
			h.limits.MaxCallsPerBatch = l.MaxCallsPerBatch
		}
		if l.DefaultConcurrency > 0 {
			h.limits.DefaultConcurrency = l.DefaultConcurrency
		}
		if l.DefaultMaxOutputBytes > 0 {
			h.limits.DefaultMaxOutputBytes = l.DefaultMaxOutputBytes
		}
	}
}

// New creates an empty hub.
func New(opts ...Option) *Hub {
	h := &Hub{
		providers: make(map[string]Provider),
		limits:    Limits{MaxCallsPerBatch: 50, DefaultConcurrency: 8, DefaultMaxOutputBytes: 4096},
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// Add registers a provider. Names must be unique and may not contain the separator.
func (h *Hub) Add(p Provider) error {
	name := p.Name()
	if name == "" || strings.Contains(name, Separator) {
		return fmt.Errorf("toolhub: invalid provider name %q", name)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := h.providers[name]; exists {
		return fmt.Errorf("toolhub: provider %q already registered", name)
	}
	h.providers[name] = p
	h.order = append(h.order, name)
	return nil
}

// Remove unregisters a provider. It reports whether the provider existed.
func (h *Hub) Remove(name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.providers[name]; !ok {
		return false
	}
	delete(h.providers, name)
	for i, n := range h.order {
		if n == name {
			h.order = append(h.order[:i], h.order[i+1:]...)
			break
		}
	}
	return true
}

// Providers returns provider names in registration order.
func (h *Hub) Providers() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return append([]string(nil), h.order...)
}

func (h *Hub) snapshot() []Provider {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]Provider, 0, len(h.order))
	for _, n := range h.order {
		out = append(out, h.providers[n])
	}
	return out
}

// List returns every tool from every provider. Providers that fail to list are
// skipped; their errors are joined into the returned error alongside the tools
// that did load.
func (h *Hub) List(ctx context.Context) ([]ToolInfo, error) {
	var all []ToolInfo
	var errs []error
	for _, p := range h.snapshot() {
		tools, err := p.Tools(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.Name(), err))
			continue
		}
		for _, t := range tools {
			all = append(all, ToolInfo{
				Name:        p.Name() + Separator + t.Name,
				Source:      p.Name(),
				Description: t.Description,
				InputSchema: t.InputSchema,
				ReadOnly:    t.ReadOnly,
				Destructive: t.Destructive,
			})
		}
	}
	return all, errors.Join(errs...)
}

// Search ranks tools against a free-text query and returns compact summaries.
// An empty query lists everything. limit <= 0 means 20.
func (h *Hub) Search(ctx context.Context, query string, limit int) ([]ToolSummary, error) {
	if limit <= 0 {
		limit = 20
	}
	tools, err := h.List(ctx)
	if len(tools) == 0 && err != nil {
		return nil, err
	}
	matches := rank(tools, query)
	if len(matches) > limit {
		matches = matches[:limit]
	}
	return matches, nil
}

// Describe returns full tool definitions, including input schemas.
func (h *Hub) Describe(ctx context.Context, names ...string) ([]ToolInfo, error) {
	tools, listErr := h.List(ctx)
	byName := make(map[string]ToolInfo, len(tools))
	for _, t := range tools {
		byName[t.Name] = t
	}
	out := make([]ToolInfo, 0, len(names))
	var missing []string
	for _, n := range names {
		if t, ok := byName[n]; ok {
			out = append(out, t)
		} else {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return out, errors.Join(fmt.Errorf("%w: %s", ErrToolNotFound, strings.Join(missing, ", ")), listErr)
	}
	return out, nil
}

// Call invokes one tool by qualified name, inside a tool span (attributes
// tool, source, args_bytes, output_bytes).
func (h *Hub) Call(ctx context.Context, name string, args json.RawMessage) (out json.RawMessage, err error) {
	ctx, span := startCallSpan(ctx, name, args, false)
	defer func() { endCallSpan(span, out, err) }()
	source, tool, ok := strings.Cut(name, Separator)
	if !ok {
		return nil, fmt.Errorf("%w: %q (expected <source>%s<tool>)", ErrToolNotFound, name, Separator)
	}
	h.mu.RLock()
	p, ok := h.providers[source]
	h.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: unknown source %q", ErrToolNotFound, source)
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	return p.Call(ctx, tool, args)
}

// Batch runs many calls in one request: independent calls run in parallel,
// calls that reference other calls' outputs wait for them, and each output is
// projected and truncated. See BatchRequest.
func (h *Hub) Batch(ctx context.Context, req BatchRequest) (*BatchResult, error) {
	return runBatch(ctx, h.Call, req, h.limits)
}

/* ───────────────────────── search ranking ───────────────────────── */

func rank(tools []ToolInfo, query string) []ToolSummary {
	terms := tokenize(query)
	out := make([]ToolSummary, 0, len(tools))
	for _, t := range tools {
		score := 1.0
		if len(terms) > 0 {
			score = scoreTool(t, terms, strings.ToLower(strings.TrimSpace(query)))
			if score == 0 {
				continue
			}
		}
		out = append(out, ToolSummary{
			Name:        t.Name,
			Description: firstSentence(t.Description, 160),
			Args:        argNames(t.InputSchema),
			ReadOnly:    t.ReadOnly,
			Score:       score,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Name < out[j].Name
	})
	if len(terms) == 0 {
		for i := range out {
			out[i].Score = 0
		}
	}
	return out
}

func scoreTool(t ToolInfo, terms []string, raw string) float64 {
	name := strings.ToLower(t.Name)
	if name == raw {
		return 100
	}
	nameTokens := tokenize(t.Name)
	descTokens := tokenize(t.Description)
	var score float64
	for _, term := range terms {
		switch {
		case contains(nameTokens, term):
			score += 3
		case strings.Contains(name, term):
			score += 2
		}
		if contains(descTokens, term) {
			score += 1
		} else if len(term) > 3 && strings.Contains(strings.ToLower(t.Description), term) {
			score += 0.5
		}
	}
	return score
}

func tokenize(s string) []string {
	f := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
	out := f[:0]
	for _, w := range f {
		if len(w) > 1 && !stopwords[w] {
			out = append(out, strings.TrimSuffix(w, "s"))
		}
	}
	return out
}

var stopwords = map[string]bool{"the": true, "and": true, "for": true, "with": true, "to": true, "of": true, "an": true, "in": true, "on": true, "a": true}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func firstSentence(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, ". "); i > 0 && i < max {
		return s[:i+1]
	}
	if len(s) > max {
		return strings.TrimSpace(s[:max-1]) + "…"
	}
	return s
}

func argNames(schema json.RawMessage) []string {
	if len(schema) == 0 {
		return nil
	}
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if json.Unmarshal(schema, &s) != nil || len(s.Properties) == 0 {
		return nil
	}
	req := make(map[string]bool, len(s.Required))
	for _, r := range s.Required {
		req[r] = true
	}
	names := make([]string, 0, len(s.Properties))
	for n := range s.Properties {
		if req[n] {
			names = append(names, n+"*")
		} else {
			names = append(names, n)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		ri, rj := strings.HasSuffix(names[i], "*"), strings.HasSuffix(names[j], "*")
		if ri != rj {
			return ri
		}
		return names[i] < names[j]
	})
	return names
}
