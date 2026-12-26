package forest

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
)

// Scope controls provider instance lifetime inside the DI container.
type Scope int

const (
	// ScopeSingleton creates one shared instance per application (default).
	ScopeSingleton Scope = iota
	// ScopeRequest creates a fresh instance per HTTP request via child container.
	ScopeRequest
	// ScopeTransient creates a fresh instance on every Resolve call.
	ScopeTransient
)

// ProviderDef declares a dependency registered into a Module or Container.
type ProviderDef struct {
	module   *ModuleRef
	provides reflect.Type
	scope    Scope
	build    func(c *Container, stack []reflect.Type) (any, error)
	aliasOf  reflect.Type
	name     string
}

// TypeOf returns the reflect.Type of T (works for both concrete and interface types).
func TypeOf[T any]() reflect.Type {
	return reflect.TypeOf((*T)(nil)).Elem()
}

// Provider registers a constructor function (e.g. NewUserService) using
// NestJS-style constructor injection. All parameter types are automatically
// resolved from the Container. The constructor must return either (T) or (T, error).
func Provider(ctor any) ProviderDef {
	return providerWithScope(ctor, ScopeSingleton)
}

// ScopedProvider registers a request-scoped constructor function.
func ScopedProvider(ctor any) ProviderDef {
	return providerWithScope(ctor, ScopeRequest)
}

// TransientProvider registers a transient constructor function.
func TransientProvider(ctor any) ProviderDef {
	return providerWithScope(ctor, ScopeTransient)
}

func providerWithScope(ctor any, scope Scope) ProviderDef {
	v := reflect.ValueOf(ctor)
	if !v.IsValid() || v.Kind() != reflect.Func {
		// Allow passing a pre-constructed value directly for ergonomics.
		t := reflect.TypeOf(ctor)
		return ProviderDef{
			provides: t,
			scope:    ScopeSingleton,
			name:     fmt.Sprintf("value(%v)", t),
			build: func(_ *Container, _ []reflect.Type) (any, error) {
				return ctor, nil
			},
		}
	}
	ft := v.Type()
	numOut := ft.NumOut()
	errType := TypeOf[error]()
	if numOut < 1 || numOut > 2 || (numOut == 2 && !ft.Out(1).Implements(errType)) {
		panic(fmt.Sprintf("forest: provider constructor %v must return (T) or (T, error)", ft))
	}
	outType := ft.Out(0)
	return ProviderDef{
		provides: outType,
		scope:    scope,
		name:     fmt.Sprintf("ctor(%v)", outType),
		build: func(c *Container, stack []reflect.Type) (any, error) {
			args := make([]reflect.Value, ft.NumIn())
			for i := 0; i < ft.NumIn(); i++ {
				paramType := ft.In(i)
				if paramType == reflect.TypeOf((*Container)(nil)) {
					args[i] = reflect.ValueOf(c)
					continue
				}
				dep, err := c.resolveType(paramType, stack)
				if err != nil {
					return nil, fmt.Errorf("while constructing %v (arg %d: %v): %w", outType, i, paramType, err)
				}
				if dep == nil {
					args[i] = reflect.Zero(paramType)
				} else {
					args[i] = reflect.ValueOf(dep)
				}
			}
			results := v.Call(args)
			if numOut == 2 && !results[1].IsNil() {
				return nil, results[1].Interface().(error)
			}
			return results[0].Interface(), nil
		},
	}
}

// Value registers a pre-constructed instance of type T.
func Value[T any](val T) ProviderDef {
	t := TypeOf[T]()
	return ProviderDef{
		provides: t,
		scope:    ScopeSingleton,
		name:     fmt.Sprintf("value(%v)", t),
		build: func(_ *Container, _ []reflect.Type) (any, error) {
			return val, nil
		},
	}
}

// Factory registers an explicit factory function for type T.
func Factory[T any](fn func(c *Container) (T, error)) ProviderDef {
	t := TypeOf[T]()
	return ProviderDef{
		provides: t,
		scope:    ScopeSingleton,
		name:     fmt.Sprintf("factory(%v)", t),
		build: func(c *Container, _ []reflect.Type) (any, error) {
			return fn(c)
		},
	}
}

// ScopedFactory registers a request-scoped factory function for type T.
func ScopedFactory[T any](fn func(c *Container) (T, error)) ProviderDef {
	t := TypeOf[T]()
	return ProviderDef{
		provides: t,
		scope:    ScopeRequest,
		name:     fmt.Sprintf("scoped(%v)", t),
		build: func(c *Container, _ []reflect.Type) (any, error) {
			return fn(c)
		},
	}
}

// TransientFactory registers a transient factory function (fresh instance on every Resolve).
func TransientFactory[T any](fn func(c *Container) (T, error)) ProviderDef {
	t := TypeOf[T]()
	return ProviderDef{
		provides: t,
		scope:    ScopeTransient,
		name:     fmt.Sprintf("transient(%v)", t),
		build: func(c *Container, _ []reflect.Type) (any, error) {
			return fn(c)
		},
	}
}

// Bind aliases interface type Iface to implementation type Impl (which must be
// registered in the container and implement Iface).
func Bind[Iface any, Impl any]() ProviderDef {
	ifaceType := TypeOf[Iface]()
	implType := TypeOf[Impl]()
	if ifaceType.Kind() != reflect.Interface {
		panic(fmt.Sprintf("forest: Bind first type parameter %v must be an interface", ifaceType))
	}
	if !implType.Implements(ifaceType) {
		panic(fmt.Sprintf("forest: %v does not implement %v", implType, ifaceType))
	}
	return ProviderDef{
		provides: ifaceType,
		scope:    ScopeTransient, // delegates lifetime to Impl
		aliasOf:  implType,
		name:     fmt.Sprintf("bind(%v -> %v)", ifaceType, implType),
		build: func(c *Container, stack []reflect.Type) (any, error) {
			return c.resolveType(implType, stack)
		},
	}
}

// Container is Forest's type-safe dependency injection container.
// It supports singleton, request-scoped, and transient providers, constructor
// auto-wiring, interface bindings, cycle detection, and test overrides.
type Container struct {
	source    *Container
	ref       *ModuleRef
	mu        sync.RWMutex
	parent    *Container
	defs      map[reflect.Type]ProviderDef
	instances map[reflect.Type]any
	order     []reflect.Type // instantiation order for deterministic lifecycle hooks
	pending   map[reflect.Type]*providerBuild
	graphMu   *sync.Mutex    // shared by the root and its children for cycle detection
	building  *providerBuild // set only on the view passed to a constructor
}

// Concurrent resolutions share a result, including an error or panic. Only
// successes enter the scope cache, so later calls can retry a failed build.
type providerBuild struct {
	done       chan struct{}
	value      any
	err        error
	panicValue any
	needs      []*providerBuild // active dependencies, protected by graphMu
}

// Waiting on a different builder can introduce a cycle across goroutines
// even when each individual constructor stack is acyclic.
func (b *providerBuild) dependsOn(target *providerBuild, seen map[*providerBuild]bool) bool {
	if b == target {
		return true
	}
	if seen[b] {
		return false
	}
	seen[b] = true
	for _, dep := range b.needs {
		if dep.dependsOn(target, seen) {
			return true
		}
	}
	return false
}

// NewContainer creates a root DI container.
func NewContainer() *Container {
	return &Container{
		graphMu:   new(sync.Mutex),
		defs:      make(map[reflect.Type]ProviderDef),
		instances: make(map[reflect.Type]any),
	}
}

// Child creates a request-scoped child container sharing singleton definitions
// and instances with its parent, while isolating ScopeRequest instances.
func (c *Container) Child() *Container {
	base := c.base()
	child := &Container{
		graphMu:   base.graphMu,
		parent:    base,
		defs:      make(map[reflect.Type]ProviderDef),
		instances: make(map[reflect.Type]any),
	}
	view := child.forModule(c.ref)
	view.building = c.building
	return view
}

// Register adds one or more ProviderDefs to the container.
func (c *Container) Register(defs ...ProviderDef) {
	c = c.base()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, d := range defs {
		if d.provides == nil {
			continue
		}
		d.module = c.defs[d.provides].module
		c.defs[d.provides] = d
	}
}

// Override replaces any existing provider or cached instance for the given def.
// Ideal for swapping real dependencies with mocks in tests.
func (c *Container) Override(def ProviderDef) {
	c = c.base()
	c.mu.Lock()
	defer c.mu.Unlock()
	if def.provides == nil {
		return
	}
	def.module = c.defs[def.provides].module
	c.defs[def.provides] = def
	delete(c.instances, def.provides)
	// An in-progress build can finish for its existing callers, but must
	// never publish a stale value after the override.
	delete(c.pending, def.provides)
}

// Has reports whether a provider for type T is registered in this container or its ancestors.
func Has[T any](c *Container) bool {
	return c.hasType(TypeOf[T]())
}

func (c *Container) hasType(t reflect.Type) bool {
	if c.source != nil {
		def, _, ok := c.base().lookupDef(t)
		return ok && c.visible(def)
	}
	c.mu.RLock()
	_, ok := c.defs[t]
	if !ok {
		_, ok = c.instances[t]
	}
	parent := c.parent
	c.mu.RUnlock()
	if ok {
		return true
	}
	if parent != nil {
		return parent.hasType(t)
	}
	return false
}

// Resolve retrieves or constructs an instance of type T from the container.
func Resolve[T any](c *Container) (T, error) {
	var zero T
	if c == nil {
		return zero, fmt.Errorf("forest: container is nil")
	}
	val, err := c.resolveType(TypeOf[T](), nil)
	if err != nil {
		return zero, err
	}
	if val == nil {
		return zero, nil
	}
	typed, ok := val.(T)
	if !ok {
		return zero, fmt.Errorf("forest: resolved %T, expected %T", val, zero)
	}
	return typed, nil
}

// MustResolve resolves T or panics with a detailed diagnostic error.
func MustResolve[T any](c *Container) T {
	v, err := Resolve[T](c)
	if err != nil {
		panic(err)
	}
	return v
}

// ResolveAll instantiates every singleton provider registered in this container
// in dependency order, surfacing any missing or circular dependencies at startup.
func (c *Container) ResolveAll() error {
	base := c.base()
	base.mu.RLock()
	types := make([]reflect.Type, 0, len(base.defs))
	for t, def := range base.defs {
		if def.scope == ScopeSingleton && c.visible(def) {
			types = append(types, t)
		}
	}
	base.mu.RUnlock()

	for _, t := range types {
		if _, err := c.resolveType(t, nil); err != nil {
			return err
		}
	}
	return nil
}

// Instances returns all instantiated singletons in creation order.
func (c *Container) Instances() []any {
	base := c.base()
	base.mu.RLock()
	defer base.mu.RUnlock()
	out := make([]any, 0, len(base.order))
	seen := make(map[any]bool)
	for _, t := range base.order {
		if c.ref != nil {
			def, local := base.defs[t]
			if !local && base.parent != nil {
				// Request-scoped values are cached on the child while their
				// definitions (and ownership) live on the parent.
				def, _, _ = base.parent.lookupDef(t)
			}
			if !c.visible(def) {
				continue
			}
		}
		if inst, ok := base.instances[t]; ok && inst != nil {
			// Deduplicate interface bindings pointing to the same pointer instance.
			rv := reflect.ValueOf(inst)
			if rv.Kind() == reflect.Pointer {
				if seen[inst] {
					continue
				}
				seen[inst] = true
			}
			out = append(out, inst)
		}
	}
	return out
}

// Populate injects dependencies into exported struct fields tagged with `inject:""`.
func (c *Container) Populate(target any) error {
	rv := reflect.ValueOf(target)
	if rv.Kind() != reflect.Pointer || rv.IsNil() || rv.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("forest: Populate requires a non-nil pointer to struct, got %T", target)
	}
	elem := rv.Elem()
	rt := elem.Type()
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if _, ok := f.Tag.Lookup("inject"); !ok {
			continue
		}
		if !elem.Field(i).CanSet() {
			return fmt.Errorf("forest: cannot inject unexported field %s.%s", rt.Name(), f.Name)
		}
		dep, err := c.resolveType(f.Type, nil)
		if err != nil {
			return fmt.Errorf("forest: injecting %s.%s (%v): %w", rt.Name(), f.Name, f.Type, err)
		}
		if dep != nil {
			elem.Field(i).Set(reflect.ValueOf(dep))
		}
	}
	return nil
}

func (c *Container) lookupDef(t reflect.Type) (ProviderDef, *Container, bool) {
	c.mu.RLock()
	def, ok := c.defs[t]
	parent := c.parent
	c.mu.RUnlock()
	if ok {
		return def, c, true
	}
	if parent != nil {
		return parent.lookupDef(t)
	}
	return ProviderDef{}, nil, false
}

// lookupInterfaceFallback finds a single concrete registered provider implementing interface t.
func (c *Container) lookupInterfaceFallback(t reflect.Type) (reflect.Type, bool) {
	if t.Kind() != reflect.Interface {
		return nil, false
	}
	var match reflect.Type
	count := 0
	for cur := c.base(); cur != nil; cur = cur.parent {
		cur.mu.RLock()
		for pt, def := range cur.defs {
			if c.visible(def) && pt.Kind() != reflect.Interface && pt.Implements(t) {
				match = pt
				count++
			}
		}
		cur.mu.RUnlock()
	}
	if count == 1 {
		return match, true
	}
	return nil, false
}

func (c *Container) resolveType(t reflect.Type, stack []reflect.Type) (any, error) {
	// Cycle detection
	for _, s := range stack {
		if s == t {
			chain := make([]string, 0, len(stack)+1)
			for _, st := range stack {
				chain = append(chain, st.String())
			}
			chain = append(chain, t.String())
			return nil, fmt.Errorf("forest: circular dependency detected: %s", strings.Join(chain, " -> "))
		}
	}

	if c.ref != nil && t == TypeOf[*ModuleRef]() {
		return c.ref, nil
	}
	def, owner, ok := c.base().lookupDef(t)
	if ok && !c.visible(def) {
		return nil, fmt.Errorf("%w: %q cannot access %v from %q (check Imports and Exports)", ErrStrictModuleScope, c.ref.moduleName, t, def.module.moduleName)
	}
	if !ok {
		// Convenience: if an interface has exactly one unambiguous implementation registered, resolve it.
		if implType, found := c.lookupInterfaceFallback(t); found {
			return c.resolveType(implType, append(stack, t))
		}
		return nil, fmt.Errorf("forest: no provider registered for type %v", t)
	}

	if def.scope == ScopeTransient {
		view := c.forModule(def.module)
		if view != c {
			view.building = c.building
		}
		return def.build(view, append(stack, t))
	}
	target := owner
	if def.scope == ScopeRequest {
		target = c.base()
	}
	target.mu.RLock()
	inst, exists := target.instances[t]
	target.mu.RUnlock()
	if exists {
		return inst, nil
	}

	return c.construct(target, def, stack)
}

// construct coalesces cache misses by type and scope. Never hold a container
// lock while invoking a constructor or waiting for it. Factories can resolve
// other providers, including in other scopes.
func (c *Container) construct(target *Container, def ProviderDef, stack []reflect.Type) (any, error) {
	t := def.provides
	target.mu.Lock()
	if inst, exists := target.instances[t]; exists {
		target.mu.Unlock()
		return inst, nil
	}
	call := target.pending[t]
	leader := call == nil
	if leader {
		if target.pending == nil {
			target.pending = make(map[reflect.Type]*providerBuild)
		}
		call = &providerBuild{done: make(chan struct{})}
		target.pending[t] = call
	}
	target.mu.Unlock()

	if parent := c.building; parent != nil {
		target.graphMu.Lock()
		select {
		case <-parent.done: // A factory retained its view after construction.
		default:
			if !leader && call.dependsOn(parent, make(map[*providerBuild]bool)) {
				target.graphMu.Unlock()
				return nil, fmt.Errorf("forest: circular dependency detected while resolving %v", t)
			}
			parent.needs = append(parent.needs, call)
		}
		target.graphMu.Unlock()
	}
	if !leader {
		<-call.done
		if call.panicValue != nil {
			panic(call.panicValue)
		}
		return call.value, call.err
	}

	finished := false
	defer func() {
		if !finished {
			call.panicValue = recover()
			call.err = fmt.Errorf("forest: constructor for %v exited without returning", t)
		}
		target.mu.Lock()
		if target.pending[t] == call {
			delete(target.pending, t)
			if call.err == nil {
				target.instances[t] = call.value
				target.order = append(target.order, t)
			}
		}
		target.graphMu.Lock()
		call.needs = nil
		close(call.done)
		target.graphMu.Unlock()
		target.mu.Unlock()
		if call.panicValue != nil {
			panic(call.panicValue)
		}
	}()
	view := c.forModule(def.module)
	scope := &Container{source: view.base(), ref: view.ref, building: call}
	call.value, call.err = def.build(scope, append(stack, t))
	finished = true
	return call.value, call.err
}
