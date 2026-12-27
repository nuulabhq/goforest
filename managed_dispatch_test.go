package forest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// Test the handler actually installed on the managed net/http listener. The
// public ServeHTTP entry point must also preserve path values for its caller.
func managedHandler(tb testing.TB, app *App) http.Handler {
	tb.Helper()
	s, err := app.newHTTPServer()
	if err != nil {
		tb.Fatal(err)
	}
	return s.(*http.Server).Handler
}

type dispatchWriter struct {
	header http.Header
	status int
}

func (w *dispatchWriter) Header() http.Header         { return w.header }
func (w *dispatchWriter) WriteHeader(status int)      { w.status = status }
func (w *dispatchWriter) Write(b []byte) (int, error) { return len(b), nil }

type bufferedDispatchWriter struct{ dispatchWriter }

func (*bufferedDispatchWriter) ForestBufferedResponse()                {}
func (*bufferedDispatchWriter) ForestHeader(string, string, bool) bool { return false }
func (w *bufferedDispatchWriter) ForestWrite(status int, _ string, _ []byte) (bool, error) {
	w.status = status
	return true, nil
}

func BenchmarkManagedDispatch(b *testing.B)  { benchmarkDispatch(b, false) }
func BenchmarkBufferedDispatch(b *testing.B) { benchmarkDispatch(b, true) }

func benchmarkDispatch(b *testing.B, buffered bool) {
	app := New(nil, WithHealthCheck(false))
	defer app.Close(b.Context())
	for _, path := range []string{"/greeting", "/items/:id", "/users/:user/item/:id", "/a/:user/b/:id/c/*path"} {
		app.Router().GET(path, func(c *Ctx) error {
			return c.OK(struct {
				User string
				ID   string
				Path string
			}{c.Param("user"), c.Param("id"), c.Param("path")})
		})
	}
	app.Router().GET("/raw/:id", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "1" {
			b.Fatal("wrong path")
		}
		w.WriteHeader(200)
	}))
	if err := app.Init(b.Context()); err != nil {
		b.Fatal(err)
	}
	handler := managedHandler(b, app)
	for _, path := range []string{"/greeting", "/items/1", "/users/alice/item/2", "/a/bob/b/3/c/hello/there", "/raw/1"} {
		b.Run(path[1:], func(b *testing.B) {
			b.ReportAllocs()
			if buffered {
				w := &bufferedDispatchWriter{dispatchWriter{header: make(http.Header)}}
				for b.Loop() {
					w.status = 0
					clear(w.header)
					app.ServeBuffered(w, &BufferedRequest{
						Method: "GET", Target: path, Host: "example.com", Context: b.Context(),
					})
					if w.status != 200 {
						b.Fatalf("bad status: %d", w.status)
					}
				}
				return
			}
			req := new(http.Request)
			base := httptest.NewRequest("GET", path, nil)
			w := &dispatchWriter{header: make(http.Header)}
			for b.Loop() {
				*req = *base
				w.status = 0
				clear(w.header)
				handler.ServeHTTP(w, req)
				if w.status != 200 {
					b.Fatalf("bad status: %d", w.status)
				}
			}
		})
	}
}

func TestManagedPathValues(t *testing.T) {
	type key struct{}
	app := New(nil, WithHealthCheck(false))
	defer app.Close(t.Context())
	var retained *Ctx
	app.Router().GET("/users/:user/item/{id}/*rest", func(c *Ctx) error {
		retained = c
		if c.Header("X-User") != "matched" || c.Method() != "GET" || c.Query("p") != "yes" || c.Context() == nil || c.Param("user") != "ana" || c.Param("id") != "42" || c.Param("rest") != "x/y" {
			t.Fatal("missing metadata before request access")
		}
		if c.req.Load() != nil {
			t.Fatal("metadata reads should not require path-value binding")
		}
		var wg sync.WaitGroup
		for range 12 {
			wg.Go(func() {
				r := c.Request()
				if r.PathValue("user") != "ana" || r.PathValue("id") != "42" || r.PathValue("rest") != "x/y" || c.Path() != "/users/ana/item/42/x/y" {
					t.Error("missing route values")
				}
			})
		}
		wg.Wait()
		c.WithContext(context.WithValue(c.Context(), key{}, true))
		if c.Context().Value(key{}) != true || c.Request().PathValue("id") != "42" {
			t.Fatal("lost context or path values")
		}
		c.Request().SetPathValue("id", "changed")
		c.Request().URL.Path = "/other"
		if c.Param("id") != "42" || c.Request().PathValue("id") != "changed" {
			t.Fatal("path values rebound")
		}
		return c.NoContent()
	})
	handler := managedHandler(t, app)
	r := httptest.NewRequest("GET", "/users/ana/item/42/x/y?p=yes", nil)
	r.Header.Set("X-User", "matched")
	r.SetPathValue("id", "spoofed")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != 204 || retained == nil || retained.Param("user") != "ana" {
		t.Fatal("managed request lost route values")
	}
}

func TestManagedPathValuesExposedBeforeHandler(t *testing.T) {
	var exposed *http.Request
	app := New(nil, WithHealthCheck(false), WithVersioning(VersioningConfig{
		Type: VersionCustom,
		Extractor: func(r *http.Request) string {
			exposed = r
			r.SetPathValue("tenant", "untrusted")
			return "1"
		},
	}))
	defer app.Close(t.Context())
	app.Router().GET("/teams/:tenant", func(c *Ctx) error {
		if exposed.PathValue("tenant") != "maple" || c.Param("tenant") != "maple" {
			t.Fatal("extractor's request did not receive the matched path values")
		}
		return c.NoContent()
	}).Version("1")
	w := httptest.NewRecorder()
	managedHandler(t, app).ServeHTTP(w, httptest.NewRequest("GET", "/teams/maple", nil))
	if w.Code != 204 {
		t.Fatalf("managed route status %d", w.Code)
	}
}

func TestManagedStandardHandler(t *testing.T) {
	type key struct{}
	app := New(nil, WithHealthCheck(false))
	defer app.Close(t.Context())
	app.Router().GET("/teams/:tenant/items/:id", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("tenant") != "maple" || r.PathValue("id") != "21" || r.Context().Value(key{}) != true {
			t.Fatal("standard handler lost the matched path or middleware context")
		}
		w.WriteHeader(204)
	})).Use(func(next HandlerFunc) HandlerFunc {
		return func(c *Ctx) error {
			c.WithContext(context.WithValue(c.Context(), key{}, true))
			return next(c)
		}
	})
	w := httptest.NewRecorder()
	managedHandler(t, app).ServeHTTP(w, httptest.NewRequest("GET", "/teams/maple/items/21", nil))
	if w.Code != 204 {
		t.Fatalf("managed handler status %d", w.Code)
	}
}
