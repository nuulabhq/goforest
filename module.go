package forest

import (
	"context"
	"fmt"
	"reflect"
)

// OnModuleInit is invoked after all providers in the application are wired
// and before the HTTP server starts accepting requests.
type OnModuleInit interface {
	OnModuleInit(ctx context.Context) error
}

// OnAppBootstrap is invoked after all OnModuleInit hooks have succeeded.
type OnAppBootstrap interface {
	OnAppBootstrap(ctx context.Context) error
}

// BeforeShutdown is invoked when a shutdown signal arrives, before draining
// HTTP connections.
type BeforeShutdown interface {
	BeforeShutdown(ctx context.Context) error
}

// OnModuleDestroy is invoked during graceful shutdown in reverse initialization order.
type OnModuleDestroy interface {
	OnModuleDestroy(ctx context.Context) error
}

// OnAppShutdown is invoked at the very end of graceful shutdown after all
// connections have closed and OnModuleDestroy hooks have completed.
type OnAppShutdown interface {
	OnAppShutdown(ctx context.Context, signal string) error
}

// Controller registers HTTP routes on a Router (NestJS Controller equivalent).
type Controller interface {
	Routes(r *Router)
}

// ControllerFunc adapts a plain function into a Controller.
type ControllerFunc func(r *Router)

// Routes invokes the controller function.
func (f ControllerFunc) Routes(r *Router) { f(r) }

// PrefixedController is an optional interface a Controller may implement to
// mount all of its routes under a base path (e.g. "/users").
type PrefixedController interface {
	Controller
	Prefix() string
}

// Module encapsulates related controllers, providers, imports, exports,
// middleware, guards, interceptors, pipes, exception filters, and lifecycle hooks.
type Module struct {
	name             string
	global           bool
	skipGlobalPrefix bool
	prefix           string
	imports     []*Module
	providers   []ProviderDef
	controllers []any
	exports     []reflect.Type
	pipeline    pipelineConfig

	onInit        []func(ctx context.Context, c *Container) error
	onBootstrap   []func(ctx context.Context, c *Container) error
	onShutdown    []func(ctx context.Context, c *Container) error
	onDestroy     []func(ctx context.Context, c *Container) error
	onAppShutdown []func(ctx context.Context, c *Container, signal string) error
}

// NewModule creates a new named Forest Module.
func NewModule(name string) *Module {
	return &Module{name: name}
}

// Name returns the module's name.
func (m *Module) Name() string { return m.name }

// Global marks this module as globally visible across the application.
func (m *Module) Global() *Module {
	m.global = true
	return m
}

// SkipGlobalPrefix prevents App's WithGlobalPrefix from being prepended to
// routes registered by controllers in this module (ideal for /metrics, /mcp, /webhooks).
func (m *Module) SkipGlobalPrefix() *Module {
	m.skipGlobalPrefix = true
	return m
}

// Prefix mounts all controllers in this module under a shared URL prefix.
func (m *Module) Prefix(prefix string) *Module {
	m.prefix = prefix
	return m
}

// Imports declares child modules that this module depends on.
func (m *Module) Imports(mods ...*Module) *Module {
	for _, mod := range mods {
		if mod != nil {
			m.imports = append(m.imports, mod)
		}
	}
	return m
}

// Providers registers dependency providers (Provider, Value, Factory, ScopedProvider, Bind).
func (m *Module) Providers(defs ...ProviderDef) *Module {
	m.providers = append(m.providers, defs...)
	return m
}

// Controllers registers one or more controllers. Each entry can be either a
// Controller instance or a constructor function returning (Controller) or (Controller, error)
// whose dependencies are auto-wired from the DI container.
func (m *Module) Controllers(ctrls ...any) *Module {
	m.controllers = append(m.controllers, ctrls...)
	return m
}

// Exports declares provider types exported by this module.
func (m *Module) Exports(types ...reflect.Type) *Module {
	m.exports = append(m.exports, types...)
	return m
}

// Middleware attaches module-scoped middleware to all controllers in this module.
func (m *Module) Middleware(mw ...Middleware) *Module {
	m.pipeline.middleware = append(m.pipeline.middleware, mw...)
	return m
}

// Guards attaches module-scoped guards to all controllers in this module.
func (m *Module) Guards(guards ...Guard) *Module {
	m.pipeline.guards = append(m.pipeline.guards, guards...)
	return m
}

// Interceptors attaches module-scoped interceptors to all controllers in this module.
func (m *Module) Interceptors(interceptors ...Interceptor) *Module {
	m.pipeline.interceptors = append(m.pipeline.interceptors, interceptors...)
	return m
}

// Pipes attaches module-scoped validation/transformation pipes to all controllers in this module.
func (m *Module) Pipes(pipes ...Pipe) *Module {
	m.pipeline.pipes = append(m.pipeline.pipes, pipes...)
	return m
}

// Filters attaches module-scoped exception filters to all controllers in this module.
func (m *Module) Filters(filters ...ExceptionFilter) *Module {
	m.pipeline.filters = append(m.pipeline.filters, filters...)
	return m
}

// OnInit registers a module initialization hook.
func (m *Module) OnInit(fn func(ctx context.Context, c *Container) error) *Module {
	m.onInit = append(m.onInit, fn)
	return m
}

// OnBootstrap registers an application bootstrap hook.
func (m *Module) OnBootstrap(fn func(ctx context.Context, c *Container) error) *Module {
	m.onBootstrap = append(m.onBootstrap, fn)
	return m
}

// OnShutdown registers a hook run before HTTP draining begins.
func (m *Module) OnShutdown(fn func(ctx context.Context, c *Container) error) *Module {
	m.onShutdown = append(m.onShutdown, fn)
	return m
}

// OnDestroy registers a cleanup hook run during shutdown in reverse module order.
func (m *Module) OnDestroy(fn func(ctx context.Context, c *Container) error) *Module {
	m.onDestroy = append(m.onDestroy, fn)
	return m
}

// OnAppShutdown registers a final shutdown hook run after connections close and
// OnDestroy hooks complete, receiving the termination signal name if any.
func (m *Module) OnAppShutdown(fn func(ctx context.Context, c *Container, signal string) error) *Module {
	m.onAppShutdown = append(m.onAppShutdown, fn)
	return m
}

// flattenModules collects modules in post-order (dependencies before dependents),
// deduplicating shared module pointers while detecting module import cycles.
func flattenModules(roots []*Module) ([]*Module, error) {
	var ordered []*Module
	state := make(map[*Module]int) // 0=unvisited, 1=visiting, 2=visited

	var visit func(m *Module, stack []string) error
	visit = func(m *Module, stack []string) error {
		if m == nil {
			return nil
		}
		if state[m] == 2 {
			return nil
		}
		if state[m] == 1 {
			return fmt.Errorf("forest: circular module import detected involving %q", m.name)
		}
		state[m] = 1
		nextStack := append(stack, m.name)
		for _, imp := range m.imports {
			if err := visit(imp, nextStack); err != nil {
				return err
			}
		}
		state[m] = 2
		ordered = append(ordered, m)
		return nil
	}

	for _, r := range roots {
		if err := visit(r, nil); err != nil {
			return nil, err
		}
	}
	return ordered, nil
}
