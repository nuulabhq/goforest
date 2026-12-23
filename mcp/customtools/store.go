// Package customtools lets people (and, if you allow it, models) create and
// manage tools at runtime without writing Go:
//
//   - HTTP tools call a REST endpoint built from templates such as
//     "https://api.example.com/orders/{{order_id}}".
//   - Script tools run JavaScript in the code-mode sandbox and can compose any
//     other tool in the hub, e.g. a "daily_digest" tool that fans out to five
//     tools in parallel and returns one summary.
//
// Definitions live in a Store (persisted as JSON), are served to agents and MCP
// clients through a toolhub Provider, and are managed via the HTTP handler in
// this package or the MCP management tools from AddManagementTools.
package customtools

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Kind is the implementation type of a custom tool.
type Kind string

const (
	KindHTTP   Kind = "http"
	KindScript Kind = "script"
)

// Definition describes one custom tool.
type Definition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Kind        Kind            `json:"kind"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	ReadOnly    bool            `json:"read_only,omitempty"`
	Destructive bool            `json:"destructive,omitempty"`
	HTTP        *HTTPSpec       `json:"http,omitempty"`
	Script      *ScriptSpec     `json:"script,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

// HTTPSpec defines an HTTP tool. String fields are templates: "{{field}}"
// inserts an argument (dot paths allowed, e.g. "{{customer.id}}") and
// "{{env.NAME}}" inserts an environment variable when NAME is on the store's
// allow-list. In Body, a string that is exactly "{{field}}" is replaced by the
// argument's JSON value (number, object, ...), not its text.
type HTTPSpec struct {
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Query     map[string]string `json:"query,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Body      json.RawMessage   `json:"body,omitempty"`
	Select    []string          `json:"select,omitempty"` // project the JSON response
	TimeoutMs int               `json:"timeout_ms,omitempty"`
}

// ScriptSpec defines a script tool. The code runs in the code-mode sandbox with
// `args` bound to the call arguments and the full tool API available.
type ScriptSpec struct {
	Code      string `json:"code"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
}

var (
	// ErrNotFound is returned for unknown tool names.
	ErrNotFound = errors.New("customtools: tool not found")
	// ErrExists is returned when creating a tool whose name is taken.
	ErrExists = errors.New("customtools: tool already exists")

	namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	placeholder = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_.]*)\s*\}\}`)
)

// Store holds definitions in memory and, when created with a path, persists
// them with atomic writes.
type Store struct {
	mu    sync.RWMutex
	path  string
	defs  map[string]Definition
	now   func() time.Time
	hooks []func()
}

// NewMemoryStore creates a store that is not persisted.
func NewMemoryStore() *Store {
	return &Store{defs: map[string]Definition{}, now: time.Now}
}

// OpenStore loads (or creates) a store persisted at path, e.g. ".forest/tools.json".
func OpenStore(path string) (*Store, error) {
	s := &Store{path: path, defs: map[string]Definition{}, now: time.Now}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("customtools: read %s: %w", path, err)
	}
	var file struct {
		Tools []Definition `json:"tools"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("customtools: %s is corrupt: %w", path, err)
	}
	for _, d := range file.Tools {
		s.defs[d.Name] = d
	}
	return s, nil
}

// OnChange registers a callback invoked after every successful mutation.
func (s *Store) OnChange(fn func()) {
	s.mu.Lock()
	s.hooks = append(s.hooks, fn)
	s.mu.Unlock()
}

// List returns all definitions sorted by name.
func (s *Store) List() []Definition {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Definition, 0, len(s.defs))
	for _, d := range s.defs {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get returns one definition.
func (s *Store) Get(name string) (Definition, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.defs[name]
	if !ok {
		return Definition{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	return d, nil
}

// Create validates and adds a new definition.
func (s *Store) Create(d Definition) (Definition, error) {
	if err := Normalize(&d); err != nil {
		return Definition{}, err
	}
	s.mu.Lock()
	if _, exists := s.defs[d.Name]; exists {
		s.mu.Unlock()
		return Definition{}, fmt.Errorf("%w: %s", ErrExists, d.Name)
	}
	d.CreatedAt = s.now().UTC()
	d.UpdatedAt = d.CreatedAt
	s.defs[d.Name] = d
	err := s.persistLocked()
	if err != nil {
		delete(s.defs, d.Name)
	}
	s.mu.Unlock()
	if err != nil {
		return Definition{}, err
	}
	s.notify()
	return d, nil
}

// Update replaces an existing definition (the name cannot change).
func (s *Store) Update(name string, d Definition) (Definition, error) {
	d.Name = name
	if err := Normalize(&d); err != nil {
		return Definition{}, err
	}
	s.mu.Lock()
	prev, ok := s.defs[name]
	if !ok {
		s.mu.Unlock()
		return Definition{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	d.CreatedAt = prev.CreatedAt
	d.UpdatedAt = s.now().UTC()
	s.defs[name] = d
	err := s.persistLocked()
	if err != nil {
		s.defs[name] = prev
	}
	s.mu.Unlock()
	if err != nil {
		return Definition{}, err
	}
	s.notify()
	return d, nil
}

// Delete removes a definition.
func (s *Store) Delete(name string) error {
	s.mu.Lock()
	prev, ok := s.defs[name]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	delete(s.defs, name)
	err := s.persistLocked()
	if err != nil {
		s.defs[name] = prev
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.notify()
	return nil
}

func (s *Store) notify() {
	s.mu.RLock()
	hooks := append([]func(){}, s.hooks...)
	s.mu.RUnlock()
	for _, h := range hooks {
		h()
	}
}

// persistLocked writes the store atomically (temp file + rename). Caller holds s.mu.
func (s *Store) persistLocked() error {
	if s.path == "" {
		return nil
	}
	defs := make([]Definition, 0, len(s.defs))
	for _, d := range s.defs {
		defs = append(defs, d)
	}
	sort.Slice(defs, func(i, j int) bool { return defs[i].Name < defs[j].Name })
	data, err := json.MarshalIndent(struct {
		Tools []Definition `json:"tools"`
	}{defs}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".tools-*.json")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

/* ───────────────────────── validation ───────────────────────── */

// Normalize validates a definition, fills defaults and infers an input schema
// from template placeholders when none is given.
func Normalize(d *Definition) error {
	d.Name = strings.TrimSpace(d.Name)
	if !namePattern.MatchString(d.Name) {
		return fmt.Errorf("customtools: invalid name %q (lowercase letters, digits and _, starting with a letter, max 64)", d.Name)
	}
	d.Description = strings.TrimSpace(d.Description)
	if d.Description == "" {
		return errors.New("customtools: description is required (models choose tools by it)")
	}
	switch d.Kind {
	case KindHTTP:
		if d.HTTP == nil {
			return errors.New("customtools: http tools need an \"http\" spec")
		}
		d.Script = nil
		if err := validateHTTP(d.HTTP); err != nil {
			return err
		}
		if d.HTTP.Method == "GET" || d.HTTP.Method == "HEAD" {
			d.ReadOnly = d.ReadOnly || !d.Destructive
		}
	case KindScript:
		if d.Script == nil || strings.TrimSpace(d.Script.Code) == "" {
			return errors.New("customtools: script tools need \"script.code\"")
		}
		if len(d.Script.Code) > 64<<10 {
			return errors.New("customtools: script is larger than 64 KiB")
		}
		d.HTTP = nil
	default:
		return fmt.Errorf("customtools: kind must be %q or %q", KindHTTP, KindScript)
	}
	if len(d.InputSchema) == 0 || string(d.InputSchema) == "null" {
		d.InputSchema = inferSchema(*d)
		return nil
	}
	var schema map[string]any
	if err := json.Unmarshal(d.InputSchema, &schema); err != nil {
		return fmt.Errorf("customtools: input_schema must be a JSON object: %w", err)
	}
	if t, _ := schema["type"].(string); t != "object" {
		return errors.New(`customtools: input_schema must have "type": "object"`)
	}
	return nil
}

func validateHTTP(h *HTTPSpec) error {
	h.Method = strings.ToUpper(strings.TrimSpace(h.Method))
	if h.Method == "" {
		h.Method = "GET"
	}
	switch h.Method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE":
	default:
		return fmt.Errorf("customtools: unsupported method %q", h.Method)
	}
	lower := strings.ToLower(strings.TrimSpace(h.URL))
	if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") {
		return errors.New("customtools: url must start with http:// or https://")
	}
	if len(h.Body) > 0 && !json.Valid(h.Body) {
		return errors.New("customtools: body must be valid JSON")
	}
	if h.TimeoutMs < 0 || h.TimeoutMs > 120_000 {
		return errors.New("customtools: timeout_ms must be between 0 and 120000")
	}
	return nil
}

// inferSchema builds an object schema with one required string property per
// non-env placeholder. Script tools get an open object schema.
func inferSchema(d Definition) json.RawMessage {
	props := map[string]any{}
	var required []string
	if d.HTTP != nil {
		texts := []string{d.HTTP.URL, string(d.HTTP.Body)}
		for _, v := range d.HTTP.Query {
			texts = append(texts, v)
		}
		for _, v := range d.HTTP.Headers {
			texts = append(texts, v)
		}
		seen := map[string]bool{}
		for _, t := range texts {
			for _, m := range placeholder.FindAllStringSubmatch(t, -1) {
				root, _, _ := strings.Cut(m[1], ".")
				if root == "env" || seen[root] {
					continue
				}
				seen[root] = true
				props[root] = map[string]any{"type": "string"}
				required = append(required, root)
			}
		}
	}
	sort.Strings(required)
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	b, _ := json.Marshal(schema)
	return b
}
