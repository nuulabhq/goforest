package forest_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nuulabhq/goforest"
)

// Keep the HTTP objects outside the measured section. Clearing the request
// also clears PathValue storage, as it would for a new incoming request.
type benchmarkResponse struct {
	header http.Header
	status int
	size   int
}

func (w *benchmarkResponse) Header() http.Header    { return w.header }
func (w *benchmarkResponse) WriteHeader(status int) { w.status = status }
func (w *benchmarkResponse) Write(data []byte) (int, error) {
	w.size += len(data)
	return len(data), nil
}

func BenchmarkHTTPDispatch(b *testing.B) {
	type order struct {
		SKU      string `json:"sku"`
		Quantity int    `json:"quantity"`
	}
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(b.Context())
	r := app.Router()
	r.GET("/health", func(c *forest.Ctx) error { return c.NoContent() })
	r.GET("/hello", func(c *forest.Ctx) error {
		return c.OK(struct {
			Message string `json:"message"`
		}{"Hello, Forest!"})
	})
	r.GET("/orders/:id", func(c *forest.Ctx) error {
		return c.OK(struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}{c.Param("id"), "ready"})
	})
	r.GET("/teams/:team/files/*path", func(c *forest.Ctx) error { return c.OK(c.Param("path")) })
	r.POST("/orders", func(c *forest.Ctx) error {
		var in order
		if err := c.BindJSON(&in); err != nil {
			return err
		}
		if in.SKU == "" || in.Quantity < 1 || in.Quantity > 1000 {
			return forest.BadRequest("invalid order")
		}
		return c.Created(struct {
			order
			Total int `json:"total"`
		}{in, in.Quantity * 25})
	})
	if err := app.Init(b.Context()); err != nil {
		b.Fatal(err)
	}
	for _, tt := range []struct {
		name, method, path string
		status             int
	}{
		{"NoContent", "GET", "/health", 204},
		{"StaticJSON", "GET", "/hello", 200},
		{"ParamJSON", "GET", "/orders/42", 200},
		{"WildcardJSON", "GET", "/teams/42/files/logs/2026/12/26/debug.log", 200},
		{"PostJSON", "POST", "/orders", 201},
	} {
		b.Run(tt.name, func(b *testing.B) {
			data := []byte(`{"sku":"cedar","quantity":3}`)
			var reader bytes.Reader
			base := httptest.NewRequest(tt.method, tt.path, nil)
			if tt.method == "POST" {
				reader.Reset(data)
				base = httptest.NewRequest(tt.method, tt.path, &reader)
				base.Header.Set("Content-Type", "application/json")
			}
			req := new(http.Request)
			w := &benchmarkResponse{header: make(http.Header)}
			b.ReportAllocs()
			for b.Loop() {
				*req = *base
				if tt.method == "POST" {
					reader.Reset(data)
				}
				clear(w.header)
				w.status, w.size = 0, 0
				app.ServeHTTP(w, req)
				if w.status != tt.status || (tt.status != 204 && w.size == 0) {
					b.Fatalf("unexpected response: %d, %d bytes", w.status, w.size)
				}
			}
		})
	}
}
