// Package plugin binds a reviewed manifest to typed Go operations. Configure
// bindings at startup, then mount the HTTP module, register AI tools, and/or
// register MCP tools explicitly. Public surfaces are independent. In-process
// handlers have the same privileges as application code.
package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/plugin/manifest"
	"github.com/nuulabhq/goforest/version"
)

// Invocation identifies an individual call. Input is a private copy of the
// JSON arguments. An approval should cover this action, these exact arguments,
// and the verified caller in ctx. Never derive permission from Input.
type Invocation struct {
	Plugin     string
	Action     string
	Transport  string // rest, ai, mcp, or local
	Permission string
	Input      json.RawMessage
	Request    *forest.Ctx // only present on REST calls
}

// Options supplies host policy. Authorize runs on every call if set and is
// mandatory for actions declaring a permission. Approve runs on actions marked
// for approval, after input validation and authorization. Return nil to allow.
// Use the authenticated request, application context or mcp.FromContext(ctx).
type Options struct {
	Authorize func(context.Context, Invocation) error
	Approve   func(context.Context, Invocation) error
}

var (
	ErrForbidden        = errors.New("plugin: permission denied")
	ErrApprovalRequired = errors.New("plugin: approval required")
	ErrInvalidInput     = errors.New("plugin: invalid input")
	ErrInvalidOutput    = errors.New("plugin: invalid output")
)

// Plugin is an application-scoped set of actions. Complete binding before
// serving calls. Handlers and policy callbacks must be concurrency-safe.
type Plugin struct {
	id      string
	options Options
	actions []action
}

type action struct {
	manifest.Action
	prepare func(json.RawMessage) (invoke, error)
}

type invoke func(context.Context) (json.RawMessage, error)

// Load parses an embedded forest.plugin.json document without running code.
func Load(data []byte, opts Options) (*Plugin, error) {
	m, err := manifest.Parse(data)
	if err != nil {
		return nil, err
	}
	return New(m, opts)
}

// New checks compatibility and snapshots the contract so later edits to the
// original manifest cannot change an installed operation's policy or schema.
func New(m manifest.Manifest, opts Options) (*Plugin, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if err := m.Compatible("v" + version.Dependency()); err != nil {
		return nil, err
	}
	p := &Plugin{id: m.ID, options: opts}
	for _, a := range m.Actions {
		a.Input, a.Output = maps.Clone(a.Input), maps.Clone(a.Output)
		p.actions = append(p.actions, action{Action: a})
	}
	return p, nil
}

func (p *Plugin) lookup(name string) (*action, error) {
	for i := range p.actions {
		if p.actions[i].Name == name {
			return &p.actions[i], nil
		}
	}
	return nil, fmt.Errorf("plugin %s: undeclared action %q", p.id, name)
}

// Bind connects one declared action to its implementation. In and Out must be
// structs with JSON field names and scalar types matching the manifest. Forest
// validation tags and Validate methods run before approval and execution.
func Bind[In, Out any](p *Plugin, name string, handler func(context.Context, In) (Out, error)) error {
	if p == nil || handler == nil {
		return errors.New("plugin: plugin and handler required")
	}
	a, err := p.lookup(name)
	if err != nil {
		return err
	}
	if a.prepare != nil {
		return fmt.Errorf("plugin %s: duplicate binding for %s", p.id, name)
	}
	if err := checkType(reflect.TypeFor[In](), a.Input); err != nil {
		return fmt.Errorf("plugin %s: %s input: %w", p.id, name, err)
	}
	if err := checkType(reflect.TypeFor[Out](), a.Output); err != nil {
		return fmt.Errorf("plugin %s: %s output: %w", p.id, name, err)
	}
	a.prepare = func(raw json.RawMessage) (invoke, error) {
		var in In
		if json.Unmarshal(raw, &in) != nil || forest.Validate(&in) != nil {
			return nil, ErrInvalidInput
		}
		return func(ctx context.Context) (json.RawMessage, error) {
			out, err := handler(ctx, in)
			if err != nil {
				return nil, err
			}
			return json.Marshal(out)
		}, nil
	}
	return nil
}

// BindMCP uses a host-managed MCP connection (stdio or HTTP) to implement only
// MCP actions named in this manifest. Provide the connection explicitly and
// close it on shutdown. No other advertised tools are discovered or imported.
// A separate process still needs appropriate OS permissions or isolation.
func (p *Plugin) BindMCP(client *mcp.Client) error {
	if client == nil {
		return errors.New("plugin: MCP client required")
	}
	for _, a := range p.actions {
		if a.MCP && a.prepare != nil {
			return fmt.Errorf("plugin %s: duplicate binding for %s", p.id, a.Name)
		}
	}
	provider := client.Provider()
	for i := range p.actions {
		a := &p.actions[i]
		if a.MCP {
			name := manifest.ToolName(p.id, a.Name)
			a.prepare = func(raw json.RawMessage) (invoke, error) {
				return func(ctx context.Context) (json.RawMessage, error) {
					return provider.Call(ctx, name, raw)
				}, nil
			}
		}
	}
	return nil
}

// Call invokes a declared action locally, for example from an application
// command or worker. The same input checks and host policies apply.
func (p *Plugin) Call(ctx context.Context, name string, input json.RawMessage) (json.RawMessage, error) {
	a, err := p.lookup(name)
	if err != nil {
		return nil, err
	}
	return p.call(ctx, a, "local", nil, input)
}

func (p *Plugin) call(ctx context.Context, a *action, transport string, req *forest.Ctx, raw json.RawMessage) (json.RawMessage, error) {
	if a.prepare == nil {
		return nil, fmt.Errorf("plugin %s: missing binding for %s", p.id, a.Name)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validObject(raw, a.Input) {
		return nil, ErrInvalidInput
	}
	invocation := func() Invocation {
		return Invocation{Plugin: p.id, Action: a.Name, Transport: transport,
			Permission: a.Permission, Request: req, Input: slices.Clone(raw)}
	}
	if authorize := p.options.Authorize; authorize != nil {
		if authorize(ctx, invocation()) != nil {
			return nil, ErrForbidden
		}
	} else if a.Permission != "" {
		return nil, ErrForbidden
	}
	run, err := a.prepare(raw)
	if err != nil {
		return nil, err
	}
	if a.Approval && (p.options.Approve == nil || p.options.Approve(ctx, invocation()) != nil) {
		return nil, ErrApprovalRequired
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out, err := run(ctx)
	if err != nil {
		return nil, err
	}
	if !validObject(out, a.Output) {
		return nil, ErrInvalidOutput
	}
	return out, nil
}
