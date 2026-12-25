# Organize features into modules

Split a trail catalog and a reporting service into modules. Register their shared dependency once and verify exactly which module owns each provider.

New to modules? [Try the one-route shop](/docs/architecture-di/first-module) first to see how it grows into two features in a single process.

## Start from a dependency

Both the public catalog and the reporting worker need a trail directory. Neither should own the other. Put the directory in a third module and have each consumer import it. The resulting graph tells Forest which modules to initialize first and which resources must stay open during shutdown.

Keep the Go packages equally simple. A package can export a `Module() *forest.Module` function and its public Go types. A composition function in your application imports these packages and passes the roots to `forest.New`. Merely adding a directory under `modules/` does not register anything at runtime.

## Build an application from feature packages

Suppose the catalog serves `GET /api/trails/:id` and the reporting service needs the same directory when generating exports. Start with one constructor that receives the directory from the application. The two modules below can move into separate Go packages later.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest"
)

type Directory interface {
	Title(context.Context, string) (string, error)
}

type Reports struct{ Source Directory }
type Catalog struct{ Source Directory }

func (c *Catalog) Routes(r *forest.Router) {
	r.GET("/trails/:id", func(ctx *forest.Ctx) error {
		title, err := c.Source.Title(ctx.Context(), ctx.Param("id"))
		if err != nil {
			return err
		}
		return ctx.OK(map[string]string{"title": title})
	})
}

func Application(source Directory) *forest.App {
	shared := forest.NewModule("directory").
		Providers(forest.Value[Directory](source)).
		Exports(forest.TypeOf[Directory]())
	catalog := forest.NewModule("catalog").Imports(shared).
		Controllers(func(d Directory) *Catalog { return &Catalog{Source: d} })
	reports := forest.NewModule("reports").Imports(shared).
		Providers(forest.Provider(func(d Directory) *Reports { return &Reports{Source: d} }))
	return forest.New([]*forest.Module{catalog, reports}, forest.WithGlobalPrefix("/api"))
}
```

Pass your opened repository to `Application`. Have the owner of that connection close it after shutdown. Forest resolves the controller's constructor and the reporting provider from the same registered interface. A request to `/api/trails/cedar` can now return `{"title":"Cedar Loop"}`.

A background export can select the reporting feature after application initialization. In your command's `run` function the lookup is short.

```go
ref, err := app.Select("reports")
if err != nil {
	return err
}
reports, err := forest.GetFrom[*Reports](ref, true)
if err != nil {
	return err
}
return writeReport(ctx, reports.Source)
```

The strict lookup checks ownership of `Reports`. It can still use the imported directory through constructor injection. For a process that only exports data, pass just the reporting module to a [standalone job](/docs/reliability-standalone/standalone-jobs).

## Distinguish ownership from availability

[App.Select](/reference/forest#App.Select) returns the reference indexed under a module name after initialization. Give modules unique names. The module reference index is keyed by that name, so duplicate names make selection ambiguous in your application.

| Lookup | Question it answers |
| --- | --- |
| `forest.Resolve[Directory](app.Container())` | Can the application construct this provider? |
| `forest.GetFrom[Directory](ref)` | Can this module resolve the type under the current visibility rules? |
| `forest.GetFrom[Directory](ref, true)` | Did this named module register the provider directly? |
| `ref.HasOwn(forest.TypeOf[Directory]())` | Does the module own the active registration, without constructing it? |

By default, Forest uses a shared container and the first registration for each type wins. In v0.6.0, a later module that declares the same type cannot claim the first module’s provider through `GetFrom(ref, true)`. Give distinct dependencies different Go types or inject an explicit registry.

## Enforce module boundaries

With Forest v0.6.0 or later, add the following option to the `Application` function above.

```go
return forest.New([]*forest.Module{catalog, reports},
    forest.WithGlobalPrefix("/api"),
    forest.WithStrictModules(true),
)
```

Try removing `.Exports(forest.TypeOf[Directory]())` from the directory module. Call `app.Init(ctx)` and check `errors.Is(err, forest.ErrStrictModuleScope)`. Restore the export and remove `.Imports(shared)` from reports. The catalog still imports the directory, but its sibling reports needs its own import. An exported service can still use its owner's private repository internally.

| Situation | Strict mode behavior |
| --- | --- |
| Two modules declare the same provider type | Initialization returns `forest.ErrDuplicateProvider` wrapped with both module names. Share one module pointer or introduce distinct types. |
| Two different modules use the same name, or a name is empty | Initialization fails before provider constructors run. |
| An imported module declares a private type | The importer can request only exported types. Imports do not propagate transitively. |
| A module calls `.Global()` | Every module can request its exports. Its other providers remain private. |
| Tests call `app.Container().Override(...)` before startup | The replacement keeps the original module's visibility. |
| A provider is request scoped or transient | Its dependencies are checked when it is resolved. Exercise those paths with a request test. |

The same visibility rules apply to constructors, factories, controller injection, module hooks, request containers and lazy modules. An injected `*forest.ModuleRef` selects the current module. `GetFrom[T](ref, true)` still requires direct ownership, even for a visible import.

Use the root `app.Container()` for application composition and administration. Code with access to that root can resolve all providers. Module visibility catches wiring mistakes. Enforce tenant and user permissions at the [authorization boundary](/docs/security-auth).

Run `go test -race . -run TestStrictModule` in the checkout to exercise both modes.

## Add an HTTP boundary

Move the controller constructor to a named function such as `NewCatalogController(d Directory) *Catalog` when the routes grow. Register it with `catalog.Controllers(NewCatalogController)` before calling `Init`. A module prefix such as `catalog.Prefix("/parks")` applies to controllers in that module. An imported module's routes have their own prefixes and middleware. See [routing](/docs/http-controllers/routing) for a complete request test.

[App.Graph](/reference/forest#App.Graph) gives you the initialized provider, module, controller and route topology. Use it to compare an expected import with the actual composition root. The [starter application](/examples/starter) demonstrates a feature assembled around a service and repository.

## Resolve a cycle

For an experiment, add `shared.Imports(catalog)` before constructing the application. Initialization reports `circular module import detected`. Move the shared dependency into a lower-level module or deliver a notification to a subscriber after the catalog update. A provider cycle is a different failure. Follow the constructor argument chain in [provider diagnostics](/docs/architecture-di/providers).

Run `go test . -run 'TestAppModulesDIValidationAndOpenAPI|TestStandaloneApplicationContextSelectStrictAndLazyModule'` in the checkout to exercise module selection and registration.

## Prove that the directory is shared

Save as `modules_test.go` in a module with Forest installed. Run `go test -v modules_test.go`. This test uses the application container directly, so there is no listener to start.

```go
package example_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nuulabhq/goforest"
)

type Directory struct{ Region string }
type Catalog struct{ Source *Directory }
type Reports struct{ Source *Directory }

func TestSharedDirectory(t *testing.T) {
	starts := 0
	directory := forest.NewModule("directory").
		Providers(forest.Value(&Directory{Region: "north"})).
		Exports(forest.TypeOf[*Directory]()).
		OnInit(func(context.Context, *forest.Container) error {
			starts++
			return nil
		})

	catalog := forest.NewModule("catalog").Imports(directory).
		Providers(forest.Provider(func(d *Directory) *Catalog {
			return &Catalog{Source: d}
		}))
	reports := forest.NewModule("reports").Imports(directory).
		Providers(forest.Provider(func(d *Directory) *Reports {
			return &Reports{Source: d}
		}))

	app := forest.New([]*forest.Module{catalog, reports})
	if err := app.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer app.Close(context.Background())

	ref, err := app.Select("catalog")
	if err != nil {
		t.Fatal(err)
	}
	public, err := forest.GetFrom[*Catalog](ref, true)
	if err != nil {
		t.Fatal(err)
	}
	internal, err := forest.Resolve[*Reports](app.Container())
	if err != nil {
		t.Fatal(err)
	}
	if starts != 1 || public.Source != internal.Source {
		t.Fatal("expected one shared directory")
	}
	_, err = forest.GetFrom[*Directory](ref, true)
	if !errors.Is(err, forest.ErrStrictModuleScope) {
		t.Fatalf("expected strict lookup to reject an imported provider: %v", err)
	}
}
```

Both imports use the same module pointer. During initialization Forest visits imports before importers and skips a pointer it has already finished visiting. The directory initializes once. Calling a constructor that creates a new `*Module` at both import sites would create two distinct nodes, even with the same name. That can duplicate hooks and route registrations.
