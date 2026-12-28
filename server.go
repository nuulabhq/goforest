package forest

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const defaultIdleTimeout = 120 * time.Second

// ErrH2CUnsupported is returned when EnableH2C is requested on a listener whose
// configured HTTPEngine does not support unencrypted HTTP/2.
var ErrH2CUnsupported = errors.New("forest: unencrypted HTTP/2 (h2c) requires the standard net/http server or an h2c-capable engine")

// ErrUnsupportedServerOption is returned when a ServerConfig field specific to
// the standard net/http server is set for a listener using a custom HTTPEngine
// that does not implement ServerConfigEngine.
var ErrUnsupportedServerOption = errors.New("forest: custom HTTP engine does not support ServerConfig option")

// H2CEngine may be implemented by a custom HTTPEngine to advertise support for
// explicit unencrypted HTTP/2 (h2c) when ServerConfig.EnableH2C or
// ListenerConfig.EnableH2C is enabled.
type H2CEngine interface {
	SupportsH2C() bool
}

// ServerConfigEngine may be implemented by a custom HTTPEngine that honors all
// optional ServerConfig settings passed via HTTPServerConfig.
type ServerConfigEngine interface {
	SupportsServerConfig() bool
}

// ServerConfig configures Forest's managed standard net/http server(s).
// Zero values select sensible defaults. Negative timeouts or limits fail
// validation at App.Init or managed listener startup.
//
// When used with a custom HTTPEngine (such as fastengine), only
// ReadHeaderTimeout, TLSConfig, and DisableHTTP2 are applied automatically;
// setting other net/http-specific options fails with ErrUnsupportedServerOption
// unless the engine implements ServerConfigEngine.
type ServerConfig struct {
	// ReadHeaderTimeout bounds reading request headers. Zero inherits
	// WithReadTimeout (default 15s).
	ReadHeaderTimeout time.Duration
	// ReadTimeout bounds reading the entire request, including its body.
	// Zero disables the full-request read deadline (recommended for streaming
	// and large uploads; use ReadHeaderTimeout to defend against slowloris).
	ReadTimeout time.Duration
	// WriteTimeout bounds writing the response. Zero disables it (recommended
	// when serving SSE, WebSockets, or long streams).
	WriteTimeout time.Duration
	// IdleTimeout bounds waiting for the next request on a keep-alive
	// connection. Defaults to 120s when zero unless DisableIdleTimeout is true.
	IdleTimeout time.Duration
	// DisableIdleTimeout leaves http.Server.IdleTimeout at zero.
	DisableIdleTimeout bool
	// MaxHeaderBytes limits the maximum size of request headers. Zero uses
	// http.DefaultMaxHeaderBytes (1 MiB).
	MaxHeaderBytes int
	// DisableHTTP2 disables HTTP/2 ALPN negotiation on TLS listeners, serving
	// HTTP/1.1 only. By default TLS listeners negotiate "h2" and "http/1.1".
	DisableHTTP2 bool
	// EnableH2C explicitly enables unencrypted HTTP/2 (h2c) alongside HTTP/1.1
	// on plaintext TCP and Unix listeners. Disabled by default.
	EnableH2C bool
	// HTTP2 configures HTTP/2 parameters on the standard net/http server.
	HTTP2 *http.HTTP2Config
	// TLSConfig provides default TLS configuration for TLS listeners when a
	// listener does not provide its own TLSConfig (unless DisableTLS is true on
	// that listener). Forest clones this config before applying defaults such as
	// MinVersion (TLS 1.2) and ALPN NextProtos.
	TLSConfig *tls.Config
	// BaseContext optionally supplies the base context for incoming requests.
	BaseContext func(net.Listener) context.Context
	// ConnContext optionally modifies the context used for a new connection.
	ConnContext func(ctx context.Context, c net.Conn) context.Context
	// ConnState optionally observes connection state transitions.
	ConnState func(net.Conn, http.ConnState)
	// ErrorLog optionally receives net/http server error logs. When nil,
	// Forest bridges net/http error logs to the App's slog.Logger at Warn level.
	ErrorLog *log.Logger
	// DisableGeneralOptionsHandler passes "OPTIONS *" requests to the App.
	DisableGeneralOptionsHandler bool
}

// WithServerConfig configures timeouts, protocol settings (HTTP/2, explicit h2c),
// TLS defaults, and net/http server hooks for Forest's managed servers.
func WithServerConfig(cfg ServerConfig) Option {
	return func(a *App) {
		if err := validateServerConfig(cfg); err != nil {
			a.serverConfigErr = err
			return
		}
		cp := cfg
		if cfg.TLSConfig != nil {
			cp.TLSConfig = cfg.TLSConfig.Clone()
		}
		if cfg.HTTP2 != nil {
			h2 := *cfg.HTTP2
			cp.HTTP2 = &h2
		}
		a.serverCfg = &cp
		a.serverConfigErr = nil
		if cfg.ReadHeaderTimeout > 0 {
			a.readTimeout = cfg.ReadHeaderTimeout
		}
	}
}

func validateServerConfig(cfg ServerConfig) error {
	if cfg.ReadHeaderTimeout < 0 {
		return fmt.Errorf("forest: ServerConfig.ReadHeaderTimeout cannot be negative (%s)", cfg.ReadHeaderTimeout)
	}
	if cfg.ReadTimeout < 0 {
		return fmt.Errorf("forest: ServerConfig.ReadTimeout cannot be negative (%s)", cfg.ReadTimeout)
	}
	if cfg.WriteTimeout < 0 {
		return fmt.Errorf("forest: ServerConfig.WriteTimeout cannot be negative (%s)", cfg.WriteTimeout)
	}
	if cfg.IdleTimeout < 0 {
		return fmt.Errorf("forest: ServerConfig.IdleTimeout cannot be negative (%s)", cfg.IdleTimeout)
	}
	if cfg.MaxHeaderBytes < 0 {
		return fmt.Errorf("forest: ServerConfig.MaxHeaderBytes cannot be negative (%d)", cfg.MaxHeaderBytes)
	}
	return nil
}

func checkCustomEngineServerConfig(engine HTTPEngine, sc ServerConfig) error {
	if sce, ok := engine.(ServerConfigEngine); ok && sce.SupportsServerConfig() {
		return nil
	}
	var unsupported []string
	if sc.ReadTimeout != 0 {
		unsupported = append(unsupported, "ReadTimeout")
	}
	if sc.WriteTimeout != 0 {
		unsupported = append(unsupported, "WriteTimeout")
	}
	if sc.IdleTimeout != 0 {
		unsupported = append(unsupported, "IdleTimeout")
	}
	if sc.DisableIdleTimeout {
		unsupported = append(unsupported, "DisableIdleTimeout")
	}
	if sc.MaxHeaderBytes != 0 {
		unsupported = append(unsupported, "MaxHeaderBytes")
	}
	if sc.HTTP2 != nil {
		unsupported = append(unsupported, "HTTP2")
	}
	if sc.BaseContext != nil {
		unsupported = append(unsupported, "BaseContext")
	}
	if sc.ConnContext != nil {
		unsupported = append(unsupported, "ConnContext")
	}
	if sc.ConnState != nil {
		unsupported = append(unsupported, "ConnState")
	}
	if sc.ErrorLog != nil {
		unsupported = append(unsupported, "ErrorLog")
	}
	if sc.DisableGeneralOptionsHandler {
		unsupported = append(unsupported, "DisableGeneralOptionsHandler")
	}
	if len(unsupported) > 0 {
		return fmt.Errorf("%w: %s (configure the engine directly or use the standard net/http server)", ErrUnsupportedServerOption, strings.Join(unsupported, ", "))
	}
	return nil
}

// ListenerConfig describes one managed endpoint served by an App.
// Supply either Listener (an existing net.Listener) or Addr (with Network
// defaulting to "tcp"; use "unix" for Unix domain sockets).
type ListenerConfig struct {
	// Name identifies this listener in logs, ServerHandle.Listeners, and errors.
	// Optional; defaults to the bound address.
	Name string

	// Network is the net.Listen network ("tcp", "tcp4", "tcp6", "unix").
	// Defaults to "tcp" when Listener is nil.
	Network string

	// Addr is the address or Unix socket path to bind when Listener is nil.
	Addr string

	// Listener supplies an already-bound net.Listener. When set, Network and
	// Addr are ignored for binding, and Forest closes it on shutdown.
	Listener net.Listener

	// SocketMode sets permissions on a newly bound Unix domain socket
	// (for example 0o600 or 0o660). Zero leaves the OS umask default.
	SocketMode fs.FileMode

	// KeepSocketFile prevents automatic removal of a Unix socket file created
	// by Forest when the listener closes.
	KeepSocketFile bool

	// TLS marks a caller-supplied Listener as already terminating TLS (for
	// example from tls.Listen or tls.NewListener), so Forest configures HTTP/2
	// support and reports TLS=true without wrapping the listener in TLS again.
	TLS bool

	// DisableTLS opts this listener out of a server-level ServerConfig.TLSConfig,
	// allowing mixed plaintext (TCP, h2c, or Unix) and TLS listeners on the same App.
	DisableTLS bool

	// TLSConfig wraps this listener in TLS. On the standard net/http server,
	// HTTP/2 is negotiated via ALPN unless DisableHTTP2 is true.
	TLSConfig *tls.Config

	// CertFile and KeyFile load a TLS certificate pair for this listener.
	CertFile string
	KeyFile  string

	// DisableHTTP2 disables HTTP/2 ALPN negotiation on this TLS listener.
	DisableHTTP2 bool

	// EnableH2C explicitly enables unencrypted HTTP/2 (h2c) alongside HTTP/1.1
	// on this plaintext listener. Mutually exclusive with TLS.
	EnableH2C bool

	// Engine optionally overrides the App's HTTPEngine for this listener only.
	Engine HTTPEngine

	// Mode overrides WithHTTPMode for this listener. An explicit Engine
	// without a Mode pins that engine. HTTPDefault uses net/http even if
	// the App has a custom engine.
	Mode HTTPMode

	// BufferedOnly exposes only routes marked with RouteBuilder.Buffered,
	// even when HTTPAuto selects net/http. Other matches return 404.
	BufferedOnly bool

	// Server optionally overrides the App's ServerConfig for this listener only.
	Server *ServerConfig
}

// ListenerInfo describes an active bound listener managed by a ServerHandle.
type ListenerInfo struct {
	Name         string
	Network      string
	Addr         net.Addr
	TLS          bool
	H2C          bool
	Engine       string // "net/http" or the concrete type of the selected engine.
	EngineReason string // Startup decision, including any automatic fallback.
	BufferedOnly bool
}

// ServerHandle controls one or more running managed listeners for an App.
type ServerHandle struct {
	app       *App
	infos     []ListenerInfo
	endpoints []*managedEndpoint
	paused    atomic.Bool
	done      chan struct{}
	err       error
}

// Listeners returns metadata for each bound listener in configuration order.
func (h *ServerHandle) Listeners() []ListenerInfo {
	if h == nil {
		return nil
	}
	out := make([]ListenerInfo, len(h.infos))
	copy(out, h.infos)
	return out
}

// Addrs returns the bound net.Addr for each listener in configuration order.
func (h *ServerHandle) Addrs() []net.Addr {
	if h == nil {
		return nil
	}
	out := make([]net.Addr, len(h.infos))
	for i, info := range h.infos {
		out[i] = info.Addr
	}
	return out
}

// Pause temporarily stops accepting new connections across all managed listeners
// without closing the listening sockets or interrupting in-flight requests.
// Safe to call repeatedly or concurrently.
func (h *ServerHandle) Pause() {
	if h == nil {
		return
	}
	h.paused.Store(true)
	for _, ep := range h.endpoints {
		if ep.pause != nil {
			ep.pause.Pause()
		}
	}
}

// Resume resumes accepting new connections across all managed listeners.
// Safe to call repeatedly or concurrently.
func (h *ServerHandle) Resume() {
	if h == nil {
		return
	}
	h.paused.Store(false)
	for _, ep := range h.endpoints {
		if ep.pause != nil {
			ep.pause.Resume()
		}
	}
}

// IsPaused reports whether connection acceptance is currently paused.
func (h *ServerHandle) IsPaused() bool {
	if h == nil {
		return false
	}
	return h.paused.Load()
}

// Shutdown initiates a coordinated graceful shutdown of the App and all managed
// listeners using ctx as the drain budget (or the App's shutdown timeout when
// ctx is nil). Lifecycle hooks execute once.
func (h *ServerHandle) Shutdown(ctx context.Context) error {
	if h == nil || h.app == nil {
		return nil
	}
	return h.app.Close(ctx)
}

// Wait blocks until all managed listeners have stopped and shutdown hooks have
// finished, returning the combined serve/shutdown error if any. Safe to call
// concurrently or multiple times.
func (h *ServerHandle) Wait() error {
	if h == nil {
		return nil
	}
	<-h.done
	return h.err
}

// ServeListener bootstraps the app and serves HTTP on a caller-supplied
// net.Listener until ctx is canceled, Close is called, or the server exits.
// It runs the full Forest lifecycle (Bootstrap, graceful drain, shutdown hooks)
// and closes ln on exit. For an already TLS-wrapped listener, use
// ServeListeners or Start with ListenerConfig{Listener: ln, TLS: true}.
func (a *App) ServeListener(ctx context.Context, ln net.Listener) error {
	if ln == nil {
		return errors.New("forest: nil listener passed to ServeListener")
	}
	return a.ServeListeners(ctx, ListenerConfig{Listener: ln})
}

// ListenTLS initializes, bootstraps, serves HTTPS (with HTTP/2 ALPN negotiation
// on the default server) on addr, and shuts down gracefully on SIGINT or SIGTERM.
func (a *App) ListenTLS(addr, certFile, keyFile string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return a.ListenTLSContext(ctx, addr, certFile, keyFile)
}

// ListenTLSContext bootstraps the app and serves HTTPS (with HTTP/2 ALPN
// negotiation on the default server) on addr until ctx is canceled, Close is
// called, or the server exits.
func (a *App) ListenTLSContext(ctx context.Context, addr, certFile, keyFile string) error {
	if addr == "" {
		addr = ":8443"
	}
	return a.ServeListeners(ctx, ListenerConfig{
		Network:  "tcp",
		Addr:     addr,
		CertFile: certFile,
		KeyFile:  keyFile,
	})
}

// ListenTLSConfig bootstraps the app and serves HTTPS using tlsCfg on addr
// until ctx is canceled, Close is called, or the server exits.
func (a *App) ListenTLSConfig(ctx context.Context, addr string, tlsCfg *tls.Config) error {
	if tlsCfg == nil {
		return errors.New("forest: nil tls.Config passed to ListenTLSConfig")
	}
	if addr == "" {
		addr = ":8443"
	}
	return a.ServeListeners(ctx, ListenerConfig{
		Network:   "tcp",
		Addr:      addr,
		TLSConfig: tlsCfg,
	})
}

// ListenUnix initializes, bootstraps, serves HTTP on a Unix domain socket at
// socketPath, and shuts down gracefully on SIGINT or SIGTERM.
func (a *App) ListenUnix(socketPath string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return a.ListenUnixContext(ctx, socketPath)
}

// ListenUnixContext bootstraps the app and serves HTTP on a Unix domain socket
// at socketPath until ctx is canceled, Close is called, or the server exits.
// Stale socket files (confirmed by ECONNREFUSED) are removed before binding,
// and the socket file is removed automatically when the listener closes.
func (a *App) ListenUnixContext(ctx context.Context, socketPath string) error {
	return a.ServeListeners(ctx, ListenerConfig{
		Network: "unix",
		Addr:    socketPath,
	})
}

// ServeListeners bootstraps the app, binds all configured listeners, and serves
// them concurrently until ctx is canceled, Close is called, or any listener
// exits unexpectedly. If binding fails before startup completes, opened
// listeners are cleaned up and the app remains retryable.
//
// Shutdown drains all listeners concurrently within the shutdown timeout and
// invokes lifecycle hooks (BeforeShutdown, OnModuleDestroy, OnAppShutdown) once.
func (a *App) ServeListeners(ctx context.Context, listeners ...ListenerConfig) error {
	h, err := a.Start(ctx, listeners...)
	if err != nil {
		return err
	}
	return h.Wait()
}

// Start bootstraps the app, binds and validates all configured listeners,
// starts serving in the background, and returns a *ServerHandle for inspecting
// bound addresses, pausing/resuming acceptance, waiting, or triggering shutdown.
func (a *App) Start(ctx context.Context, listeners ...ListenerConfig) (*ServerHandle, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if a.IsShuttingDown() {
		return nil, http.ErrServerClosed
	}
	if len(listeners) == 0 {
		return nil, errors.New("forest: at least one ListenerConfig is required")
	}
	if err := a.configValidationError(); err != nil {
		return nil, err
	}

	// Pre-validate listener configurations (cert loading, TLS/H2C conflicts,
	// server overrides, engine compatibility) before bootstrapping or binding.
	prepared := make([]preparedListener, len(listeners))
	for i, cfg := range listeners {
		p, err := a.prepareListenerConfig(cfg)
		if err != nil {
			return nil, err
		}
		prepared[i] = p
	}

	if err := a.Bootstrap(ctx); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	for i := range prepared {
		prepared[i].selectRoutes(a.tree)
	}
	policy, err := a.performance.resolve(prepared)
	if err != nil {
		return nil, err
	}

	// Bind all non-supplied listeners before claiming httpRun so bind failures
	// leave the app retryable and never leave partial listeners dangling.
	endpoints := make([]*managedEndpoint, 0, len(prepared))
	closeOpened := func() {
		for _, ep := range endpoints {
			if ep.owned && ep.rawLn != nil {
				_ = ep.rawLn.Close()
			}
		}
	}
	for _, p := range prepared {
		ep, err := bindListener(ctx, p)
		if err != nil {
			closeOpened()
			return nil, err
		}
		endpoints = append(endpoints, ep)
	}

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		closeOpened()
		return nil, http.ErrServerClosed
	}
	if a.httpRun != nil {
		a.mu.Unlock()
		closeOpened()
		return nil, errors.New("forest: HTTP listener already started")
	}
	run := &httpRun{
		done:      make(chan error, 1),
		endpoints: endpoints,
	}
	a.httpRun = run
	a.mu.Unlock()

	closeAllRaw := func() {
		for _, ep := range endpoints {
			if ep.pause != nil {
				_ = ep.pause.Close()
			} else if ep.rawLn != nil {
				_ = ep.rawLn.Close()
			}
		}
	}

	// If ctx was canceled while binding, run graceful shutdown hooks once and
	// return cleanly without starting Accept loops.
	if err := ctx.Err(); err != nil {
		closeAllRaw()
		_ = a.Close(nil)
		shutdownErr := <-run.done
		return nil, errors.Join(err, shutdownErr)
	}

	// Construct an HTTPServer for each listener.
	created := make([]HTTPServer, 0, len(endpoints))
	for _, ep := range endpoints {
		srv, err := a.newHTTPServerFor(ep.prepared)
		if err != nil {
			// Shut down any servers already created in this batch, close listeners,
			// and complete App.Close so shutdown hooks run cleanly.
			if len(created) > 0 {
				cleanupCtx, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
				for _, s := range created {
					_ = s.Shutdown(cleanupCtx)
				}
				cancel()
			}
			closeAllRaw()
			_ = a.Close(nil)
			shutdownErr := <-run.done
			return nil, errors.Join(err, shutdownErr)
		}
		ep.server = srv
		created = append(created, srv)
	}

	a.mu.Lock()
	if a.closed {
		// External Close started or finished while engines were being created.
		a.mu.Unlock()
		cleanupCtx, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
		var drainErr error
		for _, s := range created {
			if err := s.Shutdown(cleanupCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
				drainErr = errors.Join(drainErr, err)
			}
		}
		cancel()
		closeAllRaw()
		shutdownErr := <-run.done
		finalErr := errors.Join(drainErr, shutdownErr)
		h := &ServerHandle{
			app:       a,
			infos:     buildListenerInfos(endpoints),
			endpoints: endpoints,
			done:      make(chan struct{}),
			err:       finalErr,
		}
		close(h.done)
		return h, nil
	}
	run.serversReady = true
	a.mu.Unlock()

	policy.Apply(a.logger, "forest")
	infos := buildListenerInfos(endpoints)
	h := &ServerHandle{
		app:       a,
		infos:     infos,
		endpoints: endpoints,
		done:      make(chan struct{}),
	}

	for _, info := range infos {
		a.logger.Info("forest server started",
			"app", a.name,
			"version", a.version,
			"listener", info.Name,
			"network", info.Network,
			"addr", info.Addr.String(),
			"tls", info.TLS,
			"h2c", info.H2C,
			"engine", info.Engine, "engine_reason", info.EngineReason, "buffered_only", info.BufferedOnly,
			"routes", len(a.tree.routes),
		)
	}

	stopCancel := context.AfterFunc(ctx, func() {
		a.logger.Info("forest shutting down gracefully")
		_ = a.Close(nil)
	})

	serveErrs := make([]error, len(endpoints))
	var wg sync.WaitGroup
	wg.Add(len(endpoints))
	for i, ep := range endpoints {
		go func(idx int, endpoint *managedEndpoint) {
			defer wg.Done()
			defer func() {
				if endpoint.serveLn != nil {
					_ = endpoint.serveLn.Close()
				}
			}()
			err := endpoint.server.Serve(endpoint.serveLn)
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				serveErrs[idx] = err
			}
			// If any listener exits (error or closed externally), trigger coordinated
			// shutdown so all peer listeners drain and hooks run once.
			if !a.IsShuttingDown() {
				go func() { _ = a.Close(nil) }()
			}
		}(i, ep)
	}

	go func() {
		defer close(h.done)
		wg.Wait()
		stopCancel()
		// Ensure Close has run even if every Serve returned cleanly.
		_ = a.Close(nil)
		shutdownErr := <-run.done
		closeAllRaw()

		var combined error
		for _, err := range serveErrs {
			if err != nil {
				combined = errors.Join(combined, err)
			}
		}
		if shutdownErr != nil {
			combined = errors.Join(combined, shutdownErr)
		}
		h.err = combined
	}()

	return h, nil
}

func (a *App) configValidationError() error {
	return errors.Join(a.serverConfigErr, a.proxyConfigErr, a.performance.validate())
}

type preparedListener struct {
	cfg          ListenerConfig
	serverCfg    ServerConfig
	engine       HTTPEngine
	engineReason string
	tlsConfig    *tls.Config
	enableH2C    bool
	disableH2    bool
	isTLS        bool
	wrapTLS      bool
}

func (a *App) prepareListenerConfig(cfg ListenerConfig) (preparedListener, error) {
	if cfg.Listener == nil {
		if cfg.Network == "" {
			cfg.Network = "tcp"
		}
		if strings.TrimSpace(cfg.Addr) == "" {
			if isUnixNetwork(cfg.Network) {
				return preparedListener{}, errors.New("forest: unix listener requires a non-empty socket path")
			}
			cfg.Addr = ":8080"
		}
	}
	if (cfg.CertFile == "") != (cfg.KeyFile == "") {
		return preparedListener{}, errors.New("forest: CertFile and KeyFile must both be set")
	}
	if cfg.DisableTLS && (cfg.TLS || cfg.TLSConfig != nil || cfg.CertFile != "" || cfg.KeyFile != "") {
		return preparedListener{}, errors.New("forest: DisableTLS cannot be combined with TLS, TLSConfig, or CertFile/KeyFile")
	}

	var sc ServerConfig
	if a.serverCfg != nil {
		sc = *a.serverCfg
	}
	if cfg.Server != nil {
		if err := validateServerConfig(*cfg.Server); err != nil {
			return preparedListener{}, err
		}
		sc = *cfg.Server
	}

	engine, reason, err := a.listenerEngine(cfg, sc)
	if err != nil {
		return preparedListener{}, err
	}

	disableH2 := cfg.DisableHTTP2 || sc.DisableHTTP2
	enableH2C := cfg.EnableH2C || sc.EnableH2C

	var (
		tlsCfg  *tls.Config
		isTLS   bool
		wrapTLS bool
	)
	if !cfg.DisableTLS {
		if cfg.Listener != nil && cfg.TLS {
			// Caller supplied an already TLS-terminated net.Listener.
			if cfg.TLSConfig != nil || cfg.CertFile != "" {
				return preparedListener{}, errors.New("forest: caller-supplied TLS Listener cannot also set TLSConfig or CertFile/KeyFile")
			}
			isTLS = true
			wrapTLS = false
		} else if cfg.TLS || cfg.TLSConfig != nil || cfg.CertFile != "" || sc.TLSConfig != nil {
			isTLS = true
			wrapTLS = true
			if cfg.TLSConfig != nil {
				tlsCfg = cfg.TLSConfig.Clone()
			} else if sc.TLSConfig != nil {
				tlsCfg = sc.TLSConfig.Clone()
			} else {
				tlsCfg = &tls.Config{}
			}
			if cfg.CertFile != "" {
				cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
				if err != nil {
					return preparedListener{}, fmt.Errorf("forest: load TLS certificate: %w", err)
				}
				tlsCfg.Certificates = append(tlsCfg.Certificates, cert)
			}
			if len(tlsCfg.Certificates) == 0 && tlsCfg.GetCertificate == nil && tlsCfg.GetConfigForClient == nil {
				return preparedListener{}, errors.New("forest: TLS requires Certificates, GetCertificate, GetConfigForClient, or CertFile/KeyFile")
			}
			if tlsCfg.MinVersion == 0 {
				tlsCfg.MinVersion = tls.VersionTLS12
			}
			if engine != nil || disableH2 {
				tlsCfg.NextProtos = stripALPNProto(tlsCfg.NextProtos, "h2")
				if len(tlsCfg.NextProtos) == 0 {
					tlsCfg.NextProtos = []string{"http/1.1"}
				}
			} else if len(tlsCfg.NextProtos) == 0 {
				tlsCfg.NextProtos = []string{"h2", "http/1.1"}
			}
		}
	}

	if isTLS && enableH2C {
		return preparedListener{}, errors.New("forest: EnableH2C cannot be combined with TLS on the same listener")
	}
	if enableH2C && engine != nil {
		h2cEng, ok := engine.(H2CEngine)
		if !ok || !h2cEng.SupportsH2C() {
			return preparedListener{}, ErrH2CUnsupported
		}
	}

	return preparedListener{
		cfg:          cfg,
		serverCfg:    sc,
		engine:       engine,
		engineReason: reason,
		tlsConfig:    tlsCfg,
		enableH2C:    enableH2C,
		disableH2:    disableH2,
		isTLS:        isTLS,
		wrapTLS:      wrapTLS,
	}, nil
}

func stripALPNProto(protos []string, target string) []string {
	if len(protos) == 0 {
		return nil
	}
	out := make([]string, 0, len(protos))
	for _, p := range protos {
		if p != target {
			out = append(out, p)
		}
	}
	return out
}

type managedEndpoint struct {
	prepared preparedListener
	rawLn    net.Listener
	pause    *pauseListener
	serveLn  net.Listener
	server   HTTPServer
	owned    bool // true when Forest bound rawLn itself
}

func bindListener(ctx context.Context, p preparedListener) (*managedEndpoint, error) {
	ep := &managedEndpoint{prepared: p}
	if p.cfg.Listener != nil {
		ep.rawLn = p.cfg.Listener
		ep.owned = false
	} else if isUnixNetwork(p.cfg.Network) {
		ln, err := listenUnixSocket(ctx, p.cfg.Network, p.cfg.Addr, p.cfg.SocketMode, p.cfg.KeepSocketFile)
		if err != nil {
			return nil, err
		}
		ep.rawLn = ln
		ep.owned = true
	} else {
		var lc net.ListenConfig
		ln, err := lc.Listen(ctx, p.cfg.Network, p.cfg.Addr)
		if err != nil {
			return nil, fmt.Errorf("forest: failed to listen on %s: %w", p.cfg.Addr, err)
		}
		ep.rawLn = ln
		ep.owned = true
	}

	ep.pause = newPauseListener(ep.rawLn)
	ep.serveLn = ep.pause
	if p.wrapTLS && p.tlsConfig != nil {
		ep.serveLn = tls.NewListener(ep.pause, p.tlsConfig)
	}
	return ep, nil
}

func listenUnixSocket(ctx context.Context, network, path string, mode fs.FileMode, keepFile bool) (net.Listener, error) {
	isAbstract := strings.HasPrefix(path, "@") || strings.HasPrefix(path, "\x00")
	if !isAbstract {
		if info, err := os.Lstat(path); err == nil {
			if info.Mode()&os.ModeSocket == 0 {
				return nil, fmt.Errorf("forest: unix socket path %q exists and is not a socket", path)
			}
			// Only remove an existing socket when a probe confirms ECONNREFUSED
			// (no live server listening). Never unlink on live sockets or other
			// dial errors such as permission denied (EACCES/EPERM).
			conn, dialErr := net.DialTimeout(network, path, 100*time.Millisecond)
			if dialErr == nil {
				_ = conn.Close()
				return nil, fmt.Errorf("forest: unix socket %q is already in use", path)
			}
			if !errors.Is(dialErr, syscall.ECONNREFUSED) {
				return nil, fmt.Errorf("forest: unix socket %q cannot be replaced: %w", path, dialErr)
			}
			if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return nil, fmt.Errorf("forest: remove stale unix socket %q: %w", path, rmErr)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("forest: stat unix socket %q: %w", path, err)
		}
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, network, path)
	if err != nil {
		return nil, fmt.Errorf("forest: failed to listen on unix socket %q: %w", path, err)
	}
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(!keepFile)
	}
	if !isAbstract && mode != 0 {
		if err := os.Chmod(path, mode); err != nil {
			_ = ln.Close()
			return nil, fmt.Errorf("forest: chmod unix socket %q: %w", path, err)
		}
	}
	return ln, nil
}

func buildListenerInfos(endpoints []*managedEndpoint) []ListenerInfo {
	infos := make([]ListenerInfo, len(endpoints))
	for i, ep := range endpoints {
		addr := ep.rawLn.Addr()
		name := ep.prepared.cfg.Name
		if name == "" && addr != nil {
			name = addr.String()
		}
		network := ep.prepared.cfg.Network
		if network == "" && addr != nil {
			network = addr.Network()
		}
		engine := "net/http"
		if ep.prepared.engine != nil {
			engine = fmt.Sprintf("%T", ep.prepared.engine)
		}
		infos[i] = ListenerInfo{
			Engine:       engine,
			EngineReason: ep.prepared.engineReason,
			BufferedOnly: ep.prepared.cfg.BufferedOnly,
			Name:         name,
			Network:      network,
			Addr:         addr,
			TLS:          ep.prepared.isTLS,
			H2C:          ep.prepared.enableH2C,
		}
	}
	return infos
}

// pauseListener wraps a net.Listener so Accept can be paused and resumed
// without closing the underlying socket or dropping queued connections.
type pauseListener struct {
	net.Listener

	mu             sync.Mutex
	paused         bool
	closed         bool
	deadlineBumped bool
	resumeC        chan struct{}
}

func newPauseListener(ln net.Listener) *pauseListener {
	return &pauseListener{Listener: ln}
}

func (l *pauseListener) Pause() {
	l.mu.Lock()
	if l.closed || l.paused {
		l.mu.Unlock()
		return
	}
	l.paused = true
	l.resumeC = make(chan struct{})
	if dl, ok := l.Listener.(interface{ SetDeadline(time.Time) error }); ok {
		l.deadlineBumped = true
		_ = dl.SetDeadline(time.Unix(1, 0))
	}
	l.mu.Unlock()
}

func (l *pauseListener) Resume() {
	l.mu.Lock()
	if l.closed || !l.paused {
		l.mu.Unlock()
		return
	}
	l.paused = false
	if dl, ok := l.Listener.(interface{ SetDeadline(time.Time) error }); ok && l.deadlineBumped {
		_ = dl.SetDeadline(time.Time{})
	}
	ch := l.resumeC
	l.resumeC = nil
	l.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

func (l *pauseListener) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return l.Listener.Close()
	}
	l.closed = true
	ch := l.resumeC
	l.resumeC = nil
	l.mu.Unlock()
	if ch != nil {
		close(ch)
	}
	return l.Listener.Close()
}

func (l *pauseListener) Accept() (net.Conn, error) {
	for {
		if !l.waitUntilResumed() {
			return nil, net.ErrClosed
		}
		conn, err := l.Listener.Accept()
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				l.mu.Lock()
				bumped := l.deadlineBumped
				if bumped && !l.paused {
					l.deadlineBumped = false
				}
				closed := l.closed
				l.mu.Unlock()
				if closed {
					return nil, net.ErrClosed
				}
				if bumped {
					continue
				}
			}
			return nil, err
		}
		// If Pause() raced with an in-flight Accept() on a listener without
		// SetDeadline support, hold the connection until resumed or closed.
		if !l.waitUntilResumed() {
			_ = conn.Close()
			return nil, net.ErrClosed
		}
		return conn, nil
	}
}

func (l *pauseListener) waitUntilResumed() bool {
	for {
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return false
		}
		if !l.paused {
			if l.deadlineBumped {
				if dl, ok := l.Listener.(interface{ SetDeadline(time.Time) error }); ok {
					_ = dl.SetDeadline(time.Time{})
				}
				l.deadlineBumped = false
			}
			l.mu.Unlock()
			return true
		}
		ch := l.resumeC
		l.mu.Unlock()
		<-ch
	}
}
