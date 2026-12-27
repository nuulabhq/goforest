package fastengine_test

import (
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/fastengine"
)

// A body that arrives after its headers must never be read as a request, even
// when fasthttp already holds those headers behind an unusual request.
func TestPipelinedBodyIsNotARequest(t *testing.T) {
	hits := make(chan string, 8)
	_, addr := serveApp(t, fastengine.Engine{}, func(r *forest.Router) {
		r.GET("/a/:id", func(c *forest.Ctx) error { return c.Text(200, "first") })
		r.GET("/smuggled", func(c *forest.Ctx) error { hits <- "smuggled"; return c.Text(200, "smuggled") })
		r.POST("/upload", func(c *forest.Ctx) error {
			body, err := io.ReadAll(c.Request().Body)
			if err != nil {
				return err
			}
			return c.Text(200, string(body))
		})
		r.GET("/last", func(c *forest.Ctx) error { return c.Text(200, "last") })
	})
	const inner = "GET /smuggled HTTP/1.1\r\nHost: a\r\n\r\n"
	for _, early := range []int{0, 1, len(inner) - 1} {
		c := dial(t, addr)
		// The escaped path is unusual, so fasthttp reads both messages.
		fmt.Fprintf(c, "GET /a/%%2B HTTP/1.1\r\nHost: a\r\n\r\nPOST /upload HTTP/1.1\r\nHost: a\r\nContent-Length: %d\r\n\r\n%s", len(inner), inner[:early])
		time.Sleep(50 * time.Millisecond) // let the server wait for the body
		io.WriteString(c, inner[early:])
		if status, body, _ := c.read(t); status != 200 || body != "first" {
			t.Fatalf("early %d: %d %q", early, status, body)
		}
		if status, body, _ := c.read(t); status != 200 || body != inner {
			t.Errorf("early %d: upload replied %d %q", early, status, body)
			continue
		}
		if status, body, _ := c.get(t, "/last"); status != 200 || body != "last" {
			t.Errorf("early %d: %d %q", early, status, body)
		}
	}
	select {
	case <-hits:
		t.Error("a request body reached another route")
	default:
	}
}

// A new connection that never sends a byte is told why it is closed.
func TestSilentConnectionTimesOut(t *testing.T) {
	app := forest.New(nil, forest.WithHealthCheck(false))
	conn := silentConn(t, app, 100*time.Millisecond)
	reply, err := io.ReadAll(conn)
	if err != nil || !strings.HasPrefix(string(reply), "HTTP/1.1 408 ") || !strings.Contains(string(reply), "Connection: close\r\n") {
		t.Fatalf("%v %q", err, reply)
	}
}

func silentConn(t *testing.T, app *forest.App, timeout time.Duration) net.Conn {
	t.Helper()
	t.Cleanup(func() { app.Close(nil) })
	if err := app.Bootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}
	s, err := fastengine.New().NewServer(forest.HTTPServerConfig{Handler: app, ReadHeaderTimeout: timeout})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	t.Cleanup(func() { s.Shutdown(t.Context()) })
	return dial(t, ln.Addr().String())
}

// Messages keep their bytes and order wherever they fall in the read buffers,
// and the header limit stays at ReadBufferSize.
func TestReadBufferSizes(t *testing.T) {
	for _, size := range []int{1 << 10, 4 << 10, 0} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			_, addr := serveApp(t, fastengine.Engine{ReadBufferSize: size}, func(r *forest.Router) {
				r.POST("/echo/:id", func(c *forest.Ctx) error {
					body, err := io.ReadAll(c.Request().Body)
					if err != nil {
						return err
					}
					return c.Text(200, c.Param("id")+string(body))
				})
			})
			limit := size
			if limit == 0 {
				limit = 16 << 10
			}
			var want []string
			var all strings.Builder
			for i, n := range []int{0, 1, 900, 1000, 4000, 4050, 4096, 5000, 16200, 16300, 16384, 40000, 3} {
				body := strings.Repeat(string(rune('a'+i)), n)
				id := fmt.Sprint(i)
				if i%5 == 4 {
					id = "%2B" // fasthttp answers this one
				}
				fmt.Fprintf(&all, "POST /echo/%s HTTP/1.1\r\nHost: a\r\nContent-Length: %d\r\n\r\n%s", id, n, body)
				want = append(want, strings.Replace(id, "%2B", "+", 1)+body)
			}
			for _, step := range []int{777, 4096, 1 << 20} {
				c := dial(t, addr)
				go func() {
					for b := all.String(); b != ""; {
						n := min(step, len(b))
						if _, err := io.WriteString(c, b[:n]); err != nil {
							return
						}
						b = b[n:]
					}
				}()
				for i, w := range want {
					if status, body, _ := c.read(t); status != 200 || body != w {
						t.Fatalf("step %d, message %d: %d, %d bytes", step, i, status, len(body))
					}
				}
			}
			c := dial(t, addr)
			fmt.Fprintf(c, "POST /echo/1 HTTP/1.1\r\nHost: a\r\nX: %s\r\nContent-Length: 0\r\n\r\n", strings.Repeat("x", limit-200))
			if status, _, _ := c.read(t); status != 200 {
				t.Errorf("headers under the limit: %d", status)
			}
			c = dial(t, addr)
			go fmt.Fprintf(c, "POST /echo/1 HTTP/1.1\r\nHost: a\r\nX: %s\r\n\r\n", strings.Repeat("x", limit))
			if status, _, closed := c.read(t); status != 431 || !closed {
				t.Errorf("headers over the limit: %d", status)
			}
		})
	}
}

// Go's heap target is a multiple of live memory, so each byte that an open
// connection holds costs several.
func TestConnectionMemory(t *testing.T) {
	_, addr := serveApp(t, fastengine.Engine{}, func(r *forest.Router) {
		r.GET("/", func(c *forest.Ctx) error { return c.Text(200, "ok") })
	})
	heap := func() uint64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.GC() // empties the pools
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	const count = 96
	before := heap()
	clients := make([]net.Conn, count)
	for i := range clients {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		clients[i] = conn
		io.WriteString(conn, "GET / HTTP/1.1\r\nHost: a\r\n\r\n")
		if n, err := conn.Read(make([]byte, 512)); n == 0 || err != nil {
			t.Fatal(err)
		}
	}
	each := (int64(heap()) - int64(before)) / count
	t.Logf("%d bytes of heap per idle connection, client side included", each)
	limit := int64(4 << 10)
	if runtime.GOOS == "windows" {
		limit = 14 << 10 // the connection keeps a read buffer there
	}
	if each > limit {
		t.Error("an idle connection holds too much memory")
	}
	runtime.KeepAlive(clients)
}
