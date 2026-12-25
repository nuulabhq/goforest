package forest_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest"
)

func TestConcurrentFirstRequestsAndInit(t *testing.T) {
	var app *forest.App
	var initialized, bootstrapped atomic.Int32
	var ready bool // Set by the hook and published by Init, read by the handler.
	mod := forest.NewModule("desk").OnInit(func(ctx context.Context, _ *forest.Container) error {
		initialized.Add(1)
		if _, err := app.Select("desk"); err != nil {
			return err
		}
		ready = true
		return ctx.Err()
	}).OnBootstrap(func(ctx context.Context, _ *forest.Container) error {
		bootstrapped.Add(1)
		return ctx.Err()
	})
	app = forest.New([]*forest.Module{mod}, forest.WithHealthCheck(false))
	app.Router().GET("/tickets/:id", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ready || r.PathValue("id") != "42" {
			t.Error("request saw incomplete startup")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() {
			<-start
			var err error
			switch i % 4 {
			case 0:
				err = app.Init(nil)
			case 1:
				err = app.Bootstrap(nil)
			default:
				w := httptest.NewRecorder()
				app.ServeHTTP(w, httptest.NewRequest("GET", "/tickets/42", nil))
				if w.Code != 204 {
					t.Errorf("got %d: %s", w.Code, w.Body)
				}
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	if initialized.Load() != 1 || bootstrapped.Load() != 1 || len(app.Routes()) != 1 {
		t.Fatalf("init=%d bootstrap=%d routes=%d", initialized.Load(), bootstrapped.Load(), len(app.Routes()))
	}
}

func TestConcurrentStartupFailure(t *testing.T) {
	for _, phase := range []string{"init", "bootstrap"} {
		t.Run(phase, func(t *testing.T) {
			var calls atomic.Int32
			fail := errors.New("internal dependency failed")
			release := make(chan struct{})
			hook := func(context.Context, *forest.Container) error {
				calls.Add(1)
				<-release
				return fail
			}
			mod := forest.NewModule("broken")
			if phase == "init" {
				mod.OnInit(hook)
			} else {
				mod.OnBootstrap(hook)
			}
			app := forest.New([]*forest.Module{mod})
			const n = 24
			errs := make(chan error, n)
			var started sync.WaitGroup
			started.Add(n)
			for range n {
				go func() {
					started.Done()
					errs <- app.Bootstrap(nil)
				}()
			}
			started.Wait()
			close(release)
			for range n {
				if err := <-errs; !errors.Is(err, fail) {
					t.Fatalf("startup returned %v", err)
				}
			}
			if err := app.Bootstrap(nil); !errors.Is(err, fail) {
				t.Fatal(err)
			}
			if phase == "init" {
				w := httptest.NewRecorder()
				app.ServeHTTP(w, httptest.NewRequest("GET", "/health", nil))
				if w.Code != 500 || strings.Contains(w.Body.String(), fail.Error()) {
					t.Fatalf("got %d %q", w.Code, w.Body.String())
				}
			}
			if calls.Load() != 1 {
				t.Fatalf("failed hook ran %d times", calls.Load())
			}
		})
	}
}

func TestCanceledFirstRequestDoesNotCancelStartup(t *testing.T) {
	mod := forest.NewModule("start").OnInit(func(ctx context.Context, _ *forest.Container) error { return ctx.Err() })
	app := forest.New([]*forest.Module{mod})
	app.Router().GET("/request", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !errors.Is(r.Context().Err(), context.Canceled) {
			t.Error("handler lost request cancellation")
		}
		w.WriteHeader(204)
	}))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/request", nil))
	if w.Code != 204 {
		t.Fatalf("got %d: %s", w.Code, w.Body)
	}
	if err := app.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	explicit := forest.New([]*forest.Module{mod})
	if err := explicit.Init(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("explicit startup lost cancellation: %v", err)
	}
}

func TestStartupPanicCannotPublishSuccess(t *testing.T) {
	app := forest.New([]*forest.Module{forest.NewModule("broken").OnInit(func(context.Context, *forest.Container) error { panic("failed hook") })})
	func() {
		defer func() {
			if got := recover(); got != "failed hook" {
				t.Fatalf("unexpected panic: %v", got)
			}
		}()
		_ = app.Init(t.Context())
	}()
	if err := app.Init(t.Context()); err == nil {
		t.Fatal("partly initialized app reported success")
	}
}
