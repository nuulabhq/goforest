package fastengine

import (
	"bufio"
	"net"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/valyala/fasthttp"
)

// BenchmarkDispatch measures the HTTP bridge and handler without sockets.
// The caller's request is reset because the engine takes ownership of uploads.
func BenchmarkDispatch(b *testing.B) {
	type order struct {
		ID string `json:"id"`
	}
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(nil)
	app.Router().GET("/orders/:id", func(c *forest.Ctx) error { return c.OK(order{c.Param("id")}) })
	app.Router().POST("/orders", func(c *forest.Ctx) error {
		var v order
		if err := c.BindJSON(&v); err != nil {
			return err
		}
		return c.Created(v)
	})
	if err := app.Bootstrap(b.Context()); err != nil {
		b.Fatal(err)
	}
	managed, err := New().NewServer(forest.HTTPServerConfig{Handler: app})
	if err != nil {
		b.Fatal(err)
	}
	s := managed.(*server)
	defer s.Shutdown(b.Context())
	const body = `{"id":"42"}`
	for _, test := range []struct {
		method, head string
		status       int
	}{
		{"GET", "GET /orders/42 HTTP/1.1\r\nHost: localhost\r\nAccept: application/json\r\n\r\n", 200},
		{"POST", "POST /orders HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\nContent-Length: 11\r\n\r\n" + body, 201},
	} {
		b.Run(test.method, func(b *testing.B) {
			var fc fasthttp.RequestCtx
			var req fasthttp.Request
			if err := req.Read(bufio.NewReader(strings.NewReader(test.head))); err != nil {
				b.Fatal(err)
			}
			fc.Init(&req, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 4321}, nil)
			b.ReportAllocs()
			for b.Loop() {
				fc.Response.Reset()
				if test.method == "POST" {
					fc.Request.SetBodyString(body)
				}
				s.handle(&fc)
				if fc.Response.StatusCode() != test.status || len(fc.Response.Body()) == 0 {
					b.Fatal(fc.Response.StatusCode())
				}
			}
		})
	}
}
