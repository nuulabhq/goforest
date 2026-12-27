package fastengine

import (
	"context"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
)

// replayConn is an in-memory peer which sends the same bytes n times. Each
// read returns at most one message, like a client which waits for its reply.
type replayConn struct {
	net.Conn
	message []byte
	left    int
	wrote   int
}

var replayAddr = &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 4321}

func (c *replayConn) Read(p []byte) (int, error) {
	if c.left == 0 {
		return 0, io.EOF
	}
	c.left--
	return copy(p, c.message), nil
}
func (c *replayConn) Write(p []byte) (int, error)      { c.wrote += len(p); return len(p), nil }
func (c *replayConn) Close() error                     { return nil }
func (c *replayConn) RemoteAddr() net.Addr             { return replayAddr }
func (c *replayConn) SetReadDeadline(time.Time) error  { return nil }
func (c *replayConn) SetWriteDeadline(time.Time) error { return nil }

// activeApp has the shapes of an ordinary JSON API.
func activeApp(tb testing.TB, e Engine) *server {
	type order struct {
		ID    string `json:"id"`
		Total int    `json:"total"`
	}
	app := forest.New(nil, forest.WithHealthCheck(false))
	tb.Cleanup(func() { app.Close(nil) })
	r := app.Router()
	r.GET("/orders/:id", func(c *forest.Ctx) error { return c.OK(order{c.Param("id"), 7}) })
	r.POST("/orders", func(c *forest.Ctx) error {
		var v order
		if err := c.BindJSON(&v); err != nil {
			return err
		}
		return c.Created(v)
	})
	r.GET("/items", func(c *forest.Ctx) error {
		items := make([]order, 100)
		return c.OK(items)
	})
	pass := func(next forest.HandlerFunc) forest.HandlerFunc {
		return func(c *forest.Ctx) error {
			c.SetHeader("X-Trace", "1")
			return next(c)
		}
	}
	r.GET("/wrapped/:id", func(c *forest.Ctx) error { return c.OK(order{c.Param("id"), 7}) }).Use(pass, pass, pass)
	if err := app.Bootstrap(tb.Context()); err != nil {
		tb.Fatal(err)
	}
	managed, err := e.NewServer(forest.HTTPServerConfig{Handler: app})
	if err != nil {
		tb.Fatal(err)
	}
	return managed.(*server)
}

const activeHeaders = "Host: 127.0.0.1:8080\r\nUser-Agent: bench/1.0\r\nAccept: */*\r\n"

func activeMessage(method, target, body string) []byte {
	head := method + " " + target + " HTTP/1.1\r\n" + activeHeaders
	if body != "" {
		head += fmt.Sprintf("Content-Type: application/json\r\nContent-Length: %d\r\n", len(body))
	}
	return []byte(head + "\r\n" + body)
}

// BenchmarkConnection measures everything between the socket's system calls.
func BenchmarkConnection(b *testing.B) {
	for _, test := range []struct {
		name    string
		message []byte
	}{
		{"JSON", activeMessage("GET", "/orders/42", "")},
		{"Middleware", activeMessage("GET", "/wrapped/42", "")},
		{"POST", activeMessage("POST", "/orders", `{"id":"42","total":7}`)},
		{"Catalog", activeMessage("GET", "/items", "")},
		{"Browser", []byte(strings.Replace(string(activeMessage("GET", "/orders/42", "")), "Accept: */*",
			"Accept: "+strings.Repeat("text/html,", 60), 1))},
	} {
		b.Run(test.name, func(b *testing.B) {
			s := activeApp(b, Engine{})
			peer := &replayConn{message: test.message, left: b.N}
			c := s.track(peer).(*conn)
			b.ReportAllocs()
			b.ResetTimer()
			if err := c.serve(); err != io.EOF || peer.left != 0 {
				b.Fatal(err, peer.left)
			}
		})
	}
}

// BenchmarkRequestContext covers handlers which wait on something that watches
// their context, as database and HTTP clients do.
func BenchmarkRequestContext(b *testing.B) {
	for _, test := range []struct {
		name   string
		engine Engine
		target string
	}{
		{"Unused", Engine{}, "/plain"},
		{"Done", Engine{}, "/done"},
		{"Child", Engine{}, "/child"},
		{"HandlerTimeout", Engine{HandlerTimeout: time.Minute}, "/done"},
	} {
		b.Run(test.name, func(b *testing.B) {
			app := forest.New(nil, forest.WithHealthCheck(false))
			defer app.Close(nil)
			r := app.Router()
			r.GET("/plain", func(c *forest.Ctx) error { return c.Text(200, "ok") })
			r.GET("/done", func(c *forest.Ctx) error {
				if c.Context().Done() == nil {
					return io.ErrUnexpectedEOF
				}
				return c.Text(200, "ok")
			})
			r.GET("/child", func(c *forest.Ctx) error {
				ctx, cancel := context.WithCancel(c.Context())
				defer cancel()
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return c.Text(200, "ok")
			})
			if err := app.Bootstrap(b.Context()); err != nil {
				b.Fatal(err)
			}
			managed, err := test.engine.NewServer(forest.HTTPServerConfig{Handler: app})
			if err != nil {
				b.Fatal(err)
			}
			s := managed.(*server)
			message := activeMessage("GET", test.target, "")
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for more := true; more; {
					n := 0
					for n < 1000 && more {
						if more = pb.Next(); more {
							n++
						}
					}
					if err := s.track(&replayConn{message: message, left: n}).(*conn).serve(); err != io.EOF {
						b.Error(err)
						return
					}
				}
			})
		})
	}
}

// A handler can wait while other requests keep recycling response buffers. It
// needs one only once it responds.
func TestWaitingHandlerHoldsNoResponseBuffer(t *testing.T) {
	const count, size = 32, 60 << 10
	entered, resume := make(chan struct{}, count), make(chan struct{})
	var wait atomic.Bool
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(nil)
	page := strings.Repeat("x", size)
	app.Router().GET("/", func(c *forest.Ctx) error {
		entered <- struct{}{}
		if <-resume; !wait.Load() {
			return c.Text(200, page)
		}
		return c.Text(200, "ok")
	})
	if err := app.Bootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}
	managed, err := New().NewServer(forest.HTTPServerConfig{Handler: app})
	if err != nil {
		t.Fatal(err)
	}
	s := managed.(*server)
	round := func() (each uint64) {
		var wg sync.WaitGroup
		for range count {
			wg.Go(func() {
				if err := s.track(&replayConn{message: activeMessage("GET", "/", ""), left: 1}).(*conn).serve(); err != io.EOF {
					t.Error(err)
				}
			})
		}
		for range count {
			<-entered
		}
		if wait.Load() {
			runtime.GC()
			runtime.GC() // drops what only the pools hold
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			each = m.HeapAlloc
		}
		for range count {
			resume <- struct{}{}
		}
		wg.Wait()
		return each
	}
	wait.Store(true)
	cold := round()
	wait.Store(false)
	round() // fills the pools with large buffers
	wait.Store(true)
	warm := round()
	t.Logf("%d KiB after large responses, %d KiB before", warm>>10, cold>>10)
	if warm > cold+count*size/4 {
		t.Error("waiting handlers hold response buffers")
	}
}
