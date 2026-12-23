// Package e2e provides Forest's pure-Go End-to-End (E2E) testing framework.
//
// Unlike in-memory httptest recorders, e2e.Start launches a real TCP HTTP server
// (or connects to a remote staging URL via e2e.Remote) and provides:
//   - Fluent HTTP assertions, cookie jars, and auth personas (JWT, Bearer, API Key)
//   - JSONPath querying, value capture across steps, and golden snapshot testing
//   - First-class GraphQL E2E client
//   - Pure-Go RFC 6455 WebSocket & Server-Sent Events (SSE) realtime clients
//   - Flake-free Eventually / Consistently assertions for queues, workflows & events
//   - Multi-step Scenario runner with timing and JUnit XML / JSON report export
//   - Built-in concurrent LoadTest runner with p50/p95/p99 latency assertions
package e2e

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
)

// Suite manages a live E2E target (local Forest App or remote URL) and HTTP clients.
type Suite struct {
	t           testing.TB
	app         *forest.App
	baseURL     string
	server      *http.Server
	client      *http.Client
	defaultHdrs http.Header
	gqlPath     string
}

// SuiteOption configures an E2E Suite.
type SuiteOption func(*Suite)

// WithTimeout sets the HTTP client timeout (default 15s).
func WithTimeout(d time.Duration) SuiteOption {
	return func(s *Suite) { s.client.Timeout = d }
}

// WithGraphQLPath sets the default GraphQL endpoint path (default "/graphql").
func WithGraphQLPath(p string) SuiteOption {
	return func(s *Suite) { s.gqlPath = p }
}

// WithDefaultHeader attaches a header to every request made by this suite.
func WithDefaultHeader(k, v string) SuiteOption {
	return func(s *Suite) { s.defaultHdrs.Set(k, v) }
}

// Start bootstraps a *forest.App on an ephemeral local TCP port (127.0.0.1:0)
// and registers automatic graceful shutdown via t.Cleanup.
func Start(t testing.TB, app *forest.App, opts ...SuiteOption) *Suite {
	t.Helper()
	if err := app.Bootstrap(context.Background()); err != nil {
		t.Fatalf("e2e: failed to bootstrap Forest app: %v", err)
	}
	s := startHandler(t, app, opts...)
	s.app = app
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = app.Close(ctx)
	})
	return s
}

// StartHandler launches any standard http.Handler on an ephemeral local TCP port.
func StartHandler(t testing.TB, h http.Handler, opts ...SuiteOption) *Suite {
	t.Helper()
	return startHandler(t, h, opts...)
}

func startHandler(t testing.TB, h http.Handler, opts ...SuiteOption) *Suite {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("e2e: failed to listen on ephemeral port: %v", err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()

	jar, _ := cookiejar.New(nil)
	s := &Suite{
		t:           t,
		baseURL:     "http://" + ln.Addr().String(),
		server:      srv,
		client:      &http.Client{Timeout: 15 * time.Second, Jar: jar},
		defaultHdrs: make(http.Header),
		gqlPath:     "/graphql",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return s
}

// Remote targets an already-running remote HTTP server (e.g. staging or Docker Compose),
// letting the exact same E2E tests run locally or against live environments.
func Remote(t testing.TB, baseURL string, opts ...SuiteOption) *Suite {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	s := &Suite{
		t:           t,
		baseURL:     strings.TrimRight(baseURL, "/"),
		client:      &http.Client{Timeout: 15 * time.Second, Jar: jar},
		defaultHdrs: make(http.Header),
		gqlPath:     "/graphql",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// BaseURL returns the live server URL (e.g. "http://127.0.0.1:54321").
func (s *Suite) BaseURL() string { return s.baseURL }

// App returns the underlying *forest.App (nil for Remote or StartHandler suites).
func (s *Suite) App() *forest.App { return s.app }

// Client returns the underlying *http.Client (with its cookie jar).
func (s *Suite) Client() *http.Client { return s.client }

// Clone creates an isolated persona/session sharing the same server URL but with
// its own cookie jar and default headers (great for multi-user E2E tests).
func (s *Suite) Clone() *Suite {
	jar, _ := cookiejar.New(nil)
	hdrs := make(http.Header, len(s.defaultHdrs))
	for k, vals := range s.defaultHdrs {
		hdrs[k] = append([]string(nil), vals...)
	}
	return &Suite{
		t:           s.t,
		app:         s.app,
		baseURL:     s.baseURL,
		server:      s.server,
		client:      &http.Client{Timeout: s.client.Timeout, Jar: jar},
		defaultHdrs: hdrs,
		gqlPath:     s.gqlPath,
	}
}

// AsBearer returns a cloned session authenticated with a Bearer token.
func (s *Suite) AsBearer(token string) *Suite {
	c := s.Clone()
	c.defaultHdrs.Set("Authorization", "Bearer "+token)
	return c
}

// AsAPIKey returns a cloned session authenticated with X-API-Key.
func (s *Suite) AsAPIKey(key string) *Suite {
	c := s.Clone()
	c.defaultHdrs.Set("X-API-Key", key)
	return c
}

// AsJWT mints a real signed JWT using jwtSvc and returns an authenticated session.
func (s *Suite) AsJWT(jwtSvc *auth.JWT, claims auth.Claims) *Suite {
	s.t.Helper()
	tok, err := jwtSvc.Sign(claims)
	if err != nil {
		s.t.Fatalf("e2e: AsJWT sign failed: %v", err)
	}
	return s.AsBearer(tok)
}

// URL builds a full URL relative to the suite's BaseURL.
func (s *Suite) URL(path string) string {
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return s.baseURL + path
}

// AssertOpenAPIValid fetches /openapi.json and verifies it is valid OpenAPI 3.1.
func (s *Suite) AssertOpenAPIValid(specPath ...string) map[string]any {
	s.t.Helper()
	p := "/openapi.json"
	if len(specPath) > 0 && specPath[0] != "" {
		p = specPath[0]
	}
	var spec map[string]any
	s.Get(p).Do().ExpectOK().DecodeJSON(&spec)
	if fmt.Sprint(spec["openapi"]) != "3.1.0" {
		s.t.Fatalf("e2e: expected openapi 3.1.0 at %s, got %v", p, spec["openapi"])
	}
	if _, ok := spec["paths"].(map[string]any); !ok {
		s.t.Fatalf("e2e: expected paths object in OpenAPI spec at %s", p)
	}
	return spec
}
