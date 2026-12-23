// Package microservice provides Forest's NestJS-style microservice architecture:
// unified Request-Response RPC (Handle / Send) and Event-Based Pub/Sub (OnEvent / Emit)
// over pluggable transports (In-Memory, TCP, Redis Pub/Sub, and gRPC), with
// automatic DTO validation, structured error propagation, guards/interceptors,
// W3C distributed tracing, and hybrid Forest app DI integration.
package microservice

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/trace"
)

/* ───────────────────────── Wire Protocol ───────────────────────── */

const (
	KindRequest = "request"
	KindEvent   = "event"
)

// Envelope is the transport-agnostic message envelope sent between services.
type Envelope struct {
	ID      string            `json:"id"`
	Kind    string            `json:"kind"` // "request" | "event"
	Pattern string            `json:"pattern"`
	Payload json.RawMessage   `json:"payload,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// Reply is the response envelope for Request-Response RPC calls.
type Reply struct {
	ID      string          `json:"id"`
	Payload json.RawMessage `json:"payload,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError carries structured application/HTTP/validation errors across service boundaries.
type RPCError struct {
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

func (e *RPCError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("rpc error (%d %s)", e.Status, e.Code)
}

// ToHTTPError converts an *RPCError back into a *forest.HTTPError so HTTP/GraphQL
// gateways preserve exact downstream 404/401/403/422 semantics automatically.
func (e *RPCError) ToHTTPError() *forest.HTTPError {
	st := e.Status
	if st == 0 {
		st = http.StatusInternalServerError
	}
	he := forest.NewHTTPError(st, e.Code, e.Message)
	if e.Details != nil {
		he = he.WithDetails(e.Details)
	}
	return he
}

func errToRPCError(err error) *RPCError {
	if err == nil {
		return nil
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	he := forest.AsHTTPError(err)
	return &RPCError{
		Status:  he.Status,
		Code:    he.Code,
		Message: he.Message,
		Details: he.Details,
	}
}

/* ───────────────────────── Context, Guards & Interceptors ───────────────────────── */

// MessageContext carries metadata, headers, context.Context, and DI container
// through microservice guards, interceptors, and handlers.
type MessageContext struct {
	ctx       context.Context
	pattern   string
	kind      string
	id        string
	headers   map[string]string
	container *forest.Container
}

func (c *MessageContext) Context() context.Context       { return c.ctx }
func (c *MessageContext) WithContext(ctx context.Context) { c.ctx = ctx }
func (c *MessageContext) Pattern() string                { return c.pattern }
func (c *MessageContext) Kind() string                   { return c.kind }
func (c *MessageContext) MessageID() string              { return c.id }
func (c *MessageContext) Container() *forest.Container   { return c.container }

// Header returns a message header value (case-insensitive fallback).
func (c *MessageContext) Header(key string) string {
	if c.headers == nil {
		return ""
	}
	if v, ok := c.headers[key]; ok {
		return v
	}
	for k, v := range c.headers {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

// Guard authorizes an incoming microservice message or event.
type Guard interface {
	CanActivate(ctx *MessageContext) (bool, error)
}

// GuardFunc adapts a function to Guard.
type GuardFunc func(ctx *MessageContext) (bool, error)

func (f GuardFunc) CanActivate(ctx *MessageContext) (bool, error) { return f(ctx) }

// HandlerFunc is the low-level microservice dispatch signature.
type HandlerFunc func(ctx *MessageContext, payload json.RawMessage) (any, error)

// Interceptor wraps microservice handler execution (logging, metrics, retries, auth).
type Interceptor interface {
	Intercept(ctx *MessageContext, payload json.RawMessage, next HandlerFunc) (any, error)
}

// InterceptorFunc adapts a function to Interceptor.
type InterceptorFunc func(ctx *MessageContext, payload json.RawMessage, next HandlerFunc) (any, error)

func (f InterceptorFunc) Intercept(ctx *MessageContext, payload json.RawMessage, next HandlerFunc) (any, error) {
	return f(ctx, payload, next)
}

/* ───────────────────────── Transport Contracts ───────────────────────── */

// Dispatcher processes an incoming Envelope and returns a Reply (nil for events).
type Dispatcher func(ctx context.Context, env Envelope) *Reply

// ServerTransport accepts incoming microservice messages over a concrete protocol.
type ServerTransport interface {
	Name() string
	Serve(ctx context.Context, dispatch Dispatcher) error
	Close(ctx context.Context) error
}

// ClientTransport sends outgoing RPC requests and fire-and-forget events.
type ClientTransport interface {
	Name() string
	Send(ctx context.Context, env Envelope) (*Reply, error)
	Emit(ctx context.Context, env Envelope) error
	Close() error
}

/* ───────────────────────── Server ───────────────────────── */

type routeHandler struct {
	pattern      string
	guards       []Guard
	interceptors []Interceptor
	fn           HandlerFunc
}

// RouteOption configures a single registered RPC message or event handler.
type RouteOption func(*routeHandler)

// WithGuards attaches per-pattern microservice guards.
func WithGuards(guards ...Guard) RouteOption {
	return func(r *routeHandler) { r.guards = append(r.guards, guards...) }
}

// WithInterceptors attaches per-pattern microservice interceptors.
func WithInterceptors(interceptors ...Interceptor) RouteOption {
	return func(r *routeHandler) { r.interceptors = append(r.interceptors, interceptors...) }
}

// ServerOption configures a microservice *Server.
type ServerOption func(*Server)

func WithLogger(l *slog.Logger) ServerOption {
	return func(s *Server) {
		if l != nil {
			s.logger = l
		}
	}
}

func WithContainer(c *forest.Container) ServerOption {
	return func(s *Server) { s.container = c }
}

// Server dispatches incoming RPC requests and events to registered handlers.
type Server struct {
	transport    ServerTransport
	logger       *slog.Logger
	container    *forest.Container
	guards       []Guard
	interceptors []Interceptor

	mu       sync.RWMutex
	messages map[string]*routeHandler
	events   []*routeHandler
	cancel   context.CancelFunc
	started  bool
}

// NewServer creates a microservice Server backed by transport.
func NewServer(transport ServerTransport, opts ...ServerOption) *Server {
	s := &Server{
		transport: transport,
		logger:    slog.Default(),
		messages:  make(map[string]*routeHandler),
	}
	for _, o := range opts {
		if o != nil {
			o(s)
		}
	}
	return s
}

// UseGuards registers global guards applied to all patterns on this server.
func (s *Server) UseGuards(guards ...Guard) *Server {
	s.guards = append(s.guards, guards...)
	return s
}

// UseInterceptors registers global interceptors applied to all patterns on this server.
func (s *Server) UseInterceptors(interceptors ...Interceptor) *Server {
	s.interceptors = append(s.interceptors, interceptors...)
	return s
}

// Transport returns the underlying ServerTransport.
func (s *Server) Transport() ServerTransport { return s.transport }

// Handle registers a type-safe Request-Response RPC handler (NestJS @MessagePattern).
// Incoming JSON payloads are unmarshaled into Req and validated with forest.Validate.
func Handle[Req any, Res any](
	s *Server,
	pattern string,
	fn func(ctx *MessageContext, req Req) (Res, error),
	opts ...RouteOption,
) {
	rh := &routeHandler{
		pattern: pattern,
		fn: func(ctx *MessageContext, raw json.RawMessage) (any, error) {
			var req Req
			if len(raw) > 0 && string(raw) != "null" {
				if err := json.Unmarshal(raw, &req); err != nil {
					return nil, forest.BadRequest("invalid message payload: %v", err)
				}
			}
			if err := forest.Validate(&req); err != nil {
				return nil, err
			}
			return fn(ctx, req)
		},
	}
	for _, o := range opts {
		if o != nil {
			o(rh)
		}
	}
	s.mu.Lock()
	s.messages[pattern] = rh
	s.mu.Unlock()
}

// OnEvent registers a type-safe Event-Based handler (NestJS @EventPattern).
// Supports exact topics ("user.created") and prefix wildcards ("user.*", "*").
func OnEvent[Evt any](
	s *Server,
	pattern string,
	fn func(ctx *MessageContext, evt Evt) error,
	opts ...RouteOption,
) {
	rh := &routeHandler{
		pattern: pattern,
		fn: func(ctx *MessageContext, raw json.RawMessage) (any, error) {
			var evt Evt
			if len(raw) > 0 && string(raw) != "null" {
				if err := json.Unmarshal(raw, &evt); err != nil {
					return nil, forest.BadRequest("invalid event payload: %v", err)
				}
			}
			if err := forest.Validate(&evt); err != nil {
				return nil, err
			}
			return nil, fn(ctx, evt)
		},
	}
	for _, o := range opts {
		if o != nil {
			o(rh)
		}
	}
	s.mu.Lock()
	s.events = append(s.events, rh)
	s.mu.Unlock()
}

// Start begins serving messages over the configured transport in the background.
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return nil
	}
	s.started = true
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.mu.Unlock()

	if err := s.transport.Serve(runCtx, s.Dispatch); err != nil {
		cancel()
		return err
	}
	return nil
}

// Close gracefully shuts down the microservice server and transport.
func (s *Server) Close(ctx context.Context) error {
	s.mu.Lock()
	cancel := s.cancel
	s.started = false
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if s.transport != nil {
		return s.transport.Close(ctx)
	}
	return nil
}

// Dispatch routes a single Envelope through tracing, guards, interceptors, and handlers.
func (s *Server) Dispatch(ctx context.Context, env Envelope) *Reply {
	// Extract remote W3C traceparent for seamless cross-service span trees
	var traceOpts []trace.Option
	if env.Headers != nil {
		if tp := env.Headers[trace.TraceParentKey]; tp != "" {
			if tid, sid, ok := trace.ParseTraceParent(tp); ok {
				traceOpts = append(traceOpts, trace.WithParent(tid, sid))
			}
		}
	}
	spanName := "rpc.server " + env.Pattern
	if env.Kind == KindEvent {
		spanName = "rpc.event " + env.Pattern
	}
	ctx, sp := trace.Start(ctx, trace.KindInternal, spanName,
		append(traceOpts, trace.WithAttrs(map[string]any{
			"rpc.system":    s.transport.Name(),
			"rpc.pattern":   env.Pattern,
			"rpc.kind":      env.Kind,
			"rpc.message_id": env.ID,
		}))...,
	)

	var childContainer *forest.Container
	if s.container != nil {
		childContainer = s.container.Child()
	}
	mctx := &MessageContext{
		ctx:       ctx,
		pattern:   env.Pattern,
		kind:      env.Kind,
		id:        env.ID,
		headers:   env.Headers,
		container: childContainer,
	}

	if env.Kind == KindEvent {
		s.mu.RLock()
		var matched []*routeHandler
		for _, rh := range s.events {
			if matchEventPattern(rh.pattern, env.Pattern) {
				matched = append(matched, rh)
			}
		}
		s.mu.RUnlock()

		var firstErr error
		for _, rh := range matched {
			if _, err := s.invokeRoute(mctx, rh, env.Payload); err != nil && firstErr == nil {
				firstErr = err
				if s.logger != nil {
					s.logger.Error("microservice event handler failed", "pattern", env.Pattern, "error", err)
				}
			}
		}
		sp.End(firstErr)
		return nil
	}

	// Request-Response RPC
	s.mu.RLock()
	rh, ok := s.messages[env.Pattern]
	s.mu.RUnlock()
	if !ok {
		err := forest.NotFound("no microservice handler registered for pattern %q", env.Pattern)
		sp.End(err)
		return &Reply{ID: env.ID, Error: errToRPCError(err)}
	}

	res, err := s.invokeRoute(mctx, rh, env.Payload)
	if err != nil {
		sp.End(err)
		return &Reply{ID: env.ID, Error: errToRPCError(err)}
	}

	rawRes, mErr := json.Marshal(res)
	if mErr != nil {
		sp.End(mErr)
		return &Reply{ID: env.ID, Error: errToRPCError(mErr)}
	}
	sp.End(nil)
	return &Reply{ID: env.ID, Payload: rawRes}
}

func (s *Server) invokeRoute(mctx *MessageContext, rh *routeHandler, payload json.RawMessage) (any, error) {
	allGuards := append(append([]Guard(nil), s.guards...), rh.guards...)
	for _, g := range allGuards {
		ok, err := g.CanActivate(mctx)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, forest.Forbidden("microservice access denied")
		}
	}

	allInterceptors := append(append([]Interceptor(nil), s.interceptors...), rh.interceptors...)
	fn := rh.fn
	for i := len(allInterceptors) - 1; i >= 0; i-- {
		inter := allInterceptors[i]
		next := fn
		fn = func(c *MessageContext, p json.RawMessage) (any, error) {
			return inter.Intercept(c, p, next)
		}
	}
	return fn(mctx, payload)
}

/* ───────────────────────── Client Proxy ───────────────────────── */

// CallOption customizes a single Send or Emit invocation.
type CallOption func(*callConfig)

type callConfig struct {
	headers map[string]string
	timeout time.Duration
	retries int
}

// WithHeader attaches a custom header to an outgoing RPC call or event.
func WithHeader(k, v string) CallOption {
	return func(c *callConfig) {
		if c.headers == nil {
			c.headers = make(map[string]string)
		}
		c.headers[k] = v
	}
}

// WithTimeout overrides the per-call deadline.
func WithTimeout(d time.Duration) CallOption {
	return func(c *callConfig) { c.timeout = d }
}

// WithRetries retries transient transport errors up to n times.
func WithRetries(n int) CallOption {
	return func(c *callConfig) { c.retries = n }
}

// Client is Forest's NestJS ClientProxy equivalent for calling remote microservices.
type Client struct {
	transport      ClientTransport
	defaultTimeout time.Duration
}

// ClientOption configures a *Client.
type ClientOption func(*Client)

func WithDefaultTimeout(d time.Duration) ClientOption {
	return func(c *Client) { c.defaultTimeout = d }
}

// NewClient constructs a microservice Client over transport.
func NewClient(transport ClientTransport, opts ...ClientOption) *Client {
	c := &Client{
		transport:      transport,
		defaultTimeout: 10 * time.Second,
	}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	return c
}

// Close closes the underlying ClientTransport.
func (c *Client) Close() error {
	if c.transport == nil {
		return nil
	}
	return c.transport.Close()
}

// Send performs a type-safe Request-Response RPC call (NestJS client.send).
// Automatically propagates W3C traceparent headers and converts remote RPCErrors.
func Send[Req any, Res any](ctx context.Context, c *Client, pattern string, req Req, opts ...CallOption) (Res, error) {
	var zero Res
	cfg := callConfig{timeout: c.defaultTimeout}
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}

	rawReq, err := json.Marshal(req)
	if err != nil {
		return zero, fmt.Errorf("microservice: marshal request %q: %w", pattern, err)
	}

	ctx, sp := trace.Start(ctx, trace.KindInternal, "rpc.client "+pattern,
		trace.WithAttrs(map[string]any{
			"rpc.system":  c.transport.Name(),
			"rpc.pattern": pattern,
			"rpc.kind":    KindRequest,
		}),
	)

	headers := make(map[string]string, len(cfg.headers)+3)
	for k, v := range cfg.headers {
		headers[k] = v
	}
	trace.Inject(ctx, headers)

	env := Envelope{
		ID:      newMessageID(),
		Kind:    KindRequest,
		Pattern: pattern,
		Payload: rawReq,
		Headers: headers,
	}

	var reply *Reply
	var lastErr error
	attempts := cfg.retries + 1
	for attempt := 0; attempt < attempts; attempt++ {
		callCtx := ctx
		var cancel context.CancelFunc
		if cfg.timeout > 0 {
			callCtx, cancel = context.WithTimeout(ctx, cfg.timeout)
		}
		reply, lastErr = c.transport.Send(callCtx, env)
		if cancel != nil {
			cancel()
		}
		if lastErr == nil {
			break
		}
		if ctx.Err() != nil {
			break
		}
	}

	if lastErr != nil {
		sp.End(lastErr)
		return zero, lastErr
	}
	if reply == nil {
		err := errors.New("microservice: empty reply")
		sp.End(err)
		return zero, err
	}
	if reply.Error != nil {
		sp.End(reply.Error)
		return zero, reply.Error
	}

	var out Res
	if len(reply.Payload) > 0 && string(reply.Payload) != "null" {
		if err := json.Unmarshal(reply.Payload, &out); err != nil {
			sp.End(err)
			return zero, fmt.Errorf("microservice: unmarshal reply %q: %w", pattern, err)
		}
	}
	sp.End(nil)
	return out, nil
}

// Emit publishes a fire-and-forget asynchronous event (NestJS client.emit).
func (c *Client) Emit(ctx context.Context, pattern string, payload any, opts ...CallOption) error {
	cfg := callConfig{timeout: c.defaultTimeout}
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("microservice: marshal event %q: %w", pattern, err)
	}

	ctx, sp := trace.Start(ctx, trace.KindInternal, "rpc.emit "+pattern,
		trace.WithAttrs(map[string]any{
			"rpc.system":  c.transport.Name(),
			"rpc.pattern": pattern,
			"rpc.kind":    KindEvent,
		}),
	)

	headers := make(map[string]string, len(cfg.headers)+3)
	for k, v := range cfg.headers {
		headers[k] = v
	}
	trace.Inject(ctx, headers)

	env := Envelope{
		ID:      newMessageID(),
		Kind:    KindEvent,
		Pattern: pattern,
		Payload: raw,
		Headers: headers,
	}

	callCtx := ctx
	var cancel context.CancelFunc
	if cfg.timeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, cfg.timeout)
		defer cancel()
	}
	err = c.transport.Emit(callCtx, env)
	sp.End(err)
	return err
}

func matchEventPattern(pattern, topic string) bool {
	if pattern == "*" || pattern == topic {
		return true
	}
	if strings.HasSuffix(pattern, ".*") {
		return strings.HasPrefix(topic, strings.TrimSuffix(pattern, "*"))
	}
	return false
}

func newMessageID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
