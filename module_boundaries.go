package forest

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// ErrDuplicateProvider indicates that two module declarations provide the same
// DI token in an application configured with WithStrictModules.
var ErrDuplicateProvider = errors.New("forest: duplicate provider")

// WithStrictModules enforces unique module names and provider types, and limits
// injection to local providers, direct imports' exports, global exports and
// application-level registrations. The default keeps the shared namespace.
func WithStrictModules(enabled bool) Option {
	return func(a *App) { a.strictModules = enabled }
}

// Validate the entire addition before registering anything, including when a
// lazy module imports an already initialized part of the graph.
func validateModules(mods []*Module) error {
	names := make(map[string]*Module)
	owners := make(map[reflect.Type]*Module)
	for _, mod := range mods {
		if strings.TrimSpace(mod.name) == "" {
			return errors.New("forest: strict modules require a name")
		}
		if prev := names[mod.name]; prev != nil {
			if prev == mod {
				continue
			}
			return fmt.Errorf("forest: duplicate module name %q", mod.name)
		}
		names[mod.name] = mod
		for _, p := range mod.providers {
			if p.provides == nil {
				continue
			}
			if owner := owners[p.provides]; owner != nil {
				return fmt.Errorf("%w: %v declared in %q and %q", ErrDuplicateProvider, p.provides, owner.name, mod.name)
			}
			owners[p.provides] = mod
		}
		for _, t := range mod.exports {
			if owners[t] != mod {
				return fmt.Errorf("%w: %q cannot export %v without declaring a provider", ErrStrictModuleScope, mod.name, t)
			}
		}
	}
	return nil
}

// registerModule runs under App.mu. A provider builds in the declaring
// module's view, even when an importing module requested it first.
func (a *App) registerModule(mod *Module) {
	ref := &ModuleRef{
		app: a, moduleName: mod.name, module: mod,
		owned:     make(map[reflect.Type]bool, len(mod.providers)),
		container: a.container,
	}
	if a.strictModules {
		ref.imports = make(map[*Module]bool, len(mod.imports))
		for _, imp := range mod.imports {
			ref.imports[imp] = true
		}
		ref.exports = make(map[reflect.Type]bool, len(mod.exports))
		for _, t := range mod.exports {
			ref.exports[t] = true
		}
		ref.container = a.container.forModule(ref)
	}
	for _, p := range mod.providers {
		if p.provides == nil {
			continue
		}
		// Preserve pre-Init overrides, including their module's visibility.
		a.container.mu.Lock()
		if existing, ok := a.container.defs[p.provides]; ok {
			p = existing
		}
		if p.module == nil {
			// Legacy registration keeps the first provider. A later module
			// cannot claim ownership of a declaration that was skipped.
			p.module = ref
			ref.owned[p.provides] = true
			a.container.defs[p.provides] = p
		}
		a.container.mu.Unlock()
	}
	a.moduleRefs[mod.name] = ref
}

func (a *App) moduleContainer(mod *Module) *Container {
	if !a.strictModules {
		return a.container
	}
	return a.MustSelect(mod.name).container
}

// A view shares the root or request container's cache. Changing module
// boundaries must never create a second request-scoped instance.
func (c *Container) base() *Container {
	if c.source != nil {
		return c.source
	}
	return c
}

func (c *Container) forModule(ref *ModuleRef) *Container {
	if ref == nil || !ref.app.strictModules {
		return c
	}
	if c.ref == ref {
		return c
	}
	return &Container{source: c.base(), ref: ref}
}

func (c *Container) visible(def ProviderDef) bool {
	owner := def.module
	if c.ref == nil || owner == nil || c.ref == owner {
		return true
	}
	return owner.exports[def.provides] && (owner.module.global || c.ref.imports[owner.module])
}
