package forest_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
)

type engineFunc func(forest.HTTPServerConfig) (forest.HTTPServer, error)

func (f engineFunc) NewServer(cfg forest.HTTPServerConfig) (forest.HTTPServer, error) {
	return f(cfg)
}

type stubServer struct {
	serve    func(net.Listener) error
	shutdown func(context.Context) error
}

func (s stubServer) Serve(ln net.Listener) error        { return s.serve(ln) }
func (s stubServer) Shutdown(ctx context.Context) error { return s.shutdown(ctx) }

func TestHTTPEngineLifecycle(t *testing.T) {
	for _, mode := range []string{"cancel", "close"} {
		t.Run(mode, func(t *testing.T) {
			var app *forest.App
			var events []string
			record := func(event string) func(context.Context, *forest.Container) error {
				return func(context.Context, *forest.Container) error {
					events = append(events, event)
					return nil
				}
			}
			mod := forest.NewModule("lifecycle").
				OnBootstrap(record("bootstrap")).
				OnShutdown(record("withdraw")).
				OnDestroy(record("destroy"))
			logger := slog.New(slog.DiscardHandler)
			ready := make(chan string, 1)
			drainErr := errors.New("drain failed")
			engine := engineFunc(func(cfg forest.HTTPServerConfig) (forest.HTTPServer, error) {
				if cfg.Handler != app || cfg.Logger != logger || cfg.ReadHeaderTimeout != 0 {
					t.Errorf("wrong server config: %+v", cfg)
				}
				events = append(events, "create")
				srv := &http.Server{Handler: cfg.Handler}
				return stubServer{
					serve: func(ln net.Listener) error {
						ready <- ln.Addr().String()
						return srv.Serve(ln)
					},
					shutdown: func(ctx context.Context) error {
						if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil || !app.IsShuttingDown() {
							t.Error("missing fresh shutdown budget or readiness transition")
						}
						if err := srv.Shutdown(ctx); err != nil {
							return err
						}
						events = append(events, "drain")
						return drainErr
					},
				}, nil
			})
			app = forest.New([]*forest.Module{mod},
				forest.WithHTTPEngine(engine), forest.WithReadTimeout(0), forest.WithLogger(logger))
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- app.ListenContext(ctx, "127.0.0.1:0") }()
			var addr string
			select {
			case addr = <-ready:
			case err := <-done:
				t.Fatalf("listener stopped early: %v", err)
			case <-ctx.Done():
				t.Fatal("listener did not start")
			}
			client := &http.Client{Timeout: 2 * time.Second}
			resp, err := client.Get("http://" + addr + "/ready")
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatalf("readiness returned %d", resp.StatusCode)
			}
			if err := app.ListenContext(ctx, "127.0.0.1:0"); err == nil {
				t.Fatal("second listener replaced the first")
			}
			if mode == "cancel" {
				cancel()
			} else if err := app.CloseWithSignal(ctx, "SIGTERM"); !errors.Is(err, drainErr) {
				t.Fatalf("CloseWithSignal returned %v", err)
			}
			select {
			case err := <-done:
				if !errors.Is(err, drainErr) {
					t.Fatalf("lost shutdown error: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("listener did not exit")
			}
			if err := app.Close(nil); err != nil {
				t.Fatalf("repeat close: %v", err)
			}
			if !slices.Equal(events, []string{"bootstrap", "create", "withdraw", "drain", "destroy"}) {
				t.Fatalf("events: %v", events)
			}
		})
	}
}

func TestHTTPEngineBindRetryAndErrors(t *testing.T) {
	serveErr := errors.New("serve failed")
	closeErr := errors.New("shutdown failed")
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	var listener net.Listener
	engine := engineFunc(func(cfg forest.HTTPServerConfig) (forest.HTTPServer, error) {
		if cfg.ReadHeaderTimeout != time.Second {
			t.Error("read header timeout lost")
		}
		return stubServer{
			serve:    func(ln net.Listener) error { listener = ln; return serveErr },
			shutdown: func(context.Context) error { return closeErr },
		}, nil
	})
	app := forest.New(nil, forest.WithHTTPEngine(engine), forest.WithReadTimeout(time.Second))
	if err := app.ListenContext(t.Context(), busy.Addr().String()); err == nil || listener != nil || app.IsShuttingDown() {
		t.Fatalf("bind failure did not leave app retryable: %v", err)
	}
	err = app.ListenContext(t.Context(), "127.0.0.1:0")
	if !errors.Is(err, serveErr) || !errors.Is(err, closeErr) {
		t.Fatalf("lost failure: %v", err)
	}
	if err := listener.Close(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("listener remained open: %v", err)
	}
}

func TestHTTPEngineCreationFailureAndEarlyClose(t *testing.T) {
	fail := errors.New("invalid configuration")
	for _, mode := range []string{"error", "nil", "closed"} {
		t.Run(mode, func(t *testing.T) {
			var app *forest.App
			drained := false
			engine := engineFunc(func(forest.HTTPServerConfig) (forest.HTTPServer, error) {
				switch mode {
				case "error":
					return nil, fail
				case "nil":
					return nil, nil
				}
				if err := app.Close(nil); err != nil {
					t.Fatal(err)
				}
				return stubServer{shutdown: func(context.Context) error { drained = true; return nil }}, nil
			})
			app = forest.New(nil, forest.WithHTTPEngine(engine))
			err := app.ListenContext(t.Context(), "127.0.0.1:0")
			switch {
			case !app.IsShuttingDown():
				t.Fatal("failed engine left app running")
			case mode == "closed" && (err != nil || !drained),
				mode == "error" && !errors.Is(err, fail),
				mode == "nil" && err == nil:
				t.Fatalf("shutdown=%v drained=%v err=%v", app.IsShuttingDown(), drained, err)
			}
		})
	}
}
