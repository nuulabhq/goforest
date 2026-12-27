package forest_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/nuulabhq/goforest"
)

func BenchmarkHTTPDispatchExtended(b *testing.B) {
	type order struct {
		SKU      string `json:"sku" validate:"required"`
		Quantity int    `json:"quantity" validate:"min=1,max=1000"`
	}
	type account struct {
		ID   string `json:"id"`
		User string `json:"user"`
	}

	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(b.Context())
	r := app.Router()

	r.GET("/api/v1/projects/settings/summary", func(c *forest.Ctx) error {
		return c.OK(struct {
			OK bool `json:"ok"`
		}{true})
	})
	r.GET("/plain", func(c *forest.Ctx) error {
		return c.Text(http.StatusOK, "hello world")
	})
	r.POST("/strict-orders", func(c *forest.Ctx) error {
		var in order
		if err := c.BindJSONStrict(&in); err != nil {
			return err
		}
		return c.Created(in)
	})
	r.Group("/account",
		func(next forest.HandlerFunc) forest.HandlerFunc {
			return func(c *forest.Ctx) error {
				c.SetHeader("X-Request-Id", c.Header("X-Request-Id"))
				return next(c)
			}
		},
		func(next forest.HandlerFunc) forest.HandlerFunc {
			return func(c *forest.Ctx) error {
				c.SetHeader("X-Content-Type-Options", "nosniff")
				c.SetHeader("X-Frame-Options", "DENY")
				return next(c)
			}
		},
		func(next forest.HandlerFunc) forest.HandlerFunc {
			return func(c *forest.Ctx) error {
				if c.Header("Authorization") != "Bearer secret" {
					return c.JSON(http.StatusUnauthorized, struct {
						Error string `json:"error"`
					}{"unauthorized"})
				}
				c.Set("user", "ranger")
				return next(c)
			}
		},
	).GET("/:id", func(c *forest.Ctx) error {
		user, _ := forest.GetAs[string](c, "user")
		return c.OK(account{ID: c.Param("id"), User: user})
	})
	r.GET("/std/:id", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(r.PathValue("id")))
	}))

	if err := app.Init(b.Context()); err != nil {
		b.Fatal(err)
	}

	b.Run("DeepStaticJSON", func(b *testing.B) {
		base := httptest.NewRequest(http.MethodGet, "/api/v1/projects/settings/summary", nil)
		req := new(http.Request)
		w := &benchmarkResponse{header: make(http.Header)}
		b.ReportAllocs()
		for b.Loop() {
			*req = *base
			clear(w.header)
			w.status, w.size = 0, 0
			app.ServeHTTP(w, req)
			if w.status != http.StatusOK || w.size == 0 {
				b.Fatalf("unexpected: %d %d", w.status, w.size)
			}
		}
	})

	b.Run("MiddlewareParamJSON", func(b *testing.B) {
		base := httptest.NewRequest(http.MethodGet, "/account/42", nil)
		base.Header.Set("Authorization", "Bearer secret")
		base.Header.Set("X-Request-Id", "req-123")
		req := new(http.Request)
		w := &benchmarkResponse{header: make(http.Header)}
		b.ReportAllocs()
		for b.Loop() {
			*req = *base
			clear(w.header)
			w.status, w.size = 0, 0
			app.ServeHTTP(w, req)
			if w.status != http.StatusOK || w.size == 0 {
				b.Fatalf("unexpected: %d %d", w.status, w.size)
			}
		}
	})

	b.Run("StdHandlerParam", func(b *testing.B) {
		base := httptest.NewRequest(http.MethodGet, "/std/42", nil)
		req := new(http.Request)
		w := &benchmarkResponse{header: make(http.Header)}
		b.ReportAllocs()
		for b.Loop() {
			*req = *base
			clear(w.header)
			w.status, w.size = 0, 0
			app.ServeHTTP(w, req)
			if w.status != http.StatusOK || w.size != 2 {
				b.Fatalf("unexpected: %d %d", w.status, w.size)
			}
		}
	})

	b.Run("StrictJSONPost", func(b *testing.B) {
		data := []byte(`{"sku":"cedar","quantity":3}`)
		var reader bytes.Reader
		reader.Reset(data)
		base := httptest.NewRequest(http.MethodPost, "/strict-orders", &reader)
		base.Header.Set("Content-Type", "application/json")
		req := new(http.Request)
		w := &benchmarkResponse{header: make(http.Header)}
		b.ReportAllocs()
		for b.Loop() {
			*req = *base
			reader.Reset(data)
			clear(w.header)
			w.status, w.size = 0, 0
			app.ServeHTTP(w, req)
			if w.status != http.StatusCreated || w.size == 0 {
				b.Fatalf("unexpected: %d %d", w.status, w.size)
			}
		}
	})

	b.Run("TextResponse", func(b *testing.B) {
		base := httptest.NewRequest(http.MethodGet, "/plain", nil)
		req := new(http.Request)
		w := &benchmarkResponse{header: make(http.Header)}
		b.ReportAllocs()
		for b.Loop() {
			*req = *base
			clear(w.header)
			w.status, w.size = 0, 0
			app.ServeHTTP(w, req)
			if w.status != http.StatusOK || w.size == 0 {
				b.Fatalf("unexpected: %d %d", w.status, w.size)
			}
		}
	})

	b.Run("NotFound", func(b *testing.B) {
		base := httptest.NewRequest(http.MethodGet, "/does/not/exist", nil)
		req := new(http.Request)
		w := &benchmarkResponse{header: make(http.Header)}
		b.ReportAllocs()
		for b.Loop() {
			*req = *base
			clear(w.header)
			w.status, w.size = 0, 0
			app.ServeHTTP(w, req)
			if w.status != http.StatusNotFound {
				b.Fatalf("unexpected: %d", w.status)
			}
		}
	})

	b.Run("LargeRouteTableParam", func(b *testing.B) {
		big := forest.New(nil, forest.WithHealthCheck(false))
		defer big.Close(b.Context())
		br := big.Router()
		for i := range 60 {
			br.GET(fmt.Sprintf("/resource-%02d/:id", i), func(c *forest.Ctx) error {
				return c.OK(struct {
					ID string `json:"id"`
				}{c.Param("id")})
			})
		}
		if err := big.Init(b.Context()); err != nil {
			b.Fatal(err)
		}
		base := httptest.NewRequest(http.MethodGet, "/resource-42/99", nil)
		req := new(http.Request)
		w := &benchmarkResponse{header: make(http.Header)}
		b.ReportAllocs()
		for b.Loop() {
			*req = *base
			clear(w.header)
			w.status, w.size = 0, 0
			big.ServeHTTP(w, req)
			if w.status != http.StatusOK || w.size == 0 {
				b.Fatalf("unexpected: %d %d", w.status, w.size)
			}
		}
	})
}

func TestMatchedPathValuesAndConcurrentRequestAccess(t *testing.T) {
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())

	app.Router().GET("/items/:id/parts/:part", func(c *forest.Ctx) error {
		// Read Ctx helpers first.
		if c.Method() != http.MethodGet || c.Path() != "/items/99/parts/bolt" {
			t.Errorf("unexpected method/path: %s %s", c.Method(), c.Path())
		}
		if c.Param("id") != "99" || c.Param("part") != "bolt" {
			t.Errorf("unexpected params: %q %q", c.Param("id"), c.Param("part"))
		}
		// Concurrent calls to c.Request() must see the same PathValues.
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				<-start
				r := c.Request()
				if r.PathValue("id") != "99" || r.PathValue("part") != "bolt" {
					t.Errorf("concurrent PathValue mismatch: %q %q", r.PathValue("id"), r.PathValue("part"))
				}
			})
		}
		close(start)
		wg.Wait()

		// Subsequent SetPathValue mutation by caller must persist across later c.Request() calls.
		c.Request().SetPathValue("id", "overridden")
		if c.Request().PathValue("id") != "overridden" {
			t.Errorf("expected manual SetPathValue to persist, got %q", c.Request().PathValue("id"))
		}
		if c.Param("id") != "99" {
			t.Errorf("expected Ctx.Param to remain immutable, got %q", c.Param("id"))
		}
		return c.NoContent()
	})

	req := httptest.NewRequest(http.MethodGet, "/items/99/parts/bolt", nil)
	req.SetPathValue("id", "spoofed")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestWithContextBeforeRequestPreservesPathValues(t *testing.T) {

	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())

	app.Use(func(next forest.HandlerFunc) forest.HandlerFunc {
		return func(c *forest.Ctx) error {
			// Replace context before anything calls c.Request().
			c.WithContext(c.Context())
			return next(c)
		}
	})
	app.Router().GET("/orgs/:org", func(c *forest.Ctx) error {
		if c.Param("org") != "cedar" {
			t.Errorf("Param=%q, want cedar", c.Param("org"))
		}
		if c.Request().PathValue("org") != "cedar" {
			t.Errorf("PathValue=%q, want cedar", c.Request().PathValue("org"))
		}

		return c.Text(http.StatusOK, c.Request().PathValue("org"))
	})

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/orgs/cedar", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "cedar" {
		t.Fatalf("got %d %q, want 200 cedar", rec.Code, rec.Body.String())
	}
}

func TestConcurrentLocalsAndSerialization(t *testing.T) {
	type userDTO struct {
		ID     int    `json:"id" groups:"public"`
		Secret string `json:"secret" groups:"admin"`
	}
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())

	app.Router().GET("/concurrent-locals", func(c *forest.Ctx) error {
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range 16 {
			wg.Go(func() {
				<-start
				k := fmt.Sprintf("k%d", i%4)
				c.Set(k, i)
				_, _ = c.Get(k)
				_ = forest.GetOrSet(c, "shared", func() int { return 7 })
			})
		}
		close(start)
		wg.Wait()
		v, ok := forest.GetAs[int](c, "shared")
		if !ok || v != 7 {
			t.Errorf("shared=%v ok=%v, want 7 true", v, ok)
		}
		return c.OK(userDTO{ID: 1, Secret: "hidden"})
	}).Interceptors(forest.SerializeInterceptor("public"))

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/concurrent-locals", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("hidden")) {
		t.Fatalf("SerializeInterceptor did not project response: %s", rec.Body.String())
	}
}

func TestLargeRouteTableAndRoutingEdgeCases(t *testing.T) {
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())
	r := app.Router()

	// Exceed small static-child slice threshold (> 8 static children on root).
	for i := range 20 {
		name := fmt.Sprintf("svc-%02d", i)
		r.GET("/"+name, func(c *forest.Ctx) error { return c.Text(http.StatusOK, name) })
		r.GET("/"+name+"/:id", func(c *forest.Ctx) error { return c.Text(http.StatusOK, name+":"+c.Param("id")) })
	}
	r.POST("/svc-05", func(c *forest.Ctx) error { return c.Text(http.StatusCreated, "created") })
	r.GET("/svc-05/special/deep", func(c *forest.Ctx) error { return c.Text(http.StatusOK, "deep") })
	r.GET("/svc-05/:id/deep", func(c *forest.Ctx) error { return c.Text(http.StatusOK, "param-deep:"+c.Param("id")) })
	r.GET("/svc-05/*rest", func(c *forest.Ctx) error { return c.Text(http.StatusOK, "wild:"+c.Param("rest")) })

	cases := []struct {
		method, path string
		status       int
		body         string
	}{
		{http.MethodGet, "/svc-00", http.StatusOK, "svc-00"},
		{http.MethodGet, "/svc-19", http.StatusOK, "svc-19"},
		{http.MethodHead, "/svc-19", http.StatusOK, "svc-19"},
		{http.MethodGet, "/svc-12/abc", http.StatusOK, "svc-12:abc"},
		{http.MethodPost, "/svc-05", http.StatusCreated, "created"},
		{http.MethodDelete, "/svc-05", http.StatusMethodNotAllowed, ""},
		{http.MethodGet, "/svc-05/special/deep", http.StatusOK, "deep"},
		{http.MethodGet, "/svc-05/special/other", http.StatusOK, "wild:special/other"},
		{http.MethodGet, "/svc-05/foo/deep", http.StatusOK, "param-deep:foo"},
		{http.MethodGet, "/missing", http.StatusNotFound, ""},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.status {
			t.Errorf("%s %s: status %d, want %d (body=%q)", tc.method, tc.path, rec.Code, tc.status, rec.Body.String())
			continue
		}
		if tc.body != "" && rec.Body.String() != tc.body {
			t.Errorf("%s %s: body %q, want %q", tc.method, tc.path, rec.Body.String(), tc.body)
		}
		if tc.status == http.StatusMethodNotAllowed && rec.Header().Get("Allow") != "GET, POST" {
			t.Errorf("%s %s: Allow=%q, want %q", tc.method, tc.path, rec.Header().Get("Allow"), "GET, POST")
		}
	}
}

func TestCtxSizeAndTextBytesWritten(t *testing.T) {
	if got := unsafe.Sizeof(forest.Ctx{}); got > 112 {
		t.Fatalf("sizeof(forest.Ctx) = %d, want <= 112", got)
	}

	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())
	var written int64
	app.Router().GET("/text", func(c *forest.Ctx) error {
		if err := c.Text(http.StatusOK, "hello forest"); err != nil {
			return err
		}
		written = c.BytesWritten()
		return nil
	})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/text", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "hello forest" || written != int64(len("hello forest")) {
		t.Fatalf("code=%d body=%q written=%d", rec.Code, rec.Body.String(), written)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type=%q", ct)
	}
}

type failAfterReader struct {
	data []byte
	done bool
}

func (f *failAfterReader) Read(p []byte) (int, error) {
	if !f.done {
		f.done = true
		n := copy(p, f.data)
		return n, nil
	}
	return 0, errors.New("read failed")
}

func TestBindJSONStrictPooledEdgeCases(t *testing.T) {
	type payload struct {
		Name string `json:"name" validate:"required"`
	}
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())
	app.Router().POST("/strict", func(c *forest.Ctx) error {
		var in payload
		if err := c.BindJSONStrict(&in); err != nil {
			return err
		}
		return c.Created(in)
	})

	// 1. Body larger than 64 KiB with lying small ContentLength.
	largeName := strings.Repeat("a", 70_000)
	largeBody := `{"name":"` + largeName + `"}`
	req := httptest.NewRequest(http.MethodPost, "/strict", strings.NewReader(largeBody))
	req.ContentLength = 10
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), largeName) {
		t.Fatalf("large body failed: status=%d len=%d", rec.Code, rec.Body.Len())
	}

	// 2. Broken reader returns 400.
	brokenReq := httptest.NewRequest(http.MethodPost, "/strict", io.NopCloser(&failAfterReader{data: []byte(`{"name":"a`)}))
	brokenReq.ContentLength = 10
	brokenRec := httptest.NewRecorder()
	app.ServeHTTP(brokenRec, brokenReq)
	if brokenRec.Code != http.StatusBadRequest {
		t.Fatalf("broken body status=%d, want 400", brokenRec.Code)
	}

	// 3. Unknown ContentLength (-1).
	unknownReq := httptest.NewRequest(http.MethodPost, "/strict", strings.NewReader(`{"name":"ok"}`))
	unknownReq.ContentLength = -1
	unknownRec := httptest.NewRecorder()
	app.ServeHTTP(unknownRec, unknownReq)
	if unknownRec.Code != http.StatusCreated {
		t.Fatalf("unknown length status=%d body=%s", unknownRec.Code, unknownRec.Body.String())
	}
}

func TestResponseHeadersAndRequestBelongToCaller(t *testing.T) {
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())
	app.Router().GET("/items/:id", func(c *forest.Ctx) error {
		switch c.Param("id") {
		case "html":
			return c.HTML(200, "item")
		case "text":
			return c.Text(200, "item")
		default:
			return c.OK(struct{}{})
		}
	})
	for _, id := range []string{"json", "text", "html"} {
		call := func() http.Header {
			r := httptest.NewRequest(http.MethodGet, "/items/"+id, nil)
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			if got := r.PathValue("id"); got != id {
				t.Fatalf("outer middleware received path value %q, want %q", got, id)
			}
			return w.Header()
		}
		first := call()
		want := first.Get("Content-Type")
		if want == "" {
			t.Fatal("missing Content-Type")
		}
		first["Content-Type"][0] = "changed"
		if got := call().Get("Content-Type"); got != want {
			t.Fatalf("Content-Type shared between responses: got %q, want %q", got, want)
		}
	}
}
