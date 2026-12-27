// Package httpclient provides Forest's injectable, type-safe outbound HTTP client
// (NestJS HttpModule / @nestjs/axios equivalent) with generic Get/Post/Put/Patch/Delete,
// exponential backoff retries, request/response interceptors, and automatic W3C
// traceparent distributed tracing propagation.
package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/trace"
)

// Config configures a Forest outbound HTTP *Client.
type Config struct {
	BaseURL        string
	Timeout        time.Duration
	DefaultHeaders map[string]string
	Retries        int           // number of retry attempts on network error or 5xx/429
	RetryWait      time.Duration // base backoff delay (doubles each retry; default 100ms)
	Transport      http.RoundTripper
}

// RequestInterceptor mutates or inspects an outgoing *http.Request before dispatch.
type RequestInterceptor func(req *http.Request) error

// ResponseInterceptor inspects a completed *http.Response.
type ResponseInterceptor func(resp *http.Response) error

// Client is an injectable, concurrency-safe outbound HTTP client.
type Client struct {
	baseURL    string
	httpClient *http.Client
	headers    map[string]string
	retries    int
	retryWait  time.Duration
	reqInter   []RequestInterceptor
	respInter  []ResponseInterceptor
}

// New creates a new outbound HTTP *Client.
func New(cfg Config) *Client {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	wait := cfg.RetryWait
	if wait <= 0 {
		wait = 100 * time.Millisecond
	}
	hdrs := make(map[string]string, len(cfg.DefaultHeaders))
	for k, v := range cfg.DefaultHeaders {
		hdrs[k] = v
	}
	return &Client{
		baseURL: strings.TrimRight(cfg.BaseURL, "/"),
		httpClient: &http.Client{
			Timeout:   timeout,
			Transport: cfg.Transport,
		},
		headers:   hdrs,
		retries:   cfg.Retries,
		retryWait: wait,
	}
}

// UseRequest registers request interceptors (e.g. auth headers, signing, logging).
func (c *Client) UseRequest(fns ...RequestInterceptor) *Client {
	c.reqInter = append(c.reqInter, fns...)
	return c
}

// UseResponse registers response interceptors.
func (c *Client) UseResponse(fns ...ResponseInterceptor) *Client {
	c.respInter = append(c.respInter, fns...)
	return c
}

// CallOption customizes a single outbound HTTP request.
type CallOption func(*callOptions)

type callOptions struct {
	headers     map[string]string
	query       url.Values
	timeout     time.Duration
	contentType string
}

func WithHeader(k, v string) CallOption {
	return func(o *callOptions) {
		if o.headers == nil {
			o.headers = make(map[string]string)
		}
		o.headers[k] = v
	}
}

func WithBearer(token string) CallOption {
	return WithHeader("Authorization", "Bearer "+token)
}

func WithQuery(k, v string) CallOption {
	return func(o *callOptions) {
		if o.query == nil {
			o.query = make(url.Values)
		}
		o.query.Add(k, v)
	}
}

// WithQueryValues appends all key/value pairs from values to the request query string.
func WithQueryValues(values url.Values) CallOption {
	return func(o *callOptions) {
		if len(values) == 0 {
			return
		}
		if o.query == nil {
			o.query = make(url.Values, len(values))
		}
		for k, vs := range values {
			for _, v := range vs {
				o.query.Add(k, v)
			}
		}
	}
}

// WithContentType sets the request Content-Type header for this call.
func WithContentType(contentType string) CallOption {
	return func(o *callOptions) {
		o.contentType = contentType
	}
}

// WithTimeout overrides the configured HTTP timeout for the entire call,
// including retries. An earlier caller deadline still wins.
// For streaming calls (DoRaw/Stream/Download), the timeout bounds both request
// dispatch and reading the response body until Close. For DialWebSocket, it
// bounds the WebSocket upgrade handshake.
func WithTimeout(d time.Duration) CallOption {
	return func(o *callOptions) {
		o.timeout = d
	}
}

func collectCallOptions(opts []CallOption) callOptions {
	var opt callOptions
	for _, o := range opts {
		if o != nil {
			o(&opt)
		}
	}
	return opt
}

// StatusError is returned when an outbound HTTP call receives a non-2xx status code.
type StatusError struct {
	Status int
	Body   string
	URL    string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("httpclient: %s returned HTTP %d: %s", e.URL, e.Status, e.Body)
}

// Response wraps a decoded typed HTTP response.
type Response[T any] struct {
	Status  int
	Headers http.Header
	Data    T
	RawBody []byte
}

func Get[Res any](ctx context.Context, c *Client, path string, opts ...CallOption) (*Response[Res], error) {
	return DoJSON[any, Res](ctx, c, http.MethodGet, path, nil, opts...)
}

func Post[Req any, Res any](ctx context.Context, c *Client, path string, body Req, opts ...CallOption) (*Response[Res], error) {
	return DoJSON[Req, Res](ctx, c, http.MethodPost, path, &body, opts...)
}

func Put[Req any, Res any](ctx context.Context, c *Client, path string, body Req, opts ...CallOption) (*Response[Res], error) {
	return DoJSON[Req, Res](ctx, c, http.MethodPut, path, &body, opts...)
}

func Patch[Req any, Res any](ctx context.Context, c *Client, path string, body Req, opts ...CallOption) (*Response[Res], error) {
	return DoJSON[Req, Res](ctx, c, http.MethodPatch, path, &body, opts...)
}

func Delete[Res any](ctx context.Context, c *Client, path string, opts ...CallOption) (*Response[Res], error) {
	return DoJSON[any, Res](ctx, c, http.MethodDelete, path, nil, opts...)
}

// DoJSON executes a typed HTTP request with retries, interceptors, and W3C tracing.
func DoJSON[Req any, Res any](ctx context.Context, c *Client, method, path string, body *Req, opts ...CallOption) (*Response[Res], error) {
	var bodyBytes []byte
	var defaultCT string
	if body != nil {
		var err error
		bodyBytes, err = json.Marshal(*body)
		if err != nil {
			return nil, fmt.Errorf("httpclient: marshal body: %w", err)
		}
		defaultCT = "application/json"
	}
	return doBuffered[Res](ctx, c, method, path, bodyBytes, defaultCT, opts...)
}

func doBuffered[Res any](ctx context.Context, c *Client, method, path string, bodyBytes []byte, defaultContentType string, opts ...CallOption) (*Response[Res], error) {
	opt := collectCallOptions(opts)
	client := c.httpClient
	if opt.timeout > 0 {
		client = c.streamingHTTPClient()
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opt.timeout)
		defer cancel()
	}

	fullURL := c.resolveURL(path, opt.query)

	ctx, sp := trace.Start(ctx, trace.KindHTTP, "http.client "+method+" "+path,
		trace.WithAttrs(map[string]any{
			"http.method": method,
			"http.url":    fullURL,
		}),
	)

	var lastErr error
	attempts := c.retries + 1
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			wait := c.retryWait * time.Duration(1<<(attempt-1))
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				sp.End(ctx.Err())
				return nil, ctx.Err()
			}
		}

		var reader io.Reader
		if bodyBytes != nil {
			reader = bytes.NewReader(bodyBytes)
		}
		req, err := c.prepareRequest(ctx, method, fullURL, reader, defaultContentType, opt)
		if err != nil {
			sp.End(err)
			return nil, err
		}

		httpResp, err := client.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				break
			}
			continue
		}

		raw, readErr := io.ReadAll(httpResp.Body)
		_ = httpResp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}

		for _, inter := range c.respInter {
			if err := inter(httpResp); err != nil {
				sp.End(err)
				return nil, err
			}
		}

		sp.SetAttr("http.status_code", httpResp.StatusCode)

		// Retry on transient 5xx or 429 responses
		if httpResp.StatusCode >= 500 || httpResp.StatusCode == http.StatusTooManyRequests {
			lastErr = &StatusError{Status: httpResp.StatusCode, Body: string(raw), URL: fullURL}
			continue
		}
		if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
			stErr := &StatusError{Status: httpResp.StatusCode, Body: string(raw), URL: fullURL}
			sp.End(stErr)
			return nil, stErr
		}

		decoded, err := decodeJSONResponse[Res](raw, httpResp.StatusCode, fullURL)
		if err != nil {
			sp.End(err)
			return nil, err
		}
		sp.End(nil)
		return &Response[Res]{
			Status:  httpResp.StatusCode,
			Headers: httpResp.Header,
			Data:    decoded,
			RawBody: raw,
		}, nil
	}

	if lastErr == nil {
		lastErr = errors.New("httpclient: request failed")
	}
	sp.End(lastErr)
	return nil, lastErr
}

func decodeJSONResponse[Res any](raw []byte, status int, fullURL string) (Res, error) {
	var decoded Res
	if len(raw) > 0 && status != http.StatusNoContent {
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return decoded, fmt.Errorf("httpclient: decode response from %s: %w", fullURL, err)
		}
	}
	return decoded, nil
}

func (c *Client) prepareRequest(ctx context.Context, method, fullURL string, body io.Reader, defaultContentType string, opt callOptions) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return nil, err
	}
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	if defaultContentType != "" && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", defaultContentType)
	}
	if opt.contentType != "" {
		req.Header.Set("Content-Type", opt.contentType)
	}
	for k, v := range opt.headers {
		req.Header.Set(k, v)
	}
	// Inject W3C traceparent for seamless distributed tracing
	if tp := trace.TraceParent(ctx); tp != "" {
		req.Header.Set(trace.TraceParentKey, tp)
	}
	for _, inter := range c.reqInter {
		if err := inter(req); err != nil {
			return nil, err
		}
	}
	return req, nil
}

func (c *Client) streamingHTTPClient() *http.Client {
	cloned := *c.httpClient
	cloned.Timeout = 0
	return &cloned
}

func (c *Client) resolveURL(path string, query url.Values) string {
	target := path
	if !hasURLScheme(path) {
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		target = c.baseURL + path
	}
	if len(query) > 0 {
		sep := "?"
		if strings.Contains(target, "?") {
			sep = "&"
		}
		target += sep + query.Encode()
	}
	return target
}

func hasURLScheme(raw string) bool {
	return strings.HasPrefix(raw, "http://") ||
		strings.HasPrefix(raw, "https://") ||
		strings.HasPrefix(raw, "ws://") ||
		strings.HasPrefix(raw, "wss://")
}

// Module registers a global *httpclient.Client in Forest DI (NestJS HttpModule.register).
func Module(cfg Config) *forest.Module {
	return forest.NewModule("httpclient").
		Global().
		Providers(forest.Value(New(cfg)))
}
