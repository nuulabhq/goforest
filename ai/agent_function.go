package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/tools"
)

// ErrToolForbidden is returned when a Forest Guard or scope check rejects an
// AgentFunction invocation.
var ErrToolForbidden = errors.New("ai: tool execution forbidden")

type forestCtxKey struct{}
type userCtxKey struct{}
type scopesCtxKey struct{}

// WithForestContext attaches an active *forest.Ctx to ctx so AgentFunction tools
// execute through Forest Guards with the real HTTP request, headers, and user.
func WithForestContext(ctx context.Context, fc *forest.Ctx) context.Context {
	return context.WithValue(ctx, forestCtxKey{}, fc)
}

// ForestContextFrom extracts the *forest.Ctx attached by WithForestContext, if any.
func ForestContextFrom(ctx context.Context) *forest.Ctx {
	if ctx == nil {
		return nil
	}
	fc, _ := ctx.Value(forestCtxKey{}).(*forest.Ctx)
	return fc
}

// WithUser attaches an authenticated user principal to ctx for guarded AgentFunctions.
func WithUser(ctx context.Context, user any) context.Context {
	return context.WithValue(ctx, userCtxKey{}, user)
}

// UserFrom extracts the authenticated user principal from ctx (falling back to
// forest.Ctx local "user" if WithForestContext was used).
func UserFrom(ctx context.Context) any {
	if ctx == nil {
		return nil
	}
	if u := ctx.Value(userCtxKey{}); u != nil {
		return u
	}
	if fc := ForestContextFrom(ctx); fc != nil {
		if u, ok := fc.Get("user"); ok {
			return u
		}
	}
	return nil
}

// WithScopes attaches granted permission scopes to ctx for AgentFunction scope checks.
func WithScopes(ctx context.Context, scopes ...string) context.Context {
	cp := append([]string(nil), scopes...)
	return context.WithValue(ctx, scopesCtxKey{}, cp)
}

// ScopesFrom extracts granted permission scopes from ctx.
func ScopesFrom(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(scopesCtxKey{}).([]string)
	return s
}

// ToolInterceptor wraps an AgentFunction execution (for logging, audit trails,
// caching, or input/output sanitization).
type ToolInterceptor func(ctx context.Context, toolName string, rawArgs string, next func(context.Context) (any, error)) (any, error)

// AgentFuncOption configures an AgentFunction tool definition.
type AgentFuncOption func(*agentFuncConfig)

type agentFuncConfig struct {
	guards       []forest.Guard
	interceptors []ToolInterceptor
	scopes       []string
	readOnly     bool
	destructive  bool
}

// WithToolGuards attaches Forest HTTP Guards to an AgentFunction so LLM tool calls
// pass through the exact same auth/RBAC/policy guards as HTTP routes.
func WithToolGuards(guards ...forest.Guard) AgentFuncOption {
	return func(c *agentFuncConfig) { c.guards = append(c.guards, guards...) }
}

// WithToolInterceptors attaches interceptors around an AgentFunction invocation.
func WithToolInterceptors(interceptors ...ToolInterceptor) AgentFuncOption {
	return func(c *agentFuncConfig) { c.interceptors = append(c.interceptors, interceptors...) }
}

// WithToolScopes requires all listed scopes (via ai.WithScopes) before the tool executes.
func WithToolScopes(scopes ...string) AgentFuncOption {
	return func(c *agentFuncConfig) { c.scopes = append(c.scopes, scopes...) }
}

// ToolReadOnly marks the AgentFunction as read-only (useful when dual-exporting to MCP).
func ToolReadOnly() AgentFuncOption {
	return func(c *agentFuncConfig) { c.readOnly = true }
}

// ToolDestructive marks the AgentFunction as potentially destructive.
func ToolDestructive() AgentFuncOption {
	return func(c *agentFuncConfig) { c.destructive = true }
}

// AgentTool wraps a typed, Forest-guarded function that can be registered in both
// an ai ToolLoopAgent (*tools.Registry) and an MCP server (srv.AddForestTool(at.AsTool())).
type AgentTool struct {
	Name        string
	Description string
	ReadOnly    bool
	Destructive bool
	Scopes      []string
	tool        *tools.Tool
}

// AsTool returns the underlying *tools.Tool for registration in a *tools.Registry
// or export to an MCP server via srv.AddForestTool(at.AsTool()).
func (a *AgentTool) AsTool() *tools.Tool {
	if a == nil {
		return nil
	}
	return a.tool
}

type validatable interface {
	Validate() error
}

// AgentFunction turns a typed Go function (typically a method on a Forest service)
// into a guarded, schema-validated AgentTool usable by both AI agents and MCP servers.
//
// Input JSON schema is inferred from In (respecting `json`, `description`, and `enum`
// struct tags). If In implements `Validate() error`, validation runs automatically
// before fn is invoked. Attached Forest Guards run with the caller's *forest.Ctx
// (or a synthetic *forest.Ctx populated with ai.UserFrom(ctx)).
func AgentFunction[In, Out any](
	name, description string,
	fn func(ctx context.Context, in In) (Out, error),
	opts ...AgentFuncOption,
) *AgentTool {
	cfg := &agentFuncConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}

	var zeroIn In
	rawSchema := BuildJSONSchema(reflect.TypeOf(zeroIn))
	var toolSchema tools.Schema
	if b, err := json.Marshal(rawSchema); err == nil {
		_ = json.Unmarshal(b, &toolSchema)
	}
	if toolSchema.Type == "" {
		toolSchema.Type = "object"
	}

	execute := func(ctx context.Context, rawArgs string) (string, error) {
		if len(cfg.scopes) > 0 {
			granted := ScopesFrom(ctx)
			for _, req := range cfg.scopes {
				if !slices.Contains(granted, req) {
					return "", fmt.Errorf("%w: missing required scope %q", ErrToolForbidden, req)
				}
			}
		}

		if len(cfg.guards) > 0 {
			fc := ForestContextFrom(ctx)
			if fc == nil {
				req := httptest.NewRequest(http.MethodPost, "/ai/tools/"+name, nil).WithContext(ctx)
				fc = forest.NewCtx(httptest.NewRecorder(), req)
				if u := UserFrom(ctx); u != nil {
					fc.Set("user", u)
				}
			}
			fc.Set("ai.tool", name)
			for _, g := range cfg.guards {
				if g == nil {
					continue
				}
				ok, err := g.CanActivate(fc)
				if err != nil {
					return "", fmt.Errorf("%w: %v", ErrToolForbidden, err)
				}
				if !ok {
					return "", fmt.Errorf("%w: guard rejected tool %q", ErrToolForbidden, name)
				}
			}
		}

		var in In
		trimmed := rawArgs
		if trimmed == "" {
			trimmed = "{}"
		}
		if err := json.Unmarshal([]byte(trimmed), &in); err != nil {
			return "", fmt.Errorf("ai: invalid arguments for tool %q: %w", name, err)
		}
		if v, ok := any(in).(validatable); ok {
			if err := v.Validate(); err != nil {
				return "", fmt.Errorf("ai: validation failed for tool %q: %w", name, err)
			}
		} else if v, ok := any(&in).(validatable); ok {
			if err := v.Validate(); err != nil {
				return "", fmt.Errorf("ai: validation failed for tool %q: %w", name, err)
			}
		}

		final := func(c context.Context) (any, error) {
			return fn(c, in)
		}
		out, err := runToolInterceptors(ctx, name, rawArgs, cfg.interceptors, final)
		if err != nil {
			return "", err
		}
		if s, ok := out.(string); ok {
			return s, nil
		}
		b, err := json.Marshal(out)
		if err != nil {
			return "", fmt.Errorf("ai: marshal tool %q output: %w", name, err)
		}
		return string(b), nil
	}

	return &AgentTool{
		Name:        name,
		Description: description,
		ReadOnly:    cfg.readOnly,
		Destructive: cfg.destructive,
		Scopes:      append([]string(nil), cfg.scopes...),
		tool: &tools.Tool{
			Name:        name,
			Description: description,
			Parameters:  toolSchema,
			Execute:     execute,
		},
	}
}

// RegisterAgentTools registers one or more AgentTools onto a *tools.Registry.
func RegisterAgentTools(reg *tools.Registry, ats ...*AgentTool) {
	if reg == nil {
		return
	}
	for _, at := range ats {
		if at != nil && at.tool != nil {
			reg.Register(at.tool)
		}
	}
}

func runToolInterceptors(
	ctx context.Context,
	toolName, rawArgs string,
	interceptors []ToolInterceptor,
	final func(context.Context) (any, error),
) (any, error) {
	if len(interceptors) == 0 {
		return final(ctx)
	}
	idx := 0
	var next func(context.Context) (any, error)
	next = func(c context.Context) (any, error) {
		for idx < len(interceptors) && interceptors[idx] == nil {
			idx++
		}
		if idx >= len(interceptors) {
			return final(c)
		}
		ic := interceptors[idx]
		idx++
		return ic(c, toolName, rawArgs, next)
	}
	return next(ctx)
}
