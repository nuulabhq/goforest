package forest

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"
)

// HTTPEngine constructs a fresh server for a managed [App.ListenContext],
// [App.ServeListener], [App.ServeListeners], or [App.Start] call.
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

	// RuntimeManaged tells the engine that the application owns the process
	// GC and memory settings. The engine must skip its own runtime tuning.
	RuntimeManaged bool

	// Optional settings populated from ServerConfig / ListenerConfig.
	ReadTimeout    time.Duration
	WriteTimeout   time.Duration
	IdleTimeout    time.Duration
	MaxHeaderBytes int
	TLSConfig      *tls.Config
	HTTP2          *http.HTTP2Config
	EnableH2C      bool
	DisableHTTP2   bool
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

// WithHTTPEngine selects the server used by managed listener methods such as
// [App.Listen], [App.ListenContext], [App.ServeListener], and [App.Start].
// The default (nil) uses [http.Server]. Calling [App.ServeHTTP] directly always
// uses the caller's own HTTP server.
func WithHTTPEngine(engine HTTPEngine) Option {
	return func(a *App) { a.httpMode, a.httpEngine = "", engine }
}

func (a *App) newHTTPServer() (HTTPServer, error) {
	p, err := a.prepareListenerConfig(ListenerConfig{Network: "tcp", Addr: ":8080"})
	if err != nil {
		return nil, err
	}
	p.selectRoutes(a.tree)
	return a.newHTTPServerFor(p)
}

func (a *App) newHTTPServerFor(p preparedListener) (HTTPServer, error) {
	readHeaderTimeout := a.readTimeout
	if p.serverCfg.ReadHeaderTimeout > 0 {
		readHeaderTimeout = p.serverCfg.ReadHeaderTimeout
	}
	idleTimeout := p.serverCfg.IdleTimeout
	if idleTimeout == 0 && !p.serverCfg.DisableIdleTimeout {
		idleTimeout = defaultIdleTimeout
	}

	var handler http.Handler = a
	if p.cfg.BufferedOnly {
		handler = bufferedRoutes{a}
	}
	if p.engine == nil {
		if !p.cfg.BufferedOnly {
			handler = http.HandlerFunc(a.serveManaged)
		}
		protocols := new(http.Protocols)
		protocols.SetHTTP1(true)
		if p.isTLS {
			protocols.SetHTTP2(!p.disableH2)
		} else if p.enableH2C {
			protocols.SetUnencryptedHTTP2(true)
		}

		errLog := p.serverCfg.ErrorLog
		if errLog == nil && a.logger != nil {
			errLog = slog.NewLogLogger(a.logger.Handler(), slog.LevelWarn)
		}

		var srvTLS *tls.Config
		if p.tlsConfig != nil {
			srvTLS = p.tlsConfig.Clone()
		}

		srv := &http.Server{
			Handler:                      handler,
			ReadHeaderTimeout:            readHeaderTimeout,
			ReadTimeout:                  p.serverCfg.ReadTimeout,
			WriteTimeout:                 p.serverCfg.WriteTimeout,
			IdleTimeout:                  idleTimeout,
			MaxHeaderBytes:               p.serverCfg.MaxHeaderBytes,
			TLSConfig:                    srvTLS,
			HTTP2:                        p.serverCfg.HTTP2,
			Protocols:                    protocols,
			BaseContext:                  p.serverCfg.BaseContext,
			ConnContext:                  p.serverCfg.ConnContext,
			ConnState:                    p.serverCfg.ConnState,
			ErrorLog:                     errLog,
			DisableGeneralOptionsHandler: p.serverCfg.DisableGeneralOptionsHandler,
		}
		return srv, nil
	}

	var engTLS *tls.Config
	if p.tlsConfig != nil {
		engTLS = p.tlsConfig.Clone()
	}
	_, hasDefaults := p.engine.(engineRuntimeSettings)
	srv, err := p.engine.NewServer(HTTPServerConfig{
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		Logger:            a.logger,
		RuntimeManaged:    hasDefaults || a.performance != (PerformanceConfig{}),
		ReadTimeout:       p.serverCfg.ReadTimeout,
		WriteTimeout:      p.serverCfg.WriteTimeout,
		IdleTimeout:       p.serverCfg.IdleTimeout,
		MaxHeaderBytes:    p.serverCfg.MaxHeaderBytes,
		TLSConfig:         engTLS,
		HTTP2:             p.serverCfg.HTTP2,
		EnableH2C:         p.enableH2C,
		DisableHTTP2:      p.disableH2,
	})
	if err != nil {
		return nil, fmt.Errorf("forest: create HTTP server: %w", err)
	}
	if srv == nil {
		return nil, errors.New("forest: HTTP engine returned a nil server")
	}
	return srv, nil
}

// Serve can return as soon as Shutdown closes the listener. Keep managed
// callers alive until the caller that won Close has finished draining and
// running hooks.
type httpRun struct {
	endpoints    []*managedEndpoint
	serversReady bool
	done         chan error
}

// shutdown drains all managed HTTP servers concurrently within ctx and ensures
// paused listeners are unblocked.
func (r *httpRun) shutdown(ctx context.Context, serversReady bool) error {
	if r == nil || len(r.endpoints) == 0 {
		return nil
	}
	if !serversReady {
		for _, ep := range r.endpoints {
			if ep.pause != nil {
				_ = ep.pause.Close()
			}
		}
		return nil
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, ep := range r.endpoints {
		if ep.server == nil {
			if ep.pause != nil {
				_ = ep.pause.Close()
			}
			continue
		}
		wg.Add(1)
		go func(endpoint *managedEndpoint) {
			defer wg.Done()
			if err := endpoint.server.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
			// Ensure the listener (including paused Accept loops) is closed even if
			// Shutdown raced with Serve registration or used a custom stub server.
			if endpoint.pause != nil {
				_ = endpoint.pause.Close()
			}
		}(ep)
	}
	wg.Wait()
	return errors.Join(errs...)
}
