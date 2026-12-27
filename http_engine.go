package forest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// HTTPEngine constructs a fresh server for a managed [App.ListenContext] call.
// NewServer should validate configuration without starting a listener.
type HTTPEngine interface {
	NewServer(HTTPServerConfig) (HTTPServer, error)
}

// HTTPServerConfig carries the application and its HTTP settings to an engine.
// Handler includes routing, guards, middleware and the request-scoped container.
type HTTPServerConfig struct {
	Handler           http.Handler
	ReadHeaderTimeout time.Duration
	Logger            *slog.Logger
}

// HTTPServer serves a single listener. Serve blocks until the listener stops
// accepting requests and returns nil or [http.ErrServerClosed] on normal shutdown.
// Shutdown must stop accepting, drain active requests within the supplied budget
// and tolerate being called before, during or after Serve. In particular, a Serve
// call after Shutdown must return immediately. [http.Server] implements this contract.
type HTTPServer interface {
	Serve(net.Listener) error
	Shutdown(context.Context) error
}

// WithHTTPEngine selects the server used by [App.Listen] and [App.ListenContext].
// The default (nil) uses [http.Server]. Calling [App.ServeHTTP] directly always
// uses the caller's own HTTP server.
func WithHTTPEngine(engine HTTPEngine) Option {
	return func(a *App) { a.httpEngine = engine }
}

func (a *App) newHTTPServer() (HTTPServer, error) {
	if a.httpEngine == nil {
		return &http.Server{Handler: a, ReadHeaderTimeout: a.readTimeout}, nil
	}
	srv, err := a.httpEngine.NewServer(HTTPServerConfig{
		Handler: a, ReadHeaderTimeout: a.readTimeout, Logger: a.logger,
	})
	if err != nil {
		return nil, fmt.Errorf("forest: create HTTP server: %w", err)
	}
	if srv == nil {
		return nil, errors.New("forest: HTTP engine returned a nil server")
	}
	return srv, nil
}

// Serve can return as soon as Shutdown closes the listener. Keep ListenContext
// alive until the caller that won Close has finished draining and running hooks.
type httpRun struct {
	server HTTPServer
	done   chan error
}
