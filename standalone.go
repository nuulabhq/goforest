package forest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"reflect"
	"sync"
	"syscall"
)

// ErrModuleNotFound is returned by App.Select when no module matches the name.
var ErrModuleNotFound = errors.New("forest: module not found")

// ErrStrictModuleScope is returned when GetFrom(..., true) requests a provider
// not owned by the selected module.
var ErrStrictModuleScope = errors.New("forest: provider not registered in selected module")

// WithStandalone configures an App to run without mounting HTTP controllers,
// health endpoints, OpenAPI routes, or network listeners (NestJS Standalone
// Application equivalent). Ideal for CLI commands, CRON jobs, queue workers,
// and background daemons that reuse the full Forest DI container and lifecycle.
func WithStandalone(enabled bool) Option {
	return func(a *App) {
		a.standalone = enabled
		if enabled {
			a.healthEnabled = false
		}
	}
}

// CreateApplicationContext creates, initializes, and bootstraps a standalone
// headless Forest application without starting an HTTP server or mounting HTTP
// routes (NestJS NestFactory.createApplicationContext equivalent).
//
// Always call app.Close(ctx) when finished to trigger shutdown lifecycle hooks.
func CreateApplicationContext(ctx context.Context, rootModules []*Module, opts ...Option) (*App, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	allOpts := append([]Option{WithStandalone(true)}, opts...)
	app := New(rootModules, allOpts...)
	if err := app.Bootstrap(ctx); err != nil {
		return nil, err
	}
	return app, nil
}

// IsStandalone reports whether the app was created in headless standalone mode.
func (a *App) IsStandalone() bool { return a.standalone }

// IsShuttingDown reports whether graceful shutdown has started.
func (a *App) IsShuttingDown() bool { return a.shuttingDown.Load() }

// RunStandalone bootstraps a headless application, blocks until ctx is cancelled,
// and then performs graceful shutdown invoking BeforeShutdown, OnModuleDestroy,
// and OnAppShutdown hooks.
func (a *App) RunStandalone(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := a.Bootstrap(ctx); err != nil {
		return err
	}
	a.logger.Info("forest standalone application started",
		"app", a.name,
		"version", a.version,
		"modules", len(a.orderedMods),
	)
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
	defer cancel()
	return a.CloseWithSignal(shutdownCtx, "context.Canceled")
}

// RunStandaloneSignals bootstraps a headless application, blocks until SIGINT or
// SIGTERM is received, and shuts down gracefully propagating the signal name to
// OnAppShutdown hooks.
func (a *App) RunStandaloneSignals() error {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := a.Bootstrap(ctx); err != nil {
		return err
	}
	a.logger.Info("forest standalone application started",
		"app", a.name,
		"version", a.version,
		"modules", len(a.orderedMods),
	)

	sig := <-sigCh
	a.logger.Info("forest standalone shutting down gracefully", "signal", sig.String())
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
	defer shutdownCancel()
	return a.CloseWithSignal(shutdownCtx, sig.String())
}

/* ───────────────────────── ModuleRef & Strict Selection ───────────────────────── */

// ModuleRef provides programmatic access to the DI container scoped to a specific
// module (NestJS ModuleRef & app.select(Mod).get(Token, { strict: true }) equivalent).
type ModuleRef struct {
	app        *App
	moduleName string
	container  *Container
	owned      map[reflect.Type]bool
	module     *Module
	imports    map[*Module]bool
	exports    map[reflect.Type]bool
}

// ModuleName returns the name of the module this reference represents ("" for root).
func (m *ModuleRef) ModuleName() string { return m.moduleName }

// Container returns the underlying DI container.
func (m *ModuleRef) Container() *Container { return m.container }

// HasOwn reports whether type t was directly registered by this module.
func (m *ModuleRef) HasOwn(t reflect.Type) bool {
	if m == nil || len(m.owned) == 0 {
		return false
	}
	return m.owned[t]
}

// Select navigates the application's module graph and returns a *ModuleRef for
// the named module, enabling strict-context provider resolution via GetFrom.
func (a *App) Select(moduleName string) (*ModuleRef, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ref, ok := a.moduleRefs[moduleName]; ok {
		return ref, nil
	}
	return nil, fmt.Errorf("%w: %q", ErrModuleNotFound, moduleName)
}

// MustSelect is like Select but panics if the module is not found.
func (a *App) MustSelect(moduleName string) *ModuleRef {
	ref, err := a.Select(moduleName)
	if err != nil {
		panic(err)
	}
	return ref
}

// GetFrom retrieves a provider of type T from a *ModuleRef.
// When strict is true, T must have been directly registered by the selected module
// (matching NestJS `app.select(Mod).get(Token, { strict: true })`).
func GetFrom[T any](ref *ModuleRef, strict ...bool) (T, error) {
	var zero T
	if ref == nil || ref.container == nil {
		return zero, errors.New("forest: nil ModuleRef")
	}
	isStrict := len(strict) > 0 && strict[0]
	if isStrict && ref.moduleName != "" {
		t := TypeOf[T]()
		if !ref.owned[t] {
			return zero, fmt.Errorf("%w: %v in module %q", ErrStrictModuleScope, t, ref.moduleName)
		}
	}
	return Resolve[T](ref.container)
}

// ResolveScopedFrom creates a fresh request-scoped child container from ref and
// resolves T (ideal for resolving Request-scoped or Transient providers in
// standalone jobs, CLI tasks, or background workers).
func ResolveScopedFrom[T any](ref *ModuleRef) (T, error) {
	var zero T
	if ref == nil || ref.container == nil {
		return zero, errors.New("forest: nil ModuleRef")
	}
	child := ref.container.Child()
	return Resolve[T](child)
}

// CreateFrom dynamically instantiates a constructor function ctor (not necessarily
// registered in DI) by resolving its parameter dependencies from ref's container
// (NestJS `moduleRef.create(MyClass)` equivalent).
func CreateFrom[T any](ref *ModuleRef, ctor any) (T, error) {
	var zero T
	if ref == nil || ref.container == nil {
		return zero, errors.New("forest: nil ModuleRef")
	}
	if ctor == nil {
		return zero, errors.New("forest: nil constructor passed to CreateFrom")
	}
	def := Provider(ctor)
	inst, err := def.build(ref.container, nil)
	if err != nil {
		return zero, err
	}
	typed, ok := inst.(T)
	if !ok {
		return zero, fmt.Errorf("forest: CreateFrom constructor returned %T, expected %v", inst, TypeOf[T]())
	}
	return typed, nil
}

/* ───────────────────────── LazyModuleLoader ───────────────────────── */

// LazyModuleLoader loads Forest modules on demand after application startup
// (NestJS LazyModuleLoader equivalent), reducing cold-start times in serverless
// functions, CLI subcommands, and multi-purpose workers.
type LazyModuleLoader struct {
	app *App
	mu  sync.Mutex
}

// Load lazily loads the module returned by loader (along with any unmounted
// imported modules), registers its providers, resolves singletons, runs its
// OnModuleInit and OnAppBootstrap hooks, and returns a *ModuleRef for it.
// Calling Load for an already-loaded module name returns the cached *ModuleRef.
func (l *LazyModuleLoader) Load(ctx context.Context, loader func() *Module) (*ModuleRef, error) {
	if l == nil || l.app == nil {
		return nil, errors.New("forest: LazyModuleLoader is not attached to an App")
	}
	if loader == nil {
		return nil, errors.New("forest: nil module loader function")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	mod := loader()
	if mod == nil {
		return nil, errors.New("forest: module loader returned nil")
	}

	// Return cached ModuleRef if already loaded.
	l.app.mu.Lock()
	if existing, ok := l.app.moduleRefs[mod.name]; ok {
		l.app.mu.Unlock()
		if l.app.strictModules && existing.module != mod {
			return nil, fmt.Errorf("forest: duplicate module name %q", mod.name)
		}
		return existing, nil
	}
	l.app.mu.Unlock()

	ordered, err := flattenModules([]*Module{mod})
	if err != nil {
		return nil, err
	}

	var newlyAdded []*Module
	l.app.mu.Lock()
	if l.app.strictModules {
		all := append(append([]*Module(nil), l.app.orderedMods...), ordered...)
		if err := validateModules(all); err != nil {
			l.app.mu.Unlock()
			return nil, err
		}
	}
	for _, m := range ordered {
		if _, exists := l.app.moduleRefs[m.name]; exists {
			continue
		}
		l.app.registerModule(m)
		l.app.orderedMods = append(l.app.orderedMods, m)
		newlyAdded = append(newlyAdded, m)
	}
	targetRef := l.app.moduleRefs[mod.name]
	l.app.mu.Unlock()

	if err := l.app.container.ResolveAll(); err != nil {
		return nil, fmt.Errorf("forest: lazy module %q DI resolution failed: %w", mod.name, err)
	}

	for _, m := range newlyAdded {
		for _, fn := range m.onInit {
			if err := fn(ctx, l.app.moduleContainer(m)); err != nil {
				return nil, fmt.Errorf("forest: lazy module %q OnInit failed: %w", m.name, err)
			}
		}
		for _, fn := range m.onBootstrap {
			if err := fn(ctx, l.app.moduleContainer(m)); err != nil {
				return nil, fmt.Errorf("forest: lazy module %q OnBootstrap failed: %w", m.name, err)
			}
		}
	}

	return targetRef, nil
}
