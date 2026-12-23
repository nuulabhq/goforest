package toolhub

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/nuulabhq/goforest/tools"
)

// RegistryProvider exposes a Forest tool registry through the hub.
func RegistryProvider(name string, reg *tools.Registry) Provider {
	return &registryProvider{name: name, reg: reg}
}

type registryProvider struct {
	name string
	reg  *tools.Registry
}

func (p *registryProvider) Name() string { return p.name }

func (p *registryProvider) Tools(context.Context) ([]ProviderTool, error) {
	list := p.reg.List()
	out := make([]ProviderTool, 0, len(list))
	for _, t := range list {
		schema, err := SchemaJSON(t.Parameters)
		if err != nil {
			return nil, fmt.Errorf("tool %q: %w", t.Name, err)
		}
		out = append(out, ProviderTool{Name: t.Name, Description: t.Description, InputSchema: schema})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (p *registryProvider) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	t, ok := p.reg.Get(tool)
	if !ok {
		return nil, fmt.Errorf("%w: %s%s%s", ErrToolNotFound, p.name, Separator, tool)
	}
	out, err := t.Execute(ctx, string(args))
	if err != nil {
		return nil, err
	}
	return TextToJSON(out), nil
}

// SchemaJSON converts a Forest tool schema to a JSON Schema object, always
// with "type": "object" and a properties map as MCP requires.
func SchemaJSON(s tools.Schema) (json.RawMessage, error) {
	if s.Type == "" {
		s.Type = "object"
	}
	if s.Properties == nil {
		s.Properties = map[string]tools.Property{}
	}
	return json.Marshal(s)
}

// TextToJSON returns text unchanged when it is valid JSON, otherwise it
// encodes it as a JSON string.
func TextToJSON(text string) json.RawMessage {
	if json.Valid([]byte(text)) {
		return json.RawMessage(text)
	}
	b, _ := json.Marshal(text)
	return b
}

// Func is a tool backed by a Go function, for FuncProvider.
type Func struct {
	Name        string
	Description string
	InputSchema json.RawMessage
	ReadOnly    bool
	Destructive bool
	Handler     func(ctx context.Context, args json.RawMessage) (any, error)
}

// FuncProvider exposes Go functions as hub tools.
func FuncProvider(name string, funcs ...Func) Provider {
	m := make(map[string]Func, len(funcs))
	for _, f := range funcs {
		m[f.Name] = f
	}
	return &funcProvider{name: name, funcs: m}
}

type funcProvider struct {
	name  string
	funcs map[string]Func
}

func (p *funcProvider) Name() string { return p.name }

func (p *funcProvider) Tools(context.Context) ([]ProviderTool, error) {
	out := make([]ProviderTool, 0, len(p.funcs))
	for _, f := range p.funcs {
		schema := f.InputSchema
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, ProviderTool{Name: f.Name, Description: f.Description, InputSchema: schema, ReadOnly: f.ReadOnly, Destructive: f.Destructive})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (p *funcProvider) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	f, ok := p.funcs[tool]
	if !ok {
		return nil, fmt.Errorf("%w: %s%s%s", ErrToolNotFound, p.name, Separator, tool)
	}
	v, err := f.Handler(ctx, args)
	if err != nil {
		return nil, err
	}
	if raw, ok := v.(json.RawMessage); ok {
		return raw, nil
	}
	return json.Marshal(v)
}
