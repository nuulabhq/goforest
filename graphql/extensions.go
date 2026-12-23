package graphql

import (
	"time"

	"github.com/nuulabhq/goforest"
)

/* ───────────────────────── Custom Directives ───────────────────────── */

// DirectiveFunc transforms or wraps field execution when a custom directive
// (e.g. @upper, @mask, @default) is applied to a field in a query or schema.
type DirectiveFunc func(ctx *forest.Ctx, args map[string]any, next func() (any, error)) (any, error)

// RegisterDirective registers a custom runtime GraphQL field directive
// (emitted in SDL as `directive @<name> on FIELD`).
func (s *Schema) RegisterDirective(name string, fn DirectiveFunc) *Schema {
	if name == "" || fn == nil {
		return s
	}
	s.mu.Lock()
	s.directives[name] = fn
	s.mu.Unlock()
	return s
}

/* ───────────────────────── Field Middleware ───────────────────────── */

// FieldInfo describes the field currently being resolved for FieldMiddleware.
type FieldInfo struct {
	ParentType string
	FieldName  string
	Path       []any
	Args       map[string]any
}

// FieldMiddleware wraps GraphQL field resolution (NestJS FieldMiddleware style).
type FieldMiddleware func(ctx *forest.Ctx, info FieldInfo, next func() (any, error)) (any, error)

// UseFieldMiddleware registers global field middleware across all resolved fields.
func (s *Schema) UseFieldMiddleware(mw ...FieldMiddleware) *Schema {
	s.mu.Lock()
	s.fieldMiddleware = append(s.fieldMiddleware, mw...)
	s.mu.Unlock()
	return s
}

// WithFieldMiddleware attaches field middleware to a specific Query, Mutation,
// Subscription, or FieldResolver.
func WithFieldMiddleware(mw ...FieldMiddleware) FieldOption {
	return func(f *fieldDef) { f.middleware = append(f.middleware, mw...) }
}

/* ───────────────────────── Plugins (Lifecycle Hooks) ───────────────────────── */

// Plugin hooks into the GraphQL request lifecycle (NestJS / Apollo Plugin style).
// Embed BasePlugin to implement only the hooks you need.
type Plugin interface {
	OnRequest(ctx *forest.Ctx, req *Request) error
	OnParse(ctx *forest.Ctx, doc *Document)
	OnValidate(ctx *forest.Ctx, op *OperationDef, err *Error)
	OnExecute(ctx *forest.Ctx, op *OperationDef)
	OnError(ctx *forest.Ctx, errs []*Error)
	WillSendResponse(ctx *forest.Ctx, resp *Response)
}

// BasePlugin provides no-op implementations of every Plugin lifecycle hook.
type BasePlugin struct{}

func (BasePlugin) OnRequest(*forest.Ctx, *Request) error      { return nil }
func (BasePlugin) OnParse(*forest.Ctx, *Document)             {}
func (BasePlugin) OnValidate(*forest.Ctx, *OperationDef, *Error) {}
func (BasePlugin) OnExecute(*forest.Ctx, *OperationDef)       {}
func (BasePlugin) OnError(*forest.Ctx, []*Error)              {}
func (BasePlugin) WillSendResponse(*forest.Ctx, *Response)    {}

// UsePlugins registers lifecycle Plugins on the GraphQL Schema.
func (s *Schema) UsePlugins(plugins ...Plugin) *Schema {
	s.mu.Lock()
	s.plugins = append(s.plugins, plugins...)
	s.mu.Unlock()
	return s
}

// TimingPlugin is a built-in Plugin that attaches execution duration to Response.Extensions["timing"].
type TimingPlugin struct {
	BasePlugin
}

const timingStartKey = "forest.graphql.plugin.timing_start"

func (TimingPlugin) OnRequest(ctx *forest.Ctx, _ *Request) error {
	if ctx != nil {
		ctx.Set(timingStartKey, time.Now())
	}
	return nil
}

func (TimingPlugin) WillSendResponse(ctx *forest.Ctx, resp *Response) {
	if ctx == nil || resp == nil {
		return
	}
	if start, ok := forest.GetAs[time.Time](ctx, timingStartKey); ok {
		if resp.Extensions == nil {
			resp.Extensions = make(map[string]any)
		}
		resp.Extensions["timing"] = map[string]any{
			"duration_ms": float64(time.Since(start).Microseconds()) / 1000.0,
		}
	}
}
