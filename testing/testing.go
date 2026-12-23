// Package foresttest provides a fluent testing harness for Forest applications,
// combining NestJS-style provider overrides with Laravel-style HTTP assertions.
package foresttest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest"
)

// TestApp wraps a *forest.App for isolated, fast in-memory HTTP & DI testing.
type TestApp struct {
	t   testing.TB
	app *forest.App
}

// New creates a TestApp for the given modules and options. Call OverrideValue or
// OverrideProvider before Start (or before the first request) to mock dependencies.
func New(t testing.TB, modules []*forest.Module, opts ...forest.Option) *TestApp {
	t.Helper()
	app := forest.New(modules, opts...)
	ta := &TestApp{t: t, app: app}
	t.Cleanup(func() {
		_ = app.Close(context.Background())
	})
	return ta
}

// App returns the underlying *forest.App.
func (ta *TestApp) App() *forest.App { return ta.app }

// OverrideProvider swaps a DI provider definition before application initialization.
func (ta *TestApp) OverrideProvider(def forest.ProviderDef) *TestApp {
	ta.app.Container().Override(def)
	return ta
}

// OverrideValue replaces any provider of type T with val (like NestJS overrideProvider).
func OverrideValue[T any](ta *TestApp, val T) *TestApp {
	ta.app.Container().Override(forest.Value(val))
	return ta
}

// Start initializes and bootstraps the app (called automatically on first request if omitted).
func (ta *TestApp) Start() *TestApp {
	ta.t.Helper()
	if err := ta.app.Bootstrap(context.Background()); err != nil {
		ta.t.Fatalf("foresttest: bootstrap failed: %v", err)
	}
	return ta
}

// Request starts building a fluent HTTP request against the TestApp.
func (ta *TestApp) Request(method, path string) *RequestBuilder {
	return &RequestBuilder{
		ta:      ta,
		method:  method,
		path:    path,
		headers: make(http.Header),
		query:   make(url.Values),
	}
}

func (ta *TestApp) Get(path string) *RequestBuilder    { return ta.Request(http.MethodGet, path) }
func (ta *TestApp) Post(path string) *RequestBuilder   { return ta.Request(http.MethodPost, path) }
func (ta *TestApp) Put(path string) *RequestBuilder    { return ta.Request(http.MethodPut, path) }
func (ta *TestApp) Patch(path string) *RequestBuilder  { return ta.Request(http.MethodPatch, path) }
func (ta *TestApp) Delete(path string) *RequestBuilder { return ta.Request(http.MethodDelete, path) }

// RequestBuilder builds an HTTP request fluently.
type RequestBuilder struct {
	ta      *TestApp
	method  string
	path    string
	headers http.Header
	query   url.Values
	body    []byte
}

func (rb *RequestBuilder) Header(k, v string) *RequestBuilder {
	rb.headers.Set(k, v)
	return rb
}

func (rb *RequestBuilder) Bearer(token string) *RequestBuilder {
	rb.headers.Set("Authorization", "Bearer "+token)
	return rb
}

func (rb *RequestBuilder) Query(k, v string) *RequestBuilder {
	rb.query.Add(k, v)
	return rb
}

func (rb *RequestBuilder) JSON(payload any) *RequestBuilder {
	rb.ta.t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		rb.ta.t.Fatalf("foresttest: marshal JSON failed: %v", err)
	}
	rb.body = b
	rb.headers.Set("Content-Type", "application/json")
	return rb
}

func (rb *RequestBuilder) Body(contentType string, data []byte) *RequestBuilder {
	rb.body = data
	if contentType != "" {
		rb.headers.Set("Content-Type", contentType)
	}
	return rb
}

// Do executes the request against the TestApp and returns a ResponseAssertion.
func (rb *RequestBuilder) Do() *ResponseAssertion {
	rb.ta.t.Helper()
	target := rb.path
	if len(rb.query) > 0 {
		sep := "?"
		if strings.Contains(target, "?") {
			sep = "&"
		}
		target += sep + rb.query.Encode()
	}
	var bodyReader io.Reader
	if rb.body != nil {
		bodyReader = bytes.NewReader(rb.body)
	}
	req := httptest.NewRequest(rb.method, target, bodyReader)
	for k, vals := range rb.headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	rb.ta.app.ServeHTTP(rec, req)
	return &ResponseAssertion{t: rb.ta.t, Rec: rec}
}

// ResponseAssertion provides chainable assertions on an HTTP response.
type ResponseAssertion struct {
	t   testing.TB
	Rec *httptest.ResponseRecorder
}

func (ra *ResponseAssertion) ExpectStatus(want int) *ResponseAssertion {
	ra.t.Helper()
	if ra.Rec.Code != want {
		ra.t.Fatalf("expected status %d, got %d; body: %s", want, ra.Rec.Code, ra.Rec.Body.String())
	}
	return ra
}

func (ra *ResponseAssertion) ExpectHeader(k, want string) *ResponseAssertion {
	ra.t.Helper()
	if got := ra.Rec.Header().Get(k); got != want {
		ra.t.Fatalf("expected header %s=%q, got %q", k, want, got)
	}
	return ra
}

func (ra *ResponseAssertion) ExpectHeaderContains(k, substr string) *ResponseAssertion {
	ra.t.Helper()
	if got := ra.Rec.Header().Get(k); !strings.Contains(got, substr) {
		ra.t.Fatalf("expected header %s to contain %q, got %q", k, substr, got)
	}
	return ra
}

func (ra *ResponseAssertion) ExpectBodyContains(substr string) *ResponseAssertion {
	ra.t.Helper()
	if body := ra.Rec.Body.String(); !strings.Contains(body, substr) {
		ra.t.Fatalf("expected body to contain %q, got %q", substr, body)
	}
	return ra
}

// DecodeJSON unmarshals the response body into dst.
func (ra *ResponseAssertion) DecodeJSON(dst any) *ResponseAssertion {
	ra.t.Helper()
	if err := json.Unmarshal(ra.Rec.Body.Bytes(), dst); err != nil {
		ra.t.Fatalf("failed to decode JSON response (%s): %v", ra.Rec.Body.String(), err)
	}
	return ra
}
