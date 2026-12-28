// Package fastengine serves bounded HTTP/1.1 APIs with fasthttp and Forest's
// existing handler pipeline. It answers ordinary requests without converting
// them to net/http types, unless a handler asks for one. Use the default Forest
// server for streaming, upgrades, HTTP/2 or cancellation on client disconnect.
package fastengine

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/textproto"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/internal/gctune"
	"github.com/valyala/fasthttp"
	"github.com/valyala/fasthttp/fasthttpadaptor"
	"golang.org/x/net/http/httpguts"
)

// Engine configures a buffered server. Configure it before calling Listen.
// The zero value selects the defaults. Negative limits and timeouts are invalid,
// except for GCPercent.
type Engine struct {
	// MaxRequestBodySize limits each upload before dispatch. Default 4 MiB.
	MaxRequestBodySize int
	// MaxResponseBodySize limits buffered responses. Default 8 MiB.
	MaxResponseBodySize int
	// ReadBufferSize bounds the request line and headers. Default 16 KiB.
	ReadBufferSize int
	// WriteBufferSize applies to responses that fasthttp sends. One that fits,
	// headers included, takes a single system call. Default 16 KiB.
	WriteBufferSize int
	// Concurrency caps simultaneously served connections. Default 4096.
	Concurrency int
	// MaxActiveHandlers limits simultaneous calls into the application across
	// all routes. Zero allows every connection to run its own handler.
	MaxActiveHandlers int
	// QueueTimeout bounds the wait for a handler slot after the request has
	// been read. Expiry returns 503 without invoking the handler. Zero waits
	// until a slot opens or shutdown begins. Requires MaxActiveHandlers.
	QueueTimeout time.Duration
	// IdleTimeout limits the wait for a subsequent request. Default 60s.
	IdleTimeout time.Duration
	// WriteTimeout bounds writing a response to the socket. Default 30s.
	WriteTimeout time.Duration
	// HandlerTimeout sets a cooperative deadline on the request context.
	// Zero leaves handler deadlines to the application.
	HandlerTimeout time.Duration
	// GCPercent sets the garbage collector's target for the whole process when
	// serving starts, and it stays set. Default 400, which trades memory for
	// throughput. The default applies only if the target is still Go's own
	// 100. A negative value leaves the percentage unchanged. GOGC in the
	// environment overrides this field. Memory limit tuning is independent.
	GCPercent int
	// DisableAutoMemoryLimit skips the startup check for a Linux cgroup
	// memory limit. By default the engine sets Go's process-wide soft memory
	// limit to 90% of the smallest visible hard limit, unless GOMEMLIMIT or
	// a finite runtime limit is already set. It stays set after shutdown.
	DisableAutoMemoryLimit bool
}

// New returns an engine for forest.WithHTTPEngine(fastengine.New()).
func New() *Engine { return &Engine{} }

// HTTPRuntimeSettings lets Forest resolve a single policy for all active
// listeners before any start serving. It does not change the Go runtime.
func (e Engine) HTTPRuntimeSettings() (gcPercent int, disableAutoMemoryLimit bool) {
	return e.GCPercent, e.DisableAutoMemoryLimit
}

// NewServer creates one managed server. Forest's read timeout applies to the
// entire request, including its body, since dispatch starts after buffering.
func (e Engine) NewServer(cfg forest.HTTPServerConfig) (forest.HTTPServer, error) {
	if cfg.Handler == nil {
		return nil, errors.New("fastengine: missing HTTP handler")
	}
	if e.MaxRequestBodySize < 0 || e.MaxResponseBodySize < 0 || e.ReadBufferSize < 0 || e.WriteBufferSize < 0 || e.Concurrency < 0 ||
		cfg.ReadHeaderTimeout < 0 || e.IdleTimeout < 0 || e.WriteTimeout < 0 || e.HandlerTimeout < 0 ||
		e.MaxActiveHandlers < 0 || e.QueueTimeout < 0 {
		return nil, errors.New("fastengine: negative limit or timeout")
	}
	if e.MaxActiveHandlers == 0 && e.QueueTimeout > 0 {
		return nil, errors.New("fastengine: QueueTimeout requires MaxActiveHandlers")
	}
	if err := gctune.CheckPercent(e.GCPercent); err != nil {
		return nil, err
	}
	if cfg.RuntimeManaged {
		e.GCPercent = -1
		e.DisableAutoMemoryLimit = true
	}
	if e.MaxRequestBodySize == 0 {
		e.MaxRequestBodySize = fasthttp.DefaultMaxRequestBodySize
	}
	if e.MaxResponseBodySize == 0 {
		e.MaxResponseBodySize = 8 << 20
	}
	if e.ReadBufferSize == 0 {
		e.ReadBufferSize = 16 << 10
	}
	if e.WriteBufferSize == 0 {
		e.WriteBufferSize = 16 << 10
	}
	if e.Concurrency == 0 {
		e.Concurrency = 4096
	}
	if e.IdleTimeout == 0 {
		e.IdleTimeout = time.Minute
	}
	if e.WriteTimeout == 0 {
		e.WriteTimeout = 30 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	base, cancel := context.WithCancel(context.Background())
	s := &server{base: base, cancel: cancel, config: e, handler: cfg.Handler, log: cfg.Logger}
	if e.MaxActiveHandlers > 0 && e.MaxActiveHandlers < e.Concurrency {
		s.slots = make(chan struct{}, e.MaxActiveHandlers)
		s.stopping = make(chan struct{})
	}
	for i := range s.scopes {
		s.scopes[i].server = s
	}
	s.app, _ = cfg.Handler.(bufferedHandler)
	s.setDate(time.Now())
	s.slack = time.Second
	for _, d := range []time.Duration{cfg.ReadHeaderTimeout, e.IdleTimeout, e.WriteTimeout} {
		if d > 0 {
			s.slack = min(s.slack, d/16)
		}
	}
	s.http = &fasthttp.Server{
		Handler:                      s.handle,
		Logger:                       serverLog{cfg.Logger},
		ReadTimeout:                  cfg.ReadHeaderTimeout,
		IdleTimeout:                  e.IdleTimeout,
		WriteTimeout:                 e.WriteTimeout,
		ReadBufferSize:               e.ReadBufferSize,
		WriteBufferSize:              e.WriteBufferSize,
		MaxRequestBodySize:           e.MaxRequestBodySize,
		Concurrency:                  e.Concurrency,
		DisablePreParseMultipartForm: true,
		CloseOnShutdown:              true,
		SecureErrorLogMessage:        true,
		NoDefaultServerHeader:        true,
		NoDefaultContentType:         true,
		LazyRequestTime:              true, // Forest never reads fasthttp's request time
	}
	if s.app != nil {
		s.readSize = max(e.ReadBufferSize, 16) // bufio's own minimum
		s.http.ConnState = s.connState
	}
	return s, nil
}

type serverLog struct{ log *slog.Logger }

func (l serverLog) Printf(format string, args ...any) {
	l.log.Warn("fastengine", "message", fmt.Sprintf(format, args...))
}

type server struct {
	http            *fasthttp.Server
	config          Engine
	handler         http.Handler
	app             bufferedHandler // nil unless the handler is a Forest app
	slack           time.Duration
	date            atomic.Pointer[string]
	mu              sync.Mutex
	conns           map[*conn]struct{}
	tracked         uint64 // connections so far
	scopes          [scopeCount]scope
	readSize        int
	small, large    sync.Pool // read buffers for connections
	log             *slog.Logger
	base            context.Context
	cancel          context.CancelFunc
	started, closed atomic.Bool
	slots, stopping chan struct{}
}

// acquire runs after message framing, before starting the handler deadline.
// Each waiter owns a connection, so Concurrency also bounds the queue.
func (s *server) acquire() bool {
	select {
	case s.slots <- struct{}{}:
	default:
		var deadline time.Time
		var timeout <-chan time.Time
		if d := s.config.QueueTimeout; d > 0 {
			deadline = time.Now().Add(d)
			timer := fasthttp.AcquireTimer(d)
			defer fasthttp.ReleaseTimer(timer)
			timeout = timer.C
		}
		select {
		case s.slots <- struct{}{}:
		case <-s.stopping:
			return false
		case <-timeout:
			return false
		}
		// A slot can become available at the same time as the timer.
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			s.release()
			return false
		}
	}
	// A release and a shutdown can wake the same waiter.
	if s.closed.Load() {
		s.release()
		return false
	}
	return true
}

func (s *server) release() { <-s.slots }

// ShutdownWithContext only closes registered listeners. If shutdown races
// with registration, the first Accept must refuse work even on a live socket.
type listener struct {
	net.Listener
	server *server
	used   bool
}

func (l *listener) Accept() (net.Conn, error) {
	if l.server.closed.Load() {
		return nil, io.EOF
	}
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	_, secure := c.(interface{ Handshake() error })
	if !l.used {
		// A plain connection to a Forest app reads through its own buffer, so
		// fasthttp need not hold one and a request context while it waits.
		// fasthttp starts using this setting after the first Accept returns.
		l.used, l.server.http.ReduceMemoryUsage = true, l.server.app != nil && !secure
	}
	if secure {
		return c, nil // fasthttp needs to see a TLS connection itself
	}
	return l.server.track(c), nil
}

func (s *server) Serve(ln net.Listener) error {
	defer ln.Close()
	if !s.started.CompareAndSwap(false, true) || s.closed.Load() {
		return http.ErrServerClosed
	}
	s.base = context.WithValue(s.base, http.LocalAddrContextKey, ln.Addr())
	if s.config.GCPercent >= 0 || !s.config.DisableAutoMemoryLimit {
		gctune.Config{GCPercent: s.config.GCPercent, DisableAutoMemoryLimit: s.config.DisableAutoMemoryLimit}.Apply(s.log, "fastengine")
	}
	go s.keepDate()
	return s.http.Serve(&listener{Listener: ln, server: s})
}

func (s *server) Shutdown(ctx context.Context) error {
	if !s.closed.Swap(true) && s.stopping != nil {
		close(s.stopping)
	}
	// Let in-flight handlers finish before cancelling their contexts, or
	// notify them when the shutdown budget expires.
	defer s.cancel()
	s.closeIdle()
	err := s.http.ShutdownWithContext(ctx)
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

func (s *server) handle(fc *fasthttp.RequestCtx) {
	// An existing keep-alive connection can outlive a timed-out shutdown.
	// Never dispatch a subsequent request against destroyed providers.
	if s.closed.Load() {
		fail(fc, http.StatusServiceUnavailable)
		return
	}
	// The fasthttp worker runs the handler inline. Do not let a panic in a
	// standard HTTP handler terminate the process or send partial output.
	var w *response
	defer func() {
		if w != nil {
			w.output = nil
		}
		if v := recover(); v != nil {
			if v != http.ErrAbortHandler {
				s.log.Error("fastengine: HTTP handler panicked")
			}
			fail(fc, http.StatusInternalServerError)
		}
	}()
	if fc.IsConnect() || len(fc.Request.Header.Peek("Upgrade")) != 0 {
		fail(fc, http.StatusNotImplemented)
		return
	}
	var req http.Request
	if err := fasthttpadaptor.ConvertRequest(fc, &req, true); err != nil ||
		(req.ProtoMajor != 1 || req.ProtoMinor > 1) || bytes.IndexByte(fc.RequestURI(), '#') >= 0 {
		fail(fc, http.StatusBadRequest)
		return
	}
	// The converter joins cookies and adds framing fields. Give handlers the
	// fields the client sent, as net/http does.
	if raw := fc.Request.Header.RawHeaders(); len(raw) > 0 {
		h, err := textproto.NewReader(bufio.NewReader(bytes.NewReader(raw))).ReadMIMEHeader()
		if err != nil && err != io.EOF {
			fail(fc, http.StatusBadRequest)
			return
		}
		req.Header = http.Header(h)
		req.Header.Del("Transfer-Encoding")
		req.Header.Del("Trailer")
	}
	// net/http promotes Host out of Header, and preserves the wire spelling
	// for origin-form requests. The absolute-form authority takes priority.
	if req.URL.Host != "" {
		req.Host = req.URL.Host
	} else {
		req.Host = req.Header.Get("Host")
	}
	req.Header.Del("Host")
	if (req.Host == "" && req.ProtoMinor == 1) || !httpguts.ValidHostHeader(req.Host) {
		fail(fc, http.StatusBadRequest)
		return
	}
	if req.ContentLength == 0 {
		req.Body = http.NoBody
	} else {
		// ConvertRequest's reader points at the pooled body. Transfer its backing
		// storage to the request so a retained reader cannot see another upload.
		fc.Request.SwapBody(nil)
	}
	if len(req.TransferEncoding) != 0 {
		req.ContentLength = -1
	}
	if s.slots != nil {
		if !s.acquire() {
			fail(fc, http.StatusServiceUnavailable)
			return
		}
		defer s.release()
	}
	parent := s.scope(fc.ConnID()).context()
	var ctx context.Context
	var cancel context.CancelFunc
	if s.config.HandlerTimeout > 0 {
		ctx, cancel = context.WithTimeout(parent, s.config.HandlerTimeout)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	r := req.WithContext(ctx)
	defer func() {
		cancel()
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	w = &response{&output{server: s, dst: &fc.Response, head: fc.IsHead()}}
	s.handler.ServeHTTP(w, r)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		fail(fc, http.StatusGatewayTimeout)
		return
	}
	w.finish(fc)
	if s.closed.Load() {
		fc.SetConnectionClose()
	}
}

func fail(fc *fasthttp.RequestCtx, status int) {
	fc.Error(http.StatusText(status), status)
	fc.SetConnectionClose()
}
