package workflowkit

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"sync"
)

// Action is something an end user can add to a workflow. The developer
// defines it; end users configure its inputs in the editor.
type Action struct {
	// Kind identifies the action ("send_email"). Lowercase letters, digits,
	// '_', '.', '-' and '/'.
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Category groups the action in the editor's palette ("Messaging").
	Category string `json:"category,omitempty"`
	// Icon is an icon name from the editor's set (mail, message, webhook,
	// database, user, clock, bolt, code, globe, file, bell, tag, chart,
	// sparkles, credit-card, slack), an https URL or an inline <svg>.
	Icon string `json:"icon,omitempty"`
	// Input is the JSON Schema (type object) of the action's inputs. The
	// editor builds the inspector form from it.
	Input Schema `json:"input_schema,omitempty"`
	// Output is the JSON Schema of the result, used for autocomplete of
	// {{steps.<id>.output...}} and validation of references.
	Output Schema `json:"output_schema,omitempty"`
	// Retry and Timeout are defaults for nodes of this action that don't set their own.
	Retry   *RetryConfig `json:"retry,omitempty"`
	Timeout string       `json:"timeout,omitempty"`

	// Handler runs the action in this process. Remote actions have no
	// Handler; they are invoked over HTTP (see Remote).
	Handler Handler `json:"-"`
	// Remote is set for actions served by a remote endpoint.
	Remote *RemoteEndpoint `json:"-"`
	// Source is "go" or "remote:<endpoint id>". Read-only.
	Source string `json:"source,omitempty"`
}

// Handler runs an action.
type Handler func(ctx context.Context, call *Call) (any, error)

// HandlerFunc adapts a function taking only the resolved inputs.
func HandlerFunc(fn func(ctx context.Context, input map[string]any) (any, error)) Handler {
	return func(ctx context.Context, call *Call) (any, error) { return fn(ctx, call.Input) }
}

// Call is what an action handler receives.
type Call struct {
	Kind  string         `json:"kind"`
	Input map[string]any `json:"input"` // inputs with templates resolved
	Event *Event         `json:"event,omitempty"`
	// Steps holds the outputs of the nodes that ran before, by node id.
	Steps map[string]any `json:"steps"`
	Run   CallRun        `json:"run"`
}

// CallRun identifies the run and node of a Call.
type CallRun struct {
	ID         string `json:"id"`
	WorkflowID string `json:"workflow_id"`
	TenantID   string `json:"tenant_id"`
	NodeID     string `json:"node_id"`
	Attempt    int    `json:"attempt"`
	Test       bool   `json:"test,omitempty"` // a test run started from the editor
}

var kindPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_./-]{0,127}$`)

// Registry holds the available actions and event types.
type Registry struct {
	mu      sync.RWMutex
	actions map[string]*Action
	events  map[string]*EventType
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{actions: map[string]*Action{}, events: map[string]*EventType{}}
}

// Register adds or replaces an action. It checks the kind, the schemas and
// that a handler or remote endpoint is set.
func (r *Registry) Register(a Action) error {
	if !kindPattern.MatchString(a.Kind) {
		return fmt.Errorf("workflowkit: invalid action kind %q (lowercase letters, digits, _ . - /)", a.Kind)
	}
	if a.Handler == nil && a.Remote == nil {
		return fmt.Errorf("workflowkit: action %q has no handler", a.Kind)
	}
	if a.Name == "" {
		a.Name = a.Kind
	}
	if a.Input == nil {
		a.Input = Schema{"type": "object", "properties": map[string]any{}}
	}
	if err := checkSchema(a.Input, "input_schema"); err != nil {
		return fmt.Errorf("workflowkit: action %q: %w", a.Kind, err)
	}
	if err := checkSchema(a.Output, "output_schema"); err != nil {
		return fmt.Errorf("workflowkit: action %q: %w", a.Kind, err)
	}
	if a.Timeout != "" {
		if _, err := ParseDuration(a.Timeout); err != nil {
			return fmt.Errorf("workflowkit: action %q: timeout: %w", a.Kind, err)
		}
	}
	if a.Source == "" {
		a.Source = "go"
		if a.Remote != nil {
			a.Source = "remote:" + a.Remote.ID
		}
	}
	r.mu.Lock()
	r.actions[a.Kind] = &a
	r.mu.Unlock()
	return nil
}

// MustRegister is Register that panics on error, for static definitions.
func (r *Registry) MustRegister(a Action) {
	if err := r.Register(a); err != nil {
		panic(err)
	}
}

// Unregister removes an action.
func (r *Registry) Unregister(kind string) {
	r.mu.Lock()
	delete(r.actions, kind)
	r.mu.Unlock()
}

// unregisterSource removes every action from a source ("remote:<id>").
func (r *Registry) unregisterSource(source string) {
	r.mu.Lock()
	for k, a := range r.actions {
		if a.Source == source {
			delete(r.actions, k)
		}
	}
	r.mu.Unlock()
}

// Get returns an action by kind.
func (r *Registry) Get(kind string) (*Action, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.actions[kind]
	return a, ok
}

// List returns the actions sorted by category, then name.
func (r *Registry) List() []Action {
	r.mu.RLock()
	out := make([]Action, 0, len(r.actions))
	for _, a := range r.actions {
		out = append(out, *a)
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Category != out[j].Category {
			return out[i].Category < out[j].Category
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Kind < out[j].Kind
	})
	return out
}

// RegisterEvent declares an event type, so the editor can offer it as a
// trigger and autocomplete {{event.data...}} from its schema.
func (r *Registry) RegisterEvent(e EventType) error {
	if e.Name == "" {
		return fmt.Errorf("workflowkit: event type needs a name")
	}
	if err := checkSchema(e.Schema, "schema"); err != nil {
		return fmt.Errorf("workflowkit: event %q: %w", e.Name, err)
	}
	r.mu.Lock()
	r.events[e.Name] = &e
	r.mu.Unlock()
	return nil
}

// Event returns a declared event type.
func (r *Registry) Event(name string) (*EventType, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.events[name]
	return e, ok
}

// Events lists declared event types by name.
func (r *Registry) Events() []EventType {
	r.mu.RLock()
	out := make([]EventType, 0, len(r.events))
	for _, e := range r.events {
		out = append(out, *e)
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
