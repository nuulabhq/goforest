package forest_test

import (
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest"
)

func TestConcurrentRequestScopeAccess(t *testing.T) {
	type cache struct{ id int32 }
	var builds atomic.Int32
	root := forest.NewContainer()
	root.Register(forest.ScopedProvider(func() *cache { return &cache{builds.Add(1)} }))
	c := forest.NewCtx(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), root)

	// Let the direct and cloned access paths compete for the first resolution.
	start := make(chan struct{})
	var results [16]*cache
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			<-start
			switch i % 4 {
			case 0:
				v, err := forest.Inject[*cache](c)
				if err != nil {
					t.Error(err)
				}
				results[i] = v
			case 1:
				results[i] = forest.MustInject[*cache](c)
			case 2:
				results[i] = forest.MustResolve[*cache](c.Container())
			case 3:
				clone := c.CloneWith(httptest.NewRecorder(), nil)
				results[i] = forest.MustInject[*cache](clone)
			}
		})
	}
	close(start)
	wg.Wait()
	if c.Container() == root {
		t.Fatal("request resolved through the root container")
	}
	if builds.Load() != 1 {
		t.Fatalf("got %d scoped constructions, want 1", builds.Load())
	}
	for i, got := range results {
		if got != results[0] {
			t.Fatalf("access %d resolved a different scoped instance", i)
		}
	}
}

func TestClonedRequestScopeIsolation(t *testing.T) {
	type cache struct{ tenant string }
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())
	app.Container().Register(forest.ScopedProvider(func() *cache { return &cache{} }))

	var originals, clones []*forest.Ctx
	app.Router().GET("/tenants/:tenant", func(c *forest.Ctx) error {
		originals = append(originals, c)
		clones = append(clones, c.CloneWith(httptest.NewRecorder(), nil))
		return c.NoContent()
	})
	tenants := []string{"cedar", "maple"}
	for _, tenant := range tenants {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("GET", "/tenants/"+tenant, nil))
		if w.Code != 204 {
			t.Fatalf("request returned %d: %s", w.Code, w.Body)
		}
	}

	// Neither handler resolved anything. Each saved clone must still share
	// the scope of its original request, even when it resolves first.
	for _, clone := range clones {
		forest.MustInject[*cache](clone).tenant = clone.Param("tenant")
	}
	for i, want := range tenants {
		if originals[i].Container() != clones[i].Container() {
			t.Fatal("clone lost its original request scope")
		}
		if got := forest.MustInject[*cache](originals[i]).tenant; got != want {
			t.Fatalf("request %d got tenant %q, want %q", i, got, want)
		}
	}
}

// Module routes take their scope from the module, unless middleware has
// already resolved something for the request.
func TestModuleRouteScope(t *testing.T) {
	type cache struct{ id int32 }
	var builds atomic.Int32
	for _, early := range []bool{false, true} {
		var before, after *forest.Container
		mod := forest.NewModule("shop").
			Providers(forest.ScopedProvider(func() *cache { return &cache{builds.Add(1)} })).
			Controllers(routesFunc(func(r *forest.Router) {
				r.GET("/", func(c *forest.Ctx) error {
					after = c.Container()
					if early {
						return c.NoContent()
					}
					first, err := forest.Inject[*cache](c)
					if err != nil {
						return err
					}
					if again := forest.MustInject[*cache](c); again != first {
						t.Error("one request built the scoped provider twice")
					}
					return c.NoContent()
				})
			}))
		app := forest.New([]*forest.Module{mod}, forest.WithStrictModules(true), forest.WithHealthCheck(false))
		app.Use(func(next forest.HandlerFunc) forest.HandlerFunc {
			return func(c *forest.Ctx) error {
				if early {
					before = c.Container()
				}
				return next(c)
			}
		})
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != 204 || after == nil {
			t.Fatalf("early %v: status %d %s", early, w.Code, w.Body)
		}
		if early && before != after {
			t.Fatal("the route replaced a scope the middleware had resolved")
		}
	}
}

type routesFunc func(*forest.Router)

func (f routesFunc) Routes(r *forest.Router) { f(r) }

func TestGetOrSetMayUseTheRequest(t *testing.T) {
	app := forest.New(nil, forest.WithHealthCheck(false))
	app.Router().GET("/:a/:b/:c/:d/:e/:f", func(c *forest.Ctx) error {
		got := forest.GetOrSet(c, "path", func() string { return c.Request().PathValue("f") + c.Param("a") })
		return c.Text(200, got+c.Param("b")+c.Param("c")+c.Param("d")+c.Param("e"))
	})
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest("GET", "/1/2/3/4/5/6", nil))
	if w.Body.String() != "612345" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
