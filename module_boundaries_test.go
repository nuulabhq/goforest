package forest_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest"
)

type privateStore struct{ value string }

func (s *privateStore) String() string { return s.value }

type publicLookup interface{ String() string }
type boundaryConsumer struct{ source publicLookup }
type fieldController struct {
	Store *privateStore `inject:""`
}

func (*fieldController) Routes(*forest.Router) {}

func TestStrictModuleOwnership(t *testing.T) {
	first := forest.NewModule("support").Providers(forest.Value(&privateStore{"support"}))
	second := forest.NewModule("orders").Providers(forest.Value(&privateStore{"orders"}))
	legacy := forest.New([]*forest.Module{first, second})
	if err := legacy.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := forest.GetFrom[*privateStore](legacy.MustSelect("support"), true); err != nil || got.value != "support" {
		t.Fatalf("owner %v, %v", got, err)
	}
	orders := legacy.MustSelect("orders")
	if orders.HasOwn(forest.TypeOf[*privateStore]()) {
		t.Fatal("skipped registration claimed ownership")
	}
	if _, err := forest.GetFrom[*privateStore](orders, true); !errors.Is(err, forest.ErrStrictModuleScope) {
		t.Fatalf("strict lookup must reject a skipped declaration: %v", err)
	}
	if got, err := forest.GetFrom[*privateStore](orders); err != nil || got.value != "support" {
		t.Fatalf("legacy shared lookup %v, %v", got, err)
	}

	for _, tc := range []struct {
		name string
		mods []*forest.Module
		want string
	}{
		{"across modules", []*forest.Module{first, second}, "duplicate provider"},
		{"within module", []*forest.Module{forest.NewModule("bad").Providers(forest.Value(1), forest.Value(2))}, "duplicate provider"},
		{"duplicate names", []*forest.Module{first, forest.NewModule("support")}, "duplicate module name"},
		{"empty name", []*forest.Module{forest.NewModule(" ")}, "require a name"},
		{"unknown export", []*forest.Module{forest.NewModule("bad").Imports(first).Exports(forest.TypeOf[*privateStore]())}, "cannot export"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := forest.New(tc.mods, forest.WithStrictModules(true))
			if err := app.Init(t.Context()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("wanted %s, got %v", tc.want, err)
			}
		})
	}
}

func TestStrictModulePrivateProviders(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure func(*forest.Module)
	}{
		{"constructor", func(m *forest.Module) {
			m.Providers(forest.Provider(func(s *privateStore) boundaryConsumer { return boundaryConsumer{s} }))
		}},
		{"factory", func(m *forest.Module) {
			m.Providers(forest.Factory(func(c *forest.Container) (boundaryConsumer, error) {
				s, err := forest.Resolve[*privateStore](c)
				return boundaryConsumer{s}, err
			}))
		}},
		{"field injection", func(m *forest.Module) { m.Controllers(&fieldController{}) }},
		{"controller constructor", func(m *forest.Module) {
			m.Controllers(func(s *privateStore) *fieldController { return &fieldController{s} })
		}},
		{"hook", func(m *forest.Module) {
			m.OnInit(func(_ context.Context, c *forest.Container) error {
				_, err := forest.Resolve[*privateStore](c)
				return err
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			private := forest.NewModule("directory").Providers(forest.Value(&privateStore{"local"}))
			consumer := forest.NewModule("catalog").Imports(private)
			tc.configure(consumer)
			app := forest.New([]*forest.Module{consumer}, forest.WithStrictModules(true))
			if err := app.Init(t.Context()); !errors.Is(err, forest.ErrStrictModuleScope) {
				t.Fatalf("private dependency resolved: %v", err)
			}
		})
	}
}

func TestStrictModuleImportsAndScopedRequests(t *testing.T) {
	store := forest.NewModule("store").Providers(
		forest.Value(&privateStore{"prod"}),
		forest.Bind[publicLookup, *privateStore](),
	).Exports(forest.TypeOf[publicLookup]())
	type requestID struct{ n int }
	type secret struct{}
	n := 0
	global := forest.NewModule("global").Global().Providers(
		forest.Value(secret{}),
		forest.ScopedProvider(func() *requestID { n++; return &requestID{n} }),
	).Exports(forest.TypeOf[*requestID]())
	type requestView struct{ ID *requestID }
	catalog := forest.NewModule("catalog").Imports(store).Providers(
		forest.Provider(func(s publicLookup) boundaryConsumer { return boundaryConsumer{s} }),
		forest.ScopedProvider(func(id *requestID) requestView { return requestView{id} }),
	).Exports(forest.TypeOf[requestView]())
	reports := forest.NewModule("reports").Imports(catalog).Controllers(forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/report", func(c *forest.Ctx) error {
			clone := c.CloneWith(httptest.NewRecorder(), nil)
			if _, err := forest.Inject[secret](clone); !errors.Is(err, forest.ErrStrictModuleScope) {
				t.Errorf("clone leaked private value: %v", err)
			}
			if _, err := forest.Inject[secret](c); !errors.Is(err, forest.ErrStrictModuleScope) {
				t.Errorf("global leaked private value: %v", err)
			}
			id := forest.MustInject[*requestID](c)
			if forest.MustInject[*requestID](clone) != id {
				t.Error("clone lost module request scope")
			}
			if got := forest.MustInject[requestView](c); got.ID != id {
				t.Error("request cache split across modules")
			}
			return c.OK(id.n)
		})
	}))
	app := forest.New([]*forest.Module{reports, global}, forest.WithStrictModules(true))
	app.Container().Override(forest.Value(&privateStore{"test"}))
	if err := app.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := forest.GetFrom[boundaryConsumer](app.MustSelect("catalog"), true); err != nil || got.source.String() != "test" {
		t.Fatalf("consumer got %v, %v", got, err)
	}
	ref := app.MustSelect("reports")
	if _, err := forest.GetFrom[publicLookup](ref); !errors.Is(err, forest.ErrStrictModuleScope) {
		t.Fatalf("transitive import resolved: %v", err)
	}
	if got := forest.MustResolve[*forest.ModuleRef](ref.Container()); got != ref {
		t.Fatal("wrong injected module ref")
	}
	if forest.Has[*privateStore](ref.Container()) {
		t.Error("private registration visible")
	}
	for _, v := range ref.Container().Instances() {
		if _, exposed := v.(*privateStore); exposed {
			t.Error("private instance visible")
		}
	}
	for _, want := range []string{"1", "2"} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("GET", "/report", nil))
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
			t.Fatalf("response %d: %s", w.Code, w.Body.String())
		}
	}
	loader := forest.MustResolve[*forest.LazyModuleLoader](app.Container())
	if _, err := loader.Load(t.Context(), func() *forest.Module { return forest.NewModule("conflict").Providers(forest.Value(secret{})) }); !errors.Is(err, forest.ErrDuplicateProvider) {
		t.Fatalf("lazy conflict: %v", err)
	}
	if _, err := app.Select("conflict"); !errors.Is(err, forest.ErrModuleNotFound) {
		t.Fatal("invalid module registered")
	}
	lazy, err := loader.Load(t.Context(), func() *forest.Module { return forest.NewModule("lazy").Imports(store) })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := forest.GetFrom[publicLookup](lazy); err != nil {
		t.Fatal(err)
	}
	if _, err := forest.GetFrom[*privateStore](lazy); !errors.Is(err, forest.ErrStrictModuleScope) {
		t.Fatalf("lazy private import: %v", err)
	}
}

func TestStrictModuleInterfaceFallbackHonorsImports(t *testing.T) {
	store := forest.NewModule("store").Providers(forest.Value(&privateStore{"store"})).Exports(forest.TypeOf[*privateStore]())
	other := forest.NewModule("other")
	app := forest.New([]*forest.Module{store, other}, forest.WithStrictModules(true))
	if err := app.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := forest.GetFrom[publicLookup](app.MustSelect("other")); err == nil {
		t.Error("interface fallback bypassed missing import")
	}
}
