package forest_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
)

type billingSvc struct{ name string }
type tasksSvc struct{ runs atomic.Int32 }
type scopedJob struct{ id int }
type dynamicHelper struct{ b *billingSvc }

type shutdownTracker struct {
	events *[]string
}

func (s *shutdownTracker) OnModuleInit(_ context.Context) error {
	*s.events = append(*s.events, "init")
	return nil
}
func (s *shutdownTracker) OnAppBootstrap(_ context.Context) error {
	*s.events = append(*s.events, "bootstrap")
	return nil
}
func (s *shutdownTracker) BeforeShutdown(_ context.Context) error {
	*s.events = append(*s.events, "before_shutdown")
	return nil
}
func (s *shutdownTracker) OnModuleDestroy(_ context.Context) error {
	*s.events = append(*s.events, "destroy")
	return nil
}
func (s *shutdownTracker) OnAppShutdown(_ context.Context, sig string) error {
	*s.events = append(*s.events, "app_shutdown:"+sig)
	return nil
}

func TestStandaloneApplicationContextSelectStrictAndLazyModule(t *testing.T) {
	ctx := context.Background()
	var events []string
	var scopedSeq atomic.Int32

	billingMod := forest.NewModule("billing").
		Providers(
			forest.Value(&billingSvc{name: "stripe"}),
			forest.Value(&shutdownTracker{events: &events}),
		)

	tasksMod := forest.NewModule("tasks").
		Imports(billingMod).
		Providers(
			forest.Value(&tasksSvc{}),
			forest.ScopedFactory(func(_ *forest.Container) (*scopedJob, error) {
				return &scopedJob{id: int(scopedSeq.Add(1))}, nil
			}),
		).
		Controllers(forest.ControllerFunc(func(r *forest.Router) {
			r.GET("/should-not-mount", func(c *forest.Ctx) error { return c.OK("no") })
		}))

	app, err := forest.CreateApplicationContext(ctx, []*forest.Module{tasksMod})
	if err != nil {
		t.Fatalf("CreateApplicationContext: %v", err)
	}
	if !app.IsStandalone() {
		t.Fatalf("expected IsStandalone() == true")
	}
	if len(app.Routes()) != 0 {
		t.Fatalf("standalone app must not mount HTTP routes, got %d", len(app.Routes()))
	}

	// 1. Select + strict context checking
	tasksRef, err := app.Select("tasks")
	if err != nil {
		t.Fatalf("app.Select(tasks): %v", err)
	}
	ts, err := forest.GetFrom[*tasksSvc](tasksRef, true)
	if err != nil || ts == nil {
		t.Fatalf("strict GetFrom tasksSvc failed: %v", err)
	}
	// billingSvc belongs to "billing", not "tasks" -> strict mode must reject!
	if _, err := forest.GetFrom[*billingSvc](tasksRef, true); !errors.Is(err, forest.ErrStrictModuleScope) {
		t.Fatalf("expected ErrStrictModuleScope for billingSvc in tasks module, got %v", err)
	}
	// Non-strict mode resolves across graph
	bs, err := forest.GetFrom[*billingSvc](tasksRef, false)
	if err != nil || bs.name != "stripe" {
		t.Fatalf("non-strict GetFrom billingSvc failed: %v", err)
	}

	// 2. ResolveScopedFrom creates fresh child container each time
	j1, err := forest.ResolveScopedFrom[*scopedJob](tasksRef)
	if err != nil {
		t.Fatalf("ResolveScopedFrom #1: %v", err)
	}
	j2, err := forest.ResolveScopedFrom[*scopedJob](tasksRef)
	if err != nil {
		t.Fatalf("ResolveScopedFrom #2: %v", err)
	}
	if j1.id == j2.id {
		t.Fatalf("expected distinct request-scoped instances, got same id %d", j1.id)
	}

	// 3. CreateFrom dynamically instantiates unregistered constructor using DI
	helper, err := forest.CreateFrom[*dynamicHelper](tasksRef, func(b *billingSvc) *dynamicHelper {
		return &dynamicHelper{b: b}
	})
	if err != nil || helper.b.name != "stripe" {
		t.Fatalf("CreateFrom failed: err=%v helper=%+v", err, helper)
	}

	// 4. LazyModuleLoader loads heavy module on demand after startup
	loader, err := forest.Resolve[*forest.LazyModuleLoader](app.Container())
	if err != nil {
		t.Fatalf("Resolve LazyModuleLoader: %v", err)
	}
	type heavyReportSvc struct{ ready bool }
	lazyInited := false
	lazyRef, err := loader.Load(ctx, func() *forest.Module {
		return forest.NewModule("reports").
			Providers(forest.Value(&heavyReportSvc{ready: true})).
			OnInit(func(_ context.Context, _ *forest.Container) error {
				lazyInited = true
				return nil
			})
	})
	if err != nil {
		t.Fatalf("LazyModuleLoader.Load: %v", err)
	}
	if !lazyInited {
		t.Fatalf("expected lazy module OnInit to run")
	}
	rep, err := forest.GetFrom[*heavyReportSvc](lazyRef, true)
	if err != nil || !rep.ready {
		t.Fatalf("GetFrom lazy module failed: %v", err)
	}

	// 5. CloseWithSignal invokes full lifecycle order including OnAppShutdown(sig)
	if err := app.CloseWithSignal(ctx, "SIGTERM"); err != nil {
		t.Fatalf("CloseWithSignal: %v", err)
	}
	want := []string{"init", "bootstrap", "before_shutdown", "destroy", "app_shutdown:SIGTERM"}
	if strings.Join(events, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected lifecycle order:\ngot:  %v\nwant: %v", events, want)
	}
}

func TestRunStandaloneAndReadinessShuttingDownAndHealthChecks(t *testing.T) {
	// Test RunStandalone unblocks on context cancellation
	mod := forest.NewModule("worker")
	standalone := forest.New([]*forest.Module{mod}, forest.WithStandalone(true))
	runCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := standalone.RunStandalone(runCtx); err != nil {
		t.Fatalf("RunStandalone: %v", err)
	}

	// Test /ready health indicators + 503 shutting_down state
	type fakeDB struct{ err error }
	dbCheck := forest.DBHealthCheck("postgres", fakeDBPinger{err: nil})
	pingCheck := forest.PingHealthCheck("redis", fakePinger{err: nil})
	diskCheck := forest.DiskHealthCheck("disk", t.TempDir(), 1)

	web := forest.New([]*forest.Module{forest.NewModule("web")},
		forest.WithHealthChecks(dbCheck, pingCheck, diskCheck),
	)
	if err := web.Init(context.Background()); err != nil {
		t.Fatalf("web.Init: %v", err)
	}

	rec := httptest.NewRecorder()
	web.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"ready"`) {
		t.Fatalf("expected 200 ready, got %d: %s", rec.Code, rec.Body.String())
	}

	// Trigger shutdown -> /ready immediately flips to 503 shutting_down
	_ = web.Close(context.Background())
	rec = httptest.NewRecorder()
	web.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"shutting_down"`) {
		t.Fatalf("expected 503 shutting_down, got %d: %s", rec.Code, rec.Body.String())
	}
}

type fakeDBPinger struct{ err error }

func (f fakeDBPinger) PingContext(context.Context) error { return f.err }

type fakePinger struct{ err error }

func (f fakePinger) Ping(context.Context) error { return f.err }
