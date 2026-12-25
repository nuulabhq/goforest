# Diagnose a provider that cannot start

Reduce a startup failure to a constructor, reproduce the missing Go type and verify the fix without listening on an HTTP port.

## Read the error from the inside out

Consider a service `*Directory` whose constructor expects `*Store`. The application registers a store value and still reports `forest: no provider registered for type *example_test.Store`. A quick search for `Store` finds a registration, so why did bootstrap fail?

The value returned by the provider is a `Store`. Its consumer expects a `*Store`. The distinction is visible in the error and easy to lose when inspecting constructor names. Follow the argument index in each wrapped error, starting at zero. Write down the exact package and pointer level at both ends.

## Correct the registration at the source

Read the constructor parameter first, then follow the registration that should supply it. This one-line fix registers the address of the store.

```diff
- forest.Value(store)
+ forest.Value(&store)
```

Put the choice in the feature module so all callers share the same instance. If the caller already supplies a pointer, register it directly.

```go
package example

import "github.com/nuulabhq/goforest"

type Store struct{ Name string }
type Directory struct{ Source *Store }

func Module(source *Store) *forest.Module {
	return forest.NewModule("directory").Providers(
		forest.Value(source),
		forest.Provider(func(s *Store) *Directory {
			return &Directory{Source: s}
		}),
	)
}
```

Create the module with `Module(&Store{Name: "cedar"})`. A successful startup tells you the constructor can run. To catch a different registration winning, resolve the directory and compare pointer identity with the supplied store as the test does below.

## Prove the failing and corrected registrations

Save `diagnose_test.go` in a module that imports Forest and run `go test -v diagnose_test.go`. The first assertion expects a failure. The second ensures the service received the very instance supplied by the module.

```go
package example_test

import (
    "strings"
    "testing"

    "github.com/nuulabhq/goforest"
)

type Store struct { Name string }
type Directory struct { Source *Store }

func makeDirectory(store *Store) *Directory { return &Directory{Source: store} }

func TestDirectoryStartup(t *testing.T) {
    ctx := t.Context()
    store := Store{Name: "cedar"}
    wrong := forest.NewModule("directory").Providers(
        forest.Value(store), forest.Provider(makeDirectory),
    )
    if _, err := forest.CreateApplicationContext(ctx, []*forest.Module{wrong}); err == nil ||
        !strings.Contains(err.Error(), "no provider registered") {
        t.Fatalf("expected a resolution failure, got %v", err)
    } else {
        t.Log(err)
    }

    fixed := forest.NewModule("directory").Providers(
        forest.Value(&store), forest.Provider(makeDirectory),
    )
    app, err := forest.CreateApplicationContext(ctx, []*forest.Module{fixed})
    if err != nil { t.Fatal(err) }
    defer app.Close(ctx)
    directory, err := forest.Resolve[*Directory](app.Container())
    if err != nil || directory.Source != &store { t.Fatal(directory, err) }
}
```

Change the second registration back to `forest.Value(store)` and check the log. The failing type remains the same even if you reorder the constructor and value registrations. If a test uses a mock, make sure it supplies the interface or concrete type the application actually consumes.

## When both types already match

| Symptom | Next inspection |
| --- | --- |
| The store exists only in a sibling feature | Follow [module imports](/docs/architecture-di/modules) from the root and verify that the module is initialized. |
| The constructor expects an interface | Check the concrete registration and the [interface binding](/reference/forest#Bind). |
| It resolves globally and fails in a selected module | Inspect ownership. A strict [GetFrom](/reference/forest#GetFrom) checks the selected module. |
| The error lists an earlier provider again | Draw the constructor dependencies. Move shared behavior out of the cycle before retrying. |
| Only HTTP startup fails | Inspect controller constructors. A standalone application skips mounting controllers. |

## Return to the original application

Keep the small reproduction as a regression test. Add one test that boots the real root and calls an endpoint depending on this service. A successful isolated constructor test cannot prove that an import is present in production or that a request-scoped value is available at the right point. See [provider lifetimes](/docs/architecture-di/scopes) and [the HTTP testing guide](/docs/testing-e2e/http-tests).
