package forest

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nuulabhq/goforest/internal/fastjson"
)

// Ctx carries request state, path parameters, request-scoped DI container,
// response helpers, and locals through the Forest request pipeline.
//
// Every request allocates one, so its size sets how often the garbage
// collector runs under load. Fields are ordered to avoid padding.
type Ctx struct {
	// Direct requests build req on demand. See Ctx.Request.
	req    atomic.Pointer[http.Request]
	direct *BufferedRequest

	res   responseWriter
	route *routeEntry
	// Captures are fixed before middleware runs. Keep the common single
	// parameter inline and independent of later Request.SetPathValue calls.
	firstParam string
	moreParams *extraParams

	container *Container // its parent, if scoped and not yet resolved
	locals    []local

	directMu  sync.Mutex
	localsMu  sync.Mutex // held while GetOrSet runs a caller's function
	scopeOnce sync.Once
	scoped    bool
	resolved  bool
	bodyUsed  bool
}

// extraParams holds the values after the first in one allocation.
type extraParams struct {
	values []string
	inline [3]string
}

// A request holds few locals, so scanning a slice beats allocating a map.
type local struct {
	key   string
	value any
}

func (c *Ctx) local(key string) *local { // with localsMu held
	for i := range c.locals {
		if c.locals[i].key == key {
			return &c.locals[i]
		}
	}
	return nil
}

func (c *Ctx) setLocal(key string, val any) { // with localsMu held
	if l := c.local(key); l != nil {
		l.value = val
		return
	}
	if c.locals == nil {
		c.locals = make([]local, 0, 2)
	}
	c.locals = append(c.locals, local{key, val})
}

type responseWriter struct {
	http.ResponseWriter
	size     int64
	status   int32
	written  bool
	buffered bool
	direct   bool // the engine's directWriter is unwrapped
}

// engine returns the writer an engine supplied, or nil.
func (rw *responseWriter) engine() directWriter {
	if !rw.direct {
		return nil
	}
	return rw.ResponseWriter.(directWriter)
}

func (rw *responseWriter) WriteHeader(code int) {
	if rw.written {
		return
	}
	rw.status = int32(code)
	rw.written = true
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *responseWriter) Write(b []byte) (int, error) {
	if !rw.written {
		rw.WriteHeader(http.StatusOK)
	}
	n, err := rw.ResponseWriter.Write(b)
	rw.size += int64(n)
	return n, err
}

func (rw *responseWriter) Flush() {
	if f, ok := rw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (rw *responseWriter) Unwrap() http.ResponseWriter {
	return rw.ResponseWriter
}

func newCtx(w http.ResponseWriter, r *http.Request, rootContainer *Container) *Ctx {
	c := &Ctx{}
	c.init(w, rootContainer)
	if r != nil {
		c.req.Store(r)
	}
	return c
}

func (c *Ctx) init(w http.ResponseWriter, rootContainer *Container) {
	// Preserve the engine's capability through middleware which adds its
	// own Flush method, even if it cannot flush the underlying connection.
	_, buffered := w.(interface{ ForestBufferedResponse() })
	c.res = responseWriter{ResponseWriter: w, status: http.StatusOK, buffered: buffered}
	if rootContainer != nil {
		c.setParent(rootContainer)
	}
	if buffered {
		_, c.res.direct = w.(directWriter)
	}
}

// NewCtx constructs a *Ctx for synthetic or non-HTTP pipelines (such as MCP,
// AI agent tool guards, or unit tests).
func NewCtx(w http.ResponseWriter, r *http.Request, container ...*Container) *Ctx {
	var root *Container
	if len(container) > 0 {
		root = container[0]
	}
	return newCtx(w, r, root)
}

// CloneWith returns an isolated copy of c backed by w and r (preserving route
// params, locals, pipes, routePath, and container) so background attempts such
// as timeouts, retries, or hedging can execute without racing on c's ResponseWriter.
func (c *Ctx) CloneWith(w http.ResponseWriter, r *http.Request) *Ctx {
	if r == nil {
		r = c.Request()
	}
	clone := &Ctx{
		res:        responseWriter{ResponseWriter: w, status: http.StatusOK, buffered: c.res.buffered},
		container:  c.Container(),
		route:      c.route,
		firstParam: c.firstParam,
		moreParams: c.moreParams, // immutable, shared with the original request
	}
	clone.req.Store(r)
	c.localsMu.Lock()
	clone.locals = append(clone.locals, c.locals...)
	c.localsMu.Unlock()
	return clone
}

// Response returns the underlying http.ResponseWriter.
func (c *Ctx) Response() http.ResponseWriter {
	if c.res.buffered {
		// Do not advertise http.Flusher to a standard handler on a
		// buffered-only engine.
		return struct{ http.ResponseWriter }{&c.res}
	}
	return &c.res
}

func streamingUnsupported() error {
	return NewHTTPError(http.StatusNotImplemented, "streaming_unsupported", "streaming requires a streaming HTTP server")
}

// WrapResponseWriter wraps the underlying http.ResponseWriter (useful for
// caching, compression, or response-transform interceptors).
func (c *Ctx) WrapResponseWriter(wrap func(http.ResponseWriter) http.ResponseWriter) {
	c.res.ResponseWriter = wrap(c.res.ResponseWriter)
	c.res.direct = false
}

// Context returns the request's context.Context.
func (c *Ctx) Context() context.Context {
	if b := c.unbuilt(); b != nil {
		return b.Context
	}
	return c.Request().Context()
}

// WithContext replaces the request's context.Context.
func (c *Ctx) WithContext(ctx context.Context) {
	if b := c.unbuilt(); b != nil {
		if ctx == nil {
			panic("nil context") // like http.Request.WithContext
		}
		b.Context = ctx
		return
	}
	c.req.Store(c.Request().WithContext(ctx))
}

// Container returns the request-scoped DI container.
func (c *Ctx) Container() *Container {
	// Most handlers never resolve a provider. Clones share the child
	// selected here, including when multiple attempts resolve concurrently.
	if c.scoped {
		c.scopeOnce.Do(func() { c.container, c.resolved = c.container.Child(), true })
	}
	return c.container
}

// setParent selects the container this request's scope comes from. A scope that
// middleware already resolved stays in use.
func (c *Ctx) setParent(parent *Container) {
	if !c.resolved {
		c.container, c.scoped = parent, true
	}
}

// Inject resolves a dependency of type T from the request's DI container.
func Inject[T any](c *Ctx) (T, error) {
	return Resolve[T](c.Container())
}

// MustInject resolves T from the request's DI container or panics.
func MustInject[T any](c *Ctx) T {
	return MustResolve[T](c.Container())
}

// Method returns the HTTP method.
func (c *Ctx) Method() string {
	if b := c.unbuilt(); b != nil {
		return b.Method
	}
	return c.Request().Method
}

// Path returns the URL path.
func (c *Ctx) Path() string {
	if b := c.unbuilt(); b != nil {
		return b.path()
	}
	return c.Request().URL.Path
}

// RoutePath returns the matched route pattern (e.g. "/users/:id").
func (c *Ctx) RoutePath() string {
	if c.route == nil {
		return ""
	}
	return c.route.info.Path
}

func (c *Ctx) pipes() []Pipe {
	if c.route == nil {
		return nil
	}
	return c.route.pipes
}

// StatusCode returns the HTTP status code written (defaults to 200).
func (c *Ctx) StatusCode() int { return int(c.res.status) }

// BytesWritten returns the number of response body bytes written.
func (c *Ctx) BytesWritten() int64 { return c.res.size }

// Written reports whether a response has already been written.
func (c *Ctx) Written() bool { return c.res.written }

// Set stores a request-scoped key/value in Ctx locals (concurrency-safe).
func (c *Ctx) Set(key string, val any) {
	c.localsMu.Lock()
	c.setLocal(key, val)
	c.localsMu.Unlock()
}

// Get retrieves a request-scoped value from Ctx locals (concurrency-safe).
func (c *Ctx) Get(key string) (any, bool) {
	c.localsMu.Lock()
	defer c.localsMu.Unlock()
	if l := c.local(key); l != nil {
		return l.value, true
	}
	return nil, false
}

// GetOrSet atomically returns an existing typed local value for key or invokes create()
// once under lock, storing and returning the result (ideal for request-scoped DataLoaders).
func GetOrSet[T any](c *Ctx, key string, create func() T) T {
	c.localsMu.Lock()
	defer c.localsMu.Unlock()
	if l := c.local(key); l != nil {
		if typed, ok := l.value.(T); ok {
			return typed
		}
	}
	val := create()
	c.setLocal(key, val)
	return val
}

// GetAs retrieves a typed local value from Ctx.
func GetAs[T any](c *Ctx, key string) (T, bool) {
	var zero T
	v, ok := c.Get(key)
	if !ok {
		return zero, false
	}
	typed, ok := v.(T)
	return typed, ok
}

// RequestID returns the request's correlation ID if RequestID middleware ran.
func (c *Ctx) RequestID() string {
	if id, ok := GetAs[string](c, "request_id"); ok {
		return id
	}
	return c.Header("X-Request-ID")
}

// Param returns a URL path parameter by name.
func (c *Ctx) Param(name string) string {
	if c.route != nil {
		// A repeated name refers to its last occurrence, like SetPathValue.
		for i := len(c.route.captures) - 1; i >= 0; i-- {
			if c.route.captures[i].name == name {
				if i == 0 {
					return c.firstParam
				}
				return c.moreParams.values[i-1]
			}
		}
	}
	return ""
}

// ParamInt parses a URL path parameter as an int.
func (c *Ctx) ParamInt(name string) (int, error) {
	raw := c.Param(name)
	if raw == "" {
		return 0, BadRequest("missing path parameter %q", name)
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, BadRequest("invalid integer path parameter %q", name)
	}
	return n, nil
}

// Query returns a query parameter value.
func (c *Ctx) Query(name string) string {
	return queryValue(c.rawQuery(), name)
}

// QueryDefault returns a query parameter or fallback if empty.
func (c *Ctx) QueryDefault(name, fallback string) string {
	if v := queryValue(c.rawQuery(), name); v != "" {
		return v
	}
	return fallback
}

// QueryInt parses a query parameter as int, returning fallback if missing.
func (c *Ctx) QueryInt(name string, fallback int) (int, error) {
	raw := queryValue(c.rawQuery(), name)
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, BadRequest("invalid integer query parameter %q", name)
	}
	return n, nil
}

// QueryBool parses a query parameter as bool, returning fallback if missing.
func (c *Ctx) QueryBool(name string, fallback bool) (bool, error) {
	raw := queryValue(c.rawQuery(), name)
	if raw == "" {
		return fallback, nil
	}
	b, err := strconv.ParseBool(raw)
	if err != nil {
		return false, BadRequest("invalid boolean query parameter %q", name)
	}
	return b, nil
}

// Header returns a request header value.
func (c *Ctx) Header(name string) string {
	if b := c.unbuilt(); b != nil {
		return b.header(name)
	}
	return c.Request().Header.Get(name)
}

// SetHeader sets a response header value.
func (c *Ctx) SetHeader(name, value string) {
	if w := c.res.engine(); w == nil || !w.ForestHeader(name, value, false) {
		c.res.Header().Set(name, value)
	}
}

// AddHeader appends a response header value.
func (c *Ctx) AddHeader(name, value string) {
	if w := c.res.engine(); w == nil || !w.ForestHeader(name, value, true) {
		c.res.Header().Add(name, value)
	}
}

// BearerToken extracts the token from "Authorization: Bearer <token>".
func (c *Ctx) BearerToken() string {
	h := c.Header("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// ClientIP returns the best-effort client IP address.
func (c *Ctx) ClientIP() string {
	if xff := c.Header("X-Forwarded-For"); xff != "" {
		if first, _, ok := strings.Cut(xff, ","); ok {
			return strings.TrimSpace(first)
		}
		return strings.TrimSpace(xff)
	}
	if xri := c.Header("X-Real-IP"); xri != "" {
		return strings.TrimSpace(xri)
	}
	remote := ""
	if b := c.unbuilt(); b == nil {
		remote = c.Request().RemoteAddr
	} else if b.RemoteAddr != nil {
		remote = b.RemoteAddr.String()
	}
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		return remote
	}
	return host
}

// Cookie reads a named cookie from the request.
func (c *Ctx) Cookie(name string) (*http.Cookie, error) {
	return c.Request().Cookie(name)
}

// Cookies returns all request cookies as a name -> value map.
func (c *Ctx) Cookies() map[string]string {
	list := c.Request().Cookies()
	out := make(map[string]string, len(list))
	for _, ck := range list {
		out[ck.Name] = ck.Value
	}
	return out
}

// SetCookie writes a Set-Cookie header on the response.
func (c *Ctx) SetCookie(cookie *http.Cookie) {
	http.SetCookie(&c.res, cookie)
}

// ClearCookie expires a cookie on the client (defaults to Path "/").
func (c *Ctx) ClearCookie(name string, path ...string) {
	p := "/"
	if len(path) > 0 && path[0] != "" {
		p = path[0]
	}
	http.SetCookie(&c.res, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     p,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		HttpOnly: true,
	})
}

// SetSignedCookie HMAC-SHA256 signs cookie.Value with secret and writes Set-Cookie
// (NestJS @SignedCookies() companion).
func (c *Ctx) SetSignedCookie(cookie *http.Cookie, secret string) {
	if cookie == nil {
		return
	}
	cp := *cookie
	cp.Value = signCookieValue(cp.Name, cp.Value, secret)
	http.SetCookie(&c.res, &cp)
}

// SignedCookie reads and verifies a signed cookie against one or more secrets
// (supporting zero-downtime key rotation). Returns an error if missing or tampered.
func (c *Ctx) SignedCookie(name string, secrets ...string) (string, error) {
	ck, err := c.Request().Cookie(name)
	if err != nil {
		return "", err
	}
	return verifyCookieValue(name, ck.Value, secrets...)
}

func signCookieValue(name, value, secret string) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(value))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(name))
	mac.Write([]byte{0})
	mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return "s:" + payload + "." + sig
}

func verifyCookieValue(name, raw string, secrets ...string) (string, error) {
	if !strings.HasPrefix(raw, "s:") {
		return "", errors.New("forest: cookie is not signed")
	}
	body := raw[2:]
	dot := strings.LastIndexByte(body, '.')
	if dot <= 0 || dot >= len(body)-1 {
		return "", errors.New("forest: malformed signed cookie")
	}
	payload, sigB64 := body[:dot], body[dot+1:]
	gotSig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil {
		return "", errors.New("forest: invalid signed cookie encoding")
	}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(name))
		mac.Write([]byte{0})
		mac.Write([]byte(payload))
		if hmac.Equal(gotSig, mac.Sum(nil)) {
			decoded, err := base64.RawURLEncoding.DecodeString(payload)
			if err != nil {
				return "", errors.New("forest: invalid signed cookie payload")
			}
			return string(decoded), nil
		}
	}
	return "", errors.New("forest: invalid signed cookie signature")
}

// RawBody returns the captured raw request body bytes when forest.RawBody middleware is enabled.
func (c *Ctx) RawBody() []byte {
	if raw, ok := GetAs[[]byte](c, rawBodyLocalKey); ok {
		return raw
	}
	return nil
}

// BindJSON decodes the first JSON value into dst and validates it.
// Use [Ctx.BindJSONStrict] to reject null and trailing data.
func (c *Ctx) BindJSON(dst any) error {
	if !c.hasBody() {
		return BadRequest("request body is empty")
	}
	if err := c.decodeBody(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return BadRequest("request body is empty")
		}
		return BadRequest("invalid JSON body: %v", err)
	}
	return Validate(dst)
}

// BindJSONStrict requires exactly one non-null JSON value, decodes it into
// dst and calls [Validate]. It returns HTTP 400 (bad_request) for decoding
// and validation failures, with field details for validation failures.
// Unknown object fields follow the usual encoding/json rules.
// It reads the entire body. Use [BodyLimit] to cap its size.
// Use [HandleJSON] for typed routes with parameter binding and pipes.
func (c *Ctx) BindJSONStrict(dst any) error {
	if err := c.decodeJSONStrict(dst); err != nil {
		return err
	}
	return validateJSON(dst)
}

func (c *Ctx) decodeJSONStrict(dst any) error {
	if !c.hasBody() {
		return BadRequest("request body is empty")
	}
	body, err := c.readBody()
	if err != nil {
		return BadRequest("cannot read JSON body").WithCause(err)
	}
	body = bytes.Trim(body, " \t\r\n")
	if len(body) == 0 {
		return BadRequest("request body is empty")
	}
	if bytes.Equal(body, []byte("null")) {
		return BadRequest("JSON body must not be null")
	}
	if err := unmarshalJSON(body, dst); err != nil {
		return BadRequest("invalid JSON body: %v", err)
	}
	return nil
}

func validateJSON(dst any) error {
	err := Validate(dst)
	if fields, ok := err.(ValidationErrors); ok {
		return BadRequest("request validation failed").WithDetails(fields).WithCause(err)
	}
	return err
}

// JSON writes a JSON response with the given HTTP status code.
// If SerializeInterceptor is active on the route, payload is automatically projected.
func (c *Ctx) JSON(status int, payload any) error {
	if payload != nil {
		if cfg, ok := GetAs[serializeInterceptorConfig](c, serializeGroupsLocalKey); ok {
			payload = Serialize(payload, cfg.groups...)
		}
	}
	return c.writeJSONRaw(status, payload)
}

func (c *Ctx) writeJSONRaw(status int, payload any) error {
	const contentType = "application/json; charset=utf-8"
	buf := jsonBuffers.Get().(*[]byte)
	defer func() {
		// Keep typical responses. Let the collector have unusual ones.
		if cap(*buf) <= 64<<10 {
			jsonBuffers.Put(buf)
		}
	}()
	body, ok := (*buf)[:0], true
	if payload != nil {
		if body, ok = fastjson.Append(body, payload); ok {
			body = append(body, '\n')
		}
		*buf = body
	}
	if ok {
		if handled, err := c.writeDirect(status, contentType, body); handled {
			return err
		}
	}
	c.res.Header()["Content-Type"] = []string{contentType}
	c.res.WriteHeader(status)
	if payload == nil {
		return nil
	}
	if !ok {
		return json.NewEncoder(&c.res).Encode(payload)
	}
	_, err := c.res.Write(body)
	return err
}

// writeDirect sends a complete response in one step if the engine supports it
// and nothing has prepared headers in a way that needs the regular path.
func (c *Ctx) writeDirect(status int, contentType string, body []byte) (handled bool, err error) {
	w := c.res.engine()
	if w == nil || c.res.written || contentType == "" {
		return false, nil
	}
	if handled, err = w.ForestWrite(status, contentType, body); handled {
		c.res.status, c.res.written = int32(status), true
		if err == nil {
			c.res.size += int64(len(body))
		}
	}
	return handled, err
}

var jsonBuffers = sync.Pool{New: func() any { b := make([]byte, 0, 1024); return &b }}

// OK writes a 200 OK JSON response.
func (c *Ctx) OK(payload any) error {
	return c.JSON(http.StatusOK, payload)
}

// Created writes a 201 Created JSON response.
func (c *Ctx) Created(payload any) error {
	return c.JSON(http.StatusCreated, payload)
}

// NoContent writes a 204 No Content response.
func (c *Ctx) NoContent() error {
	c.res.WriteHeader(http.StatusNoContent)
	return nil
}

// Text writes a plain-text response.
func (c *Ctx) Text(status int, text string) error {
	return c.Bytes(status, "text/plain; charset=utf-8", []byte(text))
}

// HTML writes an HTML response.
func (c *Ctx) HTML(status int, html string) error {
	return c.Bytes(status, "text/html; charset=utf-8", []byte(html))
}

// Bytes writes raw bytes with a content type.
func (c *Ctx) Bytes(status int, contentType string, data []byte) error {
	if handled, err := c.writeDirect(status, contentType, data); handled {
		return err
	}
	if contentType != "" {
		c.res.Header().Set("Content-Type", contentType)
	}
	c.res.WriteHeader(status)
	_, err := c.res.Write(data)
	return err
}

// Redirect issues an HTTP redirect.
func (c *Ctx) Redirect(status int, url string) error {
	http.Redirect(&c.res, c.Request(), url, status)
	c.res.written = true
	c.res.status = int32(status)
	return nil
}

// Status sets the response status code without writing a body.
func (c *Ctx) Status(code int) error {
	c.res.WriteHeader(code)
	return nil
}

// Stream copies from r into the HTTP response with the given content type.
func (c *Ctx) Stream(status int, contentType string, r io.Reader) error {
	if contentType != "" {
		c.res.Header().Set("Content-Type", contentType)
	}
	c.res.WriteHeader(status)
	_, err := io.Copy(&c.res, r)
	return err
}

// Errorf is a helper for returning a formatted 500 error.
func (c *Ctx) Errorf(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}
