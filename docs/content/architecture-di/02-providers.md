# Wire and replace providers

Connect a service to a small Go interface, select one implementation when several are available, and replace the dependency in a test before the service is constructed.

## Make the service describe its needs

A trail report needs a display name for a trail ID. A production repository reads the database. A test repository can answer from a map. Give the report a constructor that accepts a `Directory` interface. The caller can unit-test that constructor without starting Forest, and the application can bind the same interface at startup.

[Provider](/reference/forest#Provider) inspects the argument types and result type of a constructor. It accepts `func(...) T` and `func(...) (T, error)`. An invalid result signature panics at registration. Use the error return for expected startup failures such as a missing configuration value.

## Bind a database adapter to a service

Assume your application has opened a PostgreSQL pool using `database/sql`. Register the pool as a value, its adapter as a concrete provider, and the directory interface as a binding. The report stays independent of the database driver.

```go
package example

import (
	"context"
	"database/sql"

	"github.com/nuulabhq/goforest"
)

type Directory interface {
	Title(context.Context, string) (string, error)
}
type SQLDirectory struct{ DB *sql.DB }
type Report struct{ Directory Directory }

func (s *SQLDirectory) Title(ctx context.Context, id string) (string, error) {
	var title string
	err := s.DB.QueryRowContext(ctx, "SELECT title FROM trails WHERE id = $1", id).Scan(&title)
	return title, err
}

func Reports(pool *sql.DB) *forest.Module {
	return forest.NewModule("reports").Providers(
		forest.Value(pool),
		forest.Provider(func(db *sql.DB) *SQLDirectory { return &SQLDirectory{DB: db} }),
		forest.Bind[Directory, *SQLDirectory](),
		forest.Provider(func(d Directory) *Report { return &Report{Directory: d} }),
	)
}
```

Include `Reports(pool)` in your root module list. If another module already supplies `*sql.DB`, import that module and drop the duplicate `Value` registration. The first SQL query only runs when a caller asks for a title. Use an initialization hook or readiness check if unavailable storage should prevent the application from serving.

The HTTP layer can receive `*Report` as a constructor argument and map a missing database row to an application response. In a handler with `r *Report` and `c *forest.Ctx`, use the request context for cancellation.

```go
title, err := r.Directory.Title(c.Context(), c.Param("id"))
if errors.Is(err, sql.ErrNoRows) {
	return forest.NotFound("unknown trail")
}
if err != nil {
	return err
}
return c.OK(map[string]string{"title": title})
```

If you add a second implementation for imported trails, the explicit binding continues to select the SQL directory. If both directories are used at runtime, introduce a separate adapter type or an explicit selector at the service boundary.

## Choose a registration form

| Input | Registration | Best use |
| --- | --- | --- |
| Constructed object | `forest.Value(cfg)` | A validated configuration or a test fixture |
| Ordinary Go constructor | `forest.Provider(NewCatalog)` | Dependencies visible in the function signature |
| Interface and concrete type | `forest.Bind[Directory, *SQLCatalog]()` | Explicit selection of an already registered implementation |
| Container-aware factory | `forest.Factory(func(c *forest.Container) (*Report, error) { ... })` | Conditional construction based on available providers |

The type key includes pointer identity at the type level. `Catalog` and `*Catalog` are different keys. [Bind](/reference/forest#Bind) checks that its first parameter is an interface and that the implementation satisfies it. It delegates lifetime to the target. Registering a binding by itself does not construct or register the implementation.

Forest can infer an interface implementation when exactly one concrete registration satisfies it. Remove `Bind` from the test while retaining both candidates. The default case will fail during startup because there is no unambiguous choice. `Has[T]` checks for the registered key, so a successful interface fallback can coexist with `Has[Directory]` returning false.

## Read a constructor failure

When a dependency is missing, read the error from the inside out. The innermost message names the unresolved type. Each surrounding `while constructing` message identifies the consumer and the zero-based argument index. Check the constructor's result type, the [module imports](/docs/architecture-di/modules) and the binding in that order.

A cycle such as `Catalog → Indexer → Catalog` needs a different dependency graph. Moving the same cycle into a factory can conceal the problem from constructor inspection. Prefer a smaller read interface or a separate event handler.

For objects supplied by an external library, `Container.Populate` can fill exported fields tagged `inject:""` on a non-nil struct pointer. Keep normal business services constructor-based so that a missing dependency is visible to their callers.

Run `go test . -run 'TestPipelineOrderAndProviderOverride|TestCircularDependencyDetection'`. Next, choose [provider lifetimes](/docs/architecture-di/scopes) for per-request state.

## Exercise two application configurations

Save as `providers_test.go` and run `go test -v providers_test.go`. Two implementations satisfy `Directory`. The binding chooses the local catalog, and a test override selects the fixture.

```go
package example_test

import (
	"context"
	"testing"

	"github.com/nuulabhq/goforest"
)

type Directory interface {
	Name(string) string
}

type Catalog map[string]string

func (c Catalog) Name(id string) string { return c[id] }

type Fixture struct{}

func (Fixture) Name(string) string { return "Fixture trail" }

type Report struct{ Directory Directory }

func TestProviderChoice(t *testing.T) {
	feature := forest.NewModule("reports").Providers(
		forest.Value(Catalog{"17": "Cedar Loop"}),
		forest.Value(Fixture{}),
		forest.Bind[Directory, Catalog](),
		forest.Provider(func(d Directory) *Report {
			return &Report{Directory: d}
		}),
	)

	for _, tc := range []struct {
		name       string
		useFixture bool
		want       string
	}{
		{"default", false, "Cedar Loop"},
		{"override", true, "Fixture trail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := forest.New([]*forest.Module{feature})
			if tc.useFixture {
				app.Container().Override(forest.Value[Directory](Fixture{}))
			}
			if err := app.Init(t.Context()); err != nil {
				t.Fatal(err)
			}
			defer app.Close(context.Background())
			report, err := forest.Resolve[*Report](app.Container())
			if err != nil {
				t.Fatal(err)
			}
			if got := report.Directory.Name("17"); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
```

The explicit type argument in `forest.Value[Directory](Fixture{})` matters. Without it the container registers `Fixture` under its concrete type. A consumer of `Directory` would still follow the existing binding to `Catalog`.

[Container.Override](/reference/forest#Container.Override) replaces the definition and clears that type's cached instance. It cannot rewrite a previously constructed `Report` that already holds the old directory. Build a fresh application for each configuration and apply replacements before `Init`. A preconstructed mutable value can still be shared between tests if the same object is passed to both applications. Create a fresh fixture when a test mutates it.
