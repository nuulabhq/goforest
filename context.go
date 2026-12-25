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
	"time"
)

// Ctx carries request state, path parameters, request-scoped DI container,
// response helpers, and locals through the Forest request pipeline.
type Ctx struct {
	req       *http.Request
	res       *responseWriter
	params    map[string]string
	container *Container
	localsMu  sync.RWMutex
	locals    map[string]any
	pipes     []Pipe
	routePath string
}

type responseWriter struct {
	http.ResponseWriter
	status  int
	written bool
	size    int64
}

func (rw *responseWriter) WriteHeader(code int) {
	if rw.written {
		return
	}
	rw.status = code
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
	var child *Container
	if rootContainer != nil {
		child = rootContainer.Child()
	}
	return &Ctx{
		req:       r,
		res:       &responseWriter{ResponseWriter: w, status: http.StatusOK},
		container: child,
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
		r = c.req
	}
	clone := &Ctx{
		req:       r,
		res:       &responseWriter{ResponseWriter: w, status: http.StatusOK},
		container: c.container,
		pipes:     c.pipes,
		routePath: c.routePath,
	}
	if len(c.params) > 0 {
		clone.params = make(map[string]string, len(c.params))
		for k, v := range c.params {
			clone.params[k] = v
		}
	}
	c.localsMu.RLock()
	if len(c.locals) > 0 {
		clone.locals = make(map[string]any, len(c.locals))
		for k, v := range c.locals {
			clone.locals[k] = v
		}
	}
	c.localsMu.RUnlock()
	return clone
}

// Request returns the underlying *http.Request. On a matched route,
// Request().PathValue(name) exposes the same captures as [Ctx.Param].
func (c *Ctx) Request() *http.Request { return c.req }

// Response returns the underlying http.ResponseWriter.
func (c *Ctx) Response() http.ResponseWriter { return c.res }

// WrapResponseWriter wraps the underlying http.ResponseWriter (useful for
// caching, compression, or response-transform interceptors).
func (c *Ctx) WrapResponseWriter(wrap func(http.ResponseWriter) http.ResponseWriter) {
	c.res.ResponseWriter = wrap(c.res.ResponseWriter)
}

// Context returns the request's context.Context.
func (c *Ctx) Context() context.Context { return c.req.Context() }

// WithContext replaces the request's context.Context.
func (c *Ctx) WithContext(ctx context.Context) {
	c.req = c.req.WithContext(ctx)
}

// Container returns the request-scoped DI container.
func (c *Ctx) Container() *Container { return c.container }

// Inject resolves a dependency of type T from the request's DI container.
func Inject[T any](c *Ctx) (T, error) {
	return Resolve[T](c.container)
}

// MustInject resolves T from the request's DI container or panics.
func MustInject[T any](c *Ctx) T {
	return MustResolve[T](c.container)
}

// Method returns the HTTP method.
func (c *Ctx) Method() string { return c.req.Method }

// Path returns the URL path.
func (c *Ctx) Path() string { return c.req.URL.Path }

// RoutePath returns the matched route pattern (e.g. "/users/:id").
func (c *Ctx) RoutePath() string { return c.routePath }

// StatusCode returns the HTTP status code written (defaults to 200).
func (c *Ctx) StatusCode() int { return c.res.status }

// BytesWritten returns the number of response body bytes written.
func (c *Ctx) BytesWritten() int64 { return c.res.size }

// Written reports whether a response has already been written.
func (c *Ctx) Written() bool { return c.res.written }

// Set stores a request-scoped key/value in Ctx locals (concurrency-safe).
func (c *Ctx) Set(key string, val any) {
	c.localsMu.Lock()
	if c.locals == nil {
		c.locals = make(map[string]any, 4)
	}
	c.locals[key] = val
	c.localsMu.Unlock()
}

// Get retrieves a request-scoped value from Ctx locals (concurrency-safe).
func (c *Ctx) Get(key string) (any, bool) {
	c.localsMu.RLock()
	if c.locals == nil {
		c.localsMu.RUnlock()
		return nil, false
	}
	v, ok := c.locals[key]
	c.localsMu.RUnlock()
	return v, ok
}

// GetOrSet atomically returns an existing typed local value for key or invokes create()
// once under lock, storing and returning the result (ideal for request-scoped DataLoaders).
func GetOrSet[T any](c *Ctx, key string, create func() T) T {
	c.localsMu.Lock()
	defer c.localsMu.Unlock()
	if c.locals == nil {
		c.locals = make(map[string]any, 4)
	}
	if v, ok := c.locals[key]; ok {
		if typed, ok := v.(T); ok {
			return typed
		}
	}
	val := create()
	c.locals[key] = val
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
	return c.req.Header.Get("X-Request-ID")
}

// Param returns a URL path parameter by name.
func (c *Ctx) Param(name string) string {
	if c.params == nil {
		return ""
	}
	return c.params[name]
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
	return c.req.URL.Query().Get(name)
}

// QueryDefault returns a query parameter or fallback if empty.
func (c *Ctx) QueryDefault(name, fallback string) string {
	if v := c.req.URL.Query().Get(name); v != "" {
		return v
	}
	return fallback
}

// QueryInt parses a query parameter as int, returning fallback if missing.
func (c *Ctx) QueryInt(name string, fallback int) (int, error) {
	raw := c.req.URL.Query().Get(name)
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
	raw := c.req.URL.Query().Get(name)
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
	return c.req.Header.Get(name)
}

// SetHeader sets a response header value.
func (c *Ctx) SetHeader(name, value string) {
	c.res.Header().Set(name, value)
}

// AddHeader appends a response header value.
func (c *Ctx) AddHeader(name, value string) {
	c.res.Header().Add(name, value)
}

// BearerToken extracts the token from "Authorization: Bearer <token>".
func (c *Ctx) BearerToken() string {
	h := c.req.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// ClientIP returns the best-effort client IP address.
func (c *Ctx) ClientIP() string {
	if xff := c.req.Header.Get("X-Forwarded-For"); xff != "" {
		if first, _, ok := strings.Cut(xff, ","); ok {
			return strings.TrimSpace(first)
		}
		return strings.TrimSpace(xff)
	}
	if xri := c.req.Header.Get("X-Real-IP"); xri != "" {
		return strings.TrimSpace(xri)
	}
	host, _, err := net.SplitHostPort(c.req.RemoteAddr)
	if err != nil {
		return c.req.RemoteAddr
	}
	return host
}

// Cookie reads a named cookie from the request.
func (c *Ctx) Cookie(name string) (*http.Cookie, error) {
	return c.req.Cookie(name)
}

// Cookies returns all request cookies as a name -> value map.
func (c *Ctx) Cookies() map[string]string {
	list := c.req.Cookies()
	out := make(map[string]string, len(list))
	for _, ck := range list {
		out[ck.Name] = ck.Value
	}
	return out
}

// SetCookie writes a Set-Cookie header on the response.
func (c *Ctx) SetCookie(cookie *http.Cookie) {
	http.SetCookie(c.res, cookie)
}

// ClearCookie expires a cookie on the client (defaults to Path "/").
func (c *Ctx) ClearCookie(name string, path ...string) {
	p := "/"
	if len(path) > 0 && path[0] != "" {
		p = path[0]
	}
	http.SetCookie(c.res, &http.Cookie{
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
	http.SetCookie(c.res, &cp)
}

// SignedCookie reads and verifies a signed cookie against one or more secrets
// (supporting zero-downtime key rotation). Returns an error if missing or tampered.
func (c *Ctx) SignedCookie(name string, secrets ...string) (string, error) {
	ck, err := c.req.Cookie(name)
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
	if c.req.Body == nil {
		return BadRequest("request body is empty")
	}
	dec := json.NewDecoder(c.req.Body)
	if err := dec.Decode(dst); err != nil {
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
	if c.req.Body == nil {
		return BadRequest("request body is empty")
	}
	body, err := io.ReadAll(c.req.Body)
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
	if err := json.Unmarshal(body, dst); err != nil {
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
	c.res.Header().Set("Content-Type", "application/json; charset=utf-8")
	c.res.WriteHeader(status)
	if payload == nil {
		return nil
	}
	return json.NewEncoder(c.res).Encode(payload)
}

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
	c.res.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.res.WriteHeader(status)
	_, err := io.WriteString(c.res, text)
	return err
}

// HTML writes an HTML response.
func (c *Ctx) HTML(status int, html string) error {
	c.res.Header().Set("Content-Type", "text/html; charset=utf-8")
	c.res.WriteHeader(status)
	_, err := io.WriteString(c.res, html)
	return err
}

// Bytes writes raw bytes with a content type.
func (c *Ctx) Bytes(status int, contentType string, data []byte) error {
	if contentType != "" {
		c.res.Header().Set("Content-Type", contentType)
	}
	c.res.WriteHeader(status)
	_, err := c.res.Write(data)
	return err
}

// Redirect issues an HTTP redirect.
func (c *Ctx) Redirect(status int, url string) error {
	http.Redirect(c.res, c.req, url, status)
	c.res.written = true
	c.res.status = status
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
	_, err := io.Copy(c.res, r)
	return err
}

// Errorf is a helper for returning a formatted 500 error.
func (c *Ctx) Errorf(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}
