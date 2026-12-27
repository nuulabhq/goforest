package forest

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestConcurrentHeaderOwnershipAndMutation(t *testing.T) {
	app := New(nil, WithHealthCheck(false))
	defer app.Close(t.Context())

	app.Use(RequestID(), SecurityHeaders(), CORS(DefaultCORSConfig()))
	app.Router().GET("/items/:id", func(c *Ctx) error {
		id := c.Param("id")
		c.SetHeader("X-Item-Id", id)
		c.AddHeader("X-Multi", "a-"+id)
		c.AddHeader("X-Multi", "b-"+id)
		switch id {
		case "text":
			return c.Text(http.StatusOK, "hello-"+id)
		case "html":
			return c.HTML(http.StatusOK, "<p>"+id+"</p>")
		case "bytes":
			return c.Bytes(http.StatusOK, "application/octet-stream", []byte(id))
		default:
			return c.OK(struct {
				ID string `json:"id"`
			}{ID: id})
		}
	})

	if err := app.Init(t.Context()); err != nil {
		t.Fatal(err)
	}

	const goroutines = 16
	const iters = 100
	var wg sync.WaitGroup
	kinds := []string{"json", "text", "html", "bytes"}

	for g := range goroutines {
		wg.Go(func() {
			for i := range iters {
				id := kinds[(g+i)%len(kinds)]
				if i%5 == 0 {
					id = fmt.Sprintf("item-%d-%d", g, i)
				}
				req := httptest.NewRequest(http.MethodGet, "/items/"+id, nil)
				req.Header.Set("Origin", "https://example.com")
				req.Header.Set("X-Request-ID", fmt.Sprintf("req-%d-%d", g, i))
				rec := httptest.NewRecorder()
				app.ServeHTTP(rec, req)

				if rec.Code != http.StatusOK {
					t.Errorf("status=%d, want 200", rec.Code)
					return
				}
				h := rec.Header()
				wantReqID := fmt.Sprintf("req-%d-%d", g, i)
				if got := h.Get("X-Request-Id"); got != wantReqID {
					t.Errorf("X-Request-Id=%q, want %q", got, wantReqID)
				}
				if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
					t.Errorf("X-Content-Type-Options=%q, want nosniff", got)
				}
				if got := h.Get("X-Frame-Options"); got != "DENY" {
					t.Errorf("X-Frame-Options=%q, want DENY", got)
				}
				if got := h.Get("X-Xss-Protection"); got != "0" {
					t.Errorf("X-Xss-Protection=%q, want 0", got)
				}
				if got := h.Get("X-Item-Id"); got != id {
					t.Errorf("X-Item-Id=%q, want %q", got, id)
				}
				if got := h.Values("X-Multi"); len(got) != 2 || got[0] != "a-"+id || got[1] != "b-"+id {
					t.Errorf("X-Multi=%v, want [a-%s b-%s]", got, id, id)
				}

				// Mutate returned header slices directly and append to verify no shared backing arrays
				// across keys or across concurrent requests.
				for k, vals := range h {
					if len(vals) > 0 {
						vals[0] = "mutated-" + k
					}
					h[k] = append(vals, "appended-"+k)
				}
				// Re-check another key wasn't corrupted by append on a sibling key.
				if h["X-Frame-Options"][0] != "mutated-X-Frame-Options" {
					t.Errorf("sibling header corrupted: %v", h["X-Frame-Options"])
				}
				if h["X-Content-Type-Options"][0] != "mutated-X-Content-Type-Options" {
					t.Errorf("sibling header corrupted: %v", h["X-Content-Type-Options"])
				}
			}
		})
	}
	wg.Wait()
}

func TestConcurrentSetAndSetHeaderOnSameCtx(t *testing.T) {
	w := &dispatchWriter{header: make(http.Header)}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	c := newCtx(w, r, nil)

	// Exercise concurrent Set/Get/GetOrSet alongside header reads and CloneWith.
	c.SetHeader("X-First", "1")
	c.SetHeader("X-Second", "2")
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			k := fmt.Sprintf("k%d", i)
			c.Set(k, i)
			v, ok := c.Get(k)
			if !ok || v != i {
				t.Errorf("Get(%q) = %v, %t; want %d, true", k, v, ok, i)
			}
			clone := c.CloneWith(httptest.NewRecorder(), r)
			clone.SetHeader("X-Clone", k)
			clone.Set("clone_key", k)
			if err := clone.OK(map[string]string{"k": k}); err != nil {
				t.Errorf("clone.OK: %v", err)
			}
		})
	}
	wg.Wait()

	if err := c.OK(struct{ OK bool }{true}); err != nil {
		t.Fatal(err)
	}
	if w.header.Get("X-First") != "1" || w.header.Get("X-Second") != "2" {
		t.Fatalf("unexpected headers: %v", w.header)
	}
	if w.header.Get("X-Clone") != "" {
		t.Fatalf("clone leaked header into parent: %v", w.header)
	}
}

func TestJSONNilPayloadAndSerializeInterceptorWithHeaders(t *testing.T) {
	type item struct {
		ID     int    `json:"id" groups:"public"`
		Secret string `json:"secret" groups:"admin"`
	}
	app := New(nil, WithHealthCheck(false))
	defer app.Close(t.Context())
	app.Use(SecurityHeaders())
	app.Router().GET("/nil", func(c *Ctx) error {
		return c.JSON(http.StatusOK, nil)
	})
	app.Router().GET("/projected", func(c *Ctx) error {
		return c.OK(item{ID: 7, Secret: "top-secret"})
	}).Interceptors(SerializeInterceptor("public"))

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nil", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("nil JSON: code=%d body=%q ct=%q", rec.Code, rec.Body.String(), rec.Header().Get("Content-Type"))
	}

	rec2 := httptest.NewRecorder()
	app.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/projected", nil))
	if rec2.Code != http.StatusOK || strings.Contains(rec2.Body.String(), "top-secret") {
		t.Fatalf("projected JSON: code=%d body=%q", rec2.Code, rec2.Body.String())
	}
}

func TestStaticChainInvalidationOnIncrementalAdd(t *testing.T) {
	tree := newRouteTree()
	e1 := &routeEntry{info: RouteInfo{Method: http.MethodGet, Path: "/a/b/c/d"}}
	tree.add(e1)
	if err := tree.finalize(); err != nil {
		t.Fatal(err)
	}
	if got, _ := tree.match(http.MethodGet, "a/b/c/d", "", nil); got != e1 {
		t.Fatalf("expected e1 before incremental add")
	}
	// Adding a sibling route mid-chain without rebuild must clear stale staticPrefix.
	e2 := &routeEntry{info: RouteInfo{Method: http.MethodGet, Path: "/a/b/x"}}
	tree.add(e2)
	if got, _ := tree.match(http.MethodGet, "a/b/x", "", nil); got != e2 {
		t.Fatalf("expected e2 after incremental add, got %v", got)
	}
	if got, _ := tree.match(http.MethodGet, "a/b/c/d", "", nil); got != e1 {
		t.Fatalf("expected e1 to still match after incremental add, got %v", got)
	}
}

func TestDeepStaticChainCompressionEdgeCases(t *testing.T) {
	app := New(nil, WithHealthCheck(false))
	defer app.Close(t.Context())
	r := app.Router()

	r.GET("/api/v1/projects/settings/summary", func(c *Ctx) error {
		return c.Text(http.StatusOK, "summary")
	})
	r.POST("/api/v1/projects/settings/summary", func(c *Ctx) error {
		return c.Text(http.StatusCreated, "summary-post")
	})
	r.GET("/api/v1/projects/settings/:id/detail", func(c *Ctx) error {
		return c.Text(http.StatusOK, "detail:"+c.Param("id"))
	})
	r.GET("/deep/only/one/branch", func(c *Ctx) error {
		return c.Text(http.StatusOK, "one")
	})
	r.GET("/constrained/a/b/c/:id", func(c *Ctx) error {
		return c.Text(http.StatusOK, "num:"+c.Param("id"))
	}).Where("id", ParamInt())
	r.GET("/constrained/a/b/c/static", func(c *Ctx) error {
		return c.Text(http.StatusOK, "static")
	})

	cases := []struct {
		method, path string
		status       int
		body         string
	}{
		{"GET", "/api/v1/projects/settings/summary", 200, "summary"},
		{"POST", "/api/v1/projects/settings/summary", 201, "summary-post"},
		{"DELETE", "/api/v1/projects/settings/summary", 405, ""},
		{"GET", "/api/v1/projects/settings/summary/extra", 404, ""},
		{"GET", "/api/v1/projects/settings", 404, ""},
		{"GET", "/api/v1/projects/settings/42/detail", 200, "detail:42"},
		{"GET", "/api/v1/projects/settings/42", 404, ""},
		{"GET", "/deep/only/one/branch", 200, "one"},
		{"GET", "/deep/only/one", 404, ""},
		{"GET", "/deep/only/one/branch/more", 404, ""},
		{"GET", "/deep/only/one/branch2", 404, ""},
		{"GET", "/constrained/a/b/c/123", 200, "num:123"},
		{"GET", "/constrained/a/b/c/abc", 404, ""},
		{"GET", "/constrained/a/b/c/static", 200, "static"},
		{"POST", "/constrained/a/b/c/123", 405, ""},
		{"POST", "/constrained/a/b/c/static", 405, ""},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.status {
			t.Errorf("%s %s: status=%d, want %d (body=%q)", tc.method, tc.path, rec.Code, tc.status, rec.Body.String())
			continue
		}
		if tc.body != "" && rec.Body.String() != tc.body {
			t.Errorf("%s %s: body=%q, want %q", tc.method, tc.path, rec.Body.String(), tc.body)
		}
	}
}

func TestBufferedTargetURLParity(t *testing.T) {
	targets := []string{
		"/",
		"/health",
		"/users/42",
		"/users/42?",
		"/users/42?a=1&b=2",
		"/users/42?q=hello%20world&x=1+2",
		"/a/b/c?k=v#frag",
		"/%2e%2e/secret",
		"//example.com/path",
		"/with space",
		"/with\\slash",
	}
	for _, target := range targets {
		want, wantErr := url.ParseRequestURI(target)
		b := &BufferedRequest{
			Method:  http.MethodGet,
			Target:  target,
			Host:    "example.com",
			Context: t.Context(),
		}
		r := b.httpRequest(false)
		if wantErr != nil {
			if r.URL.Path != b.path() {
				t.Errorf("target=%q: fallback path=%q, want %q", target, r.URL.Path, b.path())
			}
			continue
		}
		if !reflect.DeepEqual(r.URL, want) {
			t.Errorf("target=%q: got %#v, want %#v", target, r.URL, want)
		}
	}
}

func BenchmarkRealMiddlewareStack(b *testing.B) {
	type account struct {
		ID   string `json:"id"`
		User string `json:"user"`
	}
	app := New(nil, WithHealthCheck(false))
	defer app.Close(b.Context())
	app.Use(RequestID(), SecurityHeaders(), CORS(DefaultCORSConfig()))
	app.Router().GET("/api/v1/accounts/:id", func(c *Ctx) error {
		return c.OK(account{ID: c.Param("id"), User: c.RequestID()})
	})
	if err := app.Init(b.Context()); err != nil {
		b.Fatal(err)
	}

	b.Run("ServeHTTP", func(b *testing.B) {
		base := httptest.NewRequest(http.MethodGet, "/api/v1/accounts/42", nil)
		base.Header.Set("Origin", "https://example.com")
		base.Header.Set("X-Request-ID", "req-123")
		req := new(http.Request)
		w := &dispatchWriter{header: make(http.Header)}
		b.ReportAllocs()
		for b.Loop() {
			*req = *base
			clear(w.header)
			w.status = 0
			app.ServeHTTP(w, req)
			if w.status != http.StatusOK {
				b.Fatalf("status=%d", w.status)
			}
		}
	})

	b.Run("Managed", func(b *testing.B) {
		handler := managedHandler(b, app)
		base := httptest.NewRequest(http.MethodGet, "/api/v1/accounts/42", nil)
		base.Header.Set("Origin", "https://example.com")
		base.Header.Set("X-Request-ID", "req-123")
		req := new(http.Request)
		w := &dispatchWriter{header: make(http.Header)}
		b.ReportAllocs()
		for b.Loop() {
			*req = *base
			clear(w.header)
			w.status = 0
			handler.ServeHTTP(w, req)
			if w.status != http.StatusOK {
				b.Fatalf("status=%d", w.status)
			}
		}
	})

	b.Run("Buffered", func(b *testing.B) {
		w := &bufferedDispatchWriter{dispatchWriter{header: make(http.Header)}}
		b.ReportAllocs()
		for b.Loop() {
			clear(w.header)
			w.status = 0
			app.ServeBuffered(w, &BufferedRequest{
				Method:  http.MethodGet,
				Target:  "/api/v1/accounts/42",
				Host:    "example.com",
				Header:  "Origin: https://example.com\r\nX-Request-ID: req-123\r\n",
				Context: b.Context(),
			})
			if w.status != http.StatusOK {
				b.Fatalf("status=%d", w.status)
			}
		}
	})
}

func BenchmarkConstrainedDispatch(b *testing.B) {
	app := New(nil, WithHealthCheck(false))
	defer app.Close(b.Context())
	r := app.Router()
	r.GET("/api/v1/users/me", func(c *Ctx) error {
		return c.OK(struct{ Me bool }{true})
	})
	r.GET("/api/v1/users/:id", func(c *Ctx) error {
		return c.OK(struct{ ID string }{c.Param("id")})
	}).Where("id", ParamInt())
	r.GET("/api/v1/users/:slug", func(c *Ctx) error {
		return c.OK(struct{ Slug string }{c.Param("slug")})
	})
	if err := app.Init(b.Context()); err != nil {
		b.Fatal(err)
	}
	handler := managedHandler(b, app)

	for _, tc := range []struct {
		name, path string
	}{
		{"Static", "/api/v1/users/me"},
		{"ConstrainedInt", "/api/v1/users/42"},
		{"FallbackSlug", "/api/v1/users/alice"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			base := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req := new(http.Request)
			w := &dispatchWriter{header: make(http.Header)}
			b.ReportAllocs()
			for b.Loop() {
				*req = *base
				clear(w.header)
				w.status = 0
				handler.ServeHTTP(w, req)
				if w.status != http.StatusOK {
					b.Fatalf("status=%d", w.status)
				}
			}
		})
	}
}

func BenchmarkStrictJSONChunked(b *testing.B) {
	type order struct {
		SKU      string `json:"sku" validate:"required"`
		Quantity int    `json:"quantity" validate:"min=1,max=1000"`
	}
	app := New(nil, WithHealthCheck(false))
	defer app.Close(b.Context())
	app.Router().POST("/orders", func(c *Ctx) error {
		var in order
		if err := c.BindJSONStrict(&in); err != nil {
			return err
		}
		return c.Created(in)
	})
	if err := app.Init(b.Context()); err != nil {
		b.Fatal(err)
	}
	handler := managedHandler(b, app)
	data := []byte(`{"sku":"cedar","quantity":3}`)
	var reader bytes.Reader
	reader.Reset(data)
	base := httptest.NewRequest(http.MethodPost, "/orders", &reader)
	base.ContentLength = -1
	req := new(http.Request)
	w := &dispatchWriter{header: make(http.Header)}
	b.ReportAllocs()
	for b.Loop() {
		*req = *base
		reader.Reset(data)
		clear(w.header)
		w.status = 0
		handler.ServeHTTP(w, req)
		if w.status != http.StatusCreated {
			b.Fatalf("status=%d", w.status)
		}
	}
}

func TestHeaderCanonicalParityReference(t *testing.T) {
	headers := []string{
		"Content-Type", "Content-Length", "Content-Encoding", "Content-Disposition",
		"Content-Security-Policy", "Cache-Control", "Accept", "Accept-Encoding",
		"Accept-Language", "Authorization", "Origin", "Referer", "Referrer-Policy",
		"User-Agent", "Vary", "Location", "Allow", "Retry-After", "Cookie", "Set-Cookie",
		"X-Content-Type-Options", "X-Frame-Options", "X-Forwarded-For", "X-Forwarded-Proto",
		"X-Forwarded-Host", "X-Request-Id", "X-Trace-Id", "X-Api-Key", "X-Real-Ip",
		"X-Xss-Protection", "X-Ratelimit-Limit", "X-Ratelimit-Remaining", "X-Ratelimit-Reset",
		"Strict-Transport-Security", "Cross-Origin-Opener-Policy", "Cross-Origin-Resource-Policy",
		"Cross-Origin-Embedder-Policy", "Permissions-Policy",
		"Access-Control-Allow-Origin", "Access-Control-Allow-Methods",
		"Access-Control-Allow-Headers", "Access-Control-Expose-Headers",
		"Access-Control-Allow-Credentials", "Access-Control-Max-Age",
		"If-None-Match", "If-Modified-Since", "Last-Modified", "Etag", "Www-Authenticate",
		"X-Cache", "Pragma",
		"X-Request-ID", "x-request-id", "X-Trace-ID", "x-trace-id",
		"X-XSS-Protection", "x-xss-protection", "X-API-Key", "x-api-key",
		"X-Real-IP", "x-real-ip", "X-RateLimit-Limit", "X-RateLimit-Remaining",
		"X-RateLimit-Reset", "X-DNS-Prefetch-Control", "ETag", "etag",
		"WWW-Authenticate", "content-type", "authorization", "accept", "origin",
		"", "x-custom-header", "X-CUSTOM-123", "a", "bad header",
	}
	for _, h := range headers {
		if got, want := canonicalHeaderKey(h), textproto.CanonicalMIMEHeaderKey(h); got != want {
			t.Errorf("canonicalHeaderKey(%q) = %q, want %q", h, got, want)
		}
	}
}

// FuzzCompressedRouteParity treats a segment-by-segment walk as the reference.
// Neither prefix compression nor enabling advanced matching on an unrelated
// route may change the selected handler or turn a method error into a match.
func FuzzCompressedRouteParity(f *testing.F) {
	plain, optimized := newRouteTree(), newRouteTree()
	// Match production's VersionHeader setup before passing request versions.
	plain.headerVersioning, optimized.headerVersioning = true, true
	for _, info := range []RouteInfo{
		{Method: "GET", Path: "/api/v1/forest/trails/list", Version: "2"},
		{Method: "POST", Path: "/api/v1/forest/trails/list"},
		{Method: "GET", Path: "/api/v1/forest/:area/map/points/:id"},
		{Method: "GET", Path: "/api/v1/forest/*path"},
		{Method: "GET", Path: "/assets/icons/day/*file"},
	} {
		entry := &routeEntry{info: info}
		plain.add(entry)
		optimized.add(entry)
	}
	optimized.root.compressStaticChain()
	for _, target := range []string{
		"api/v1/forest", "api/v1/forestry", "api/v1/forest/trails/list",
		"api/v1/forest/trails/list/extra", "api/v1/forest/北/map/points/42",
		"api/v1/forest//map/points/42", "assets/icons/day", "assets/icons/daylight",
		"assets/icons/day/one/two", "assets/icons", "",
	} {
		f.Add(target)
	}
	f.Fuzz(func(t *testing.T, target string) {
		for _, method := range []string{"GET", "HEAD", "POST", "DELETE"} {
			for _, version := range []string{"", "1", "2"} {
				want, allow := plain.match(method, target, version, nil)
				got, methods := optimized.match(method, target, version, nil)
				adv, advancedMethods := optimized.matchAdvanced(method, target, version, RouteMatch{method: method, path: target})
				if got != want || adv != want || !slices.Equal(methods, allow) || !slices.Equal(advancedMethods, allow) {
					t.Fatalf("%s %q version %q: reference %p %v, compressed %p %v, advanced %p %v",
						method, target, version, want, allow, got, methods, adv, advancedMethods)
				}
			}
		}
	})
}
