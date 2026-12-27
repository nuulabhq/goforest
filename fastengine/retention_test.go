package fastengine_test

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
	"weak"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/fastengine"
)

func heapAfterGC() int64 {
	var m runtime.MemStats
	runtime.GC()
	runtime.GC() // empties the pools
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// An idle connection must not keep its last request or response reachable.
func TestIdleConnectionDropsRequest(t *testing.T) {
	var target weak.Pointer[byte]
	_, addr := serveApp(t, fastengine.Engine{}, func(r *forest.Router) {
		r.GET("/:id", func(c *forest.Ctx) error {
			value := c.Header("X-Value")
			target = weak.Make(unsafe.StringData(value))
			c.SetHeader("X-Value", value)
			return c.Text(200, "ok")
		})
	})
	c := dial(t, addr)
	fmt.Fprintf(c, "GET /1 HTTP/1.1\r\nHost: a\r\nX-Value: %s\r\n\r\n", strings.Repeat("v", 512))
	if status, body, _ := c.read(t); status != 200 || body != "ok" {
		t.Fatal(status, body)
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if runtime.GC(); target.Value() == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("an idle connection still refers to its last request")
		}
	}
	if status, _, _ := c.get(t, "/2"); status != 200 {
		t.Fatal(status)
	}
}

// A handler which waits on something else holds its own copy of the request,
// not a read buffer as well. The copy must survive reuse of that buffer.
func TestWaitingHandlers(t *testing.T) {
	const count = 64
	entered, resume := make(chan struct{}, count), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	_, addr := serveApp(t, fastengine.Engine{}, func(r *forest.Router) {
		r.POST("/wait/:id", func(c *forest.Ctx) error {
			entered <- struct{}{}
			<-resume
			body, err := io.ReadAll(c.Request().Body)
			if err != nil {
				return err
			}
			return c.Text(200, c.Param("id")+c.Header("X-Id")+string(body))
		})
		r.POST("/fast", func(c *forest.Ctx) error { return c.Text(200, "fast") })
	})
	before := heapAfterGC()
	clients := make([]*client, count)
	for i := range clients {
		clients[i] = dial(t, addr)
	}
	for i, c := range clients {
		fmt.Fprintf(c, "POST /wait/%d HTTP/1.1\r\nHost: a\r\nX-Id: h%[1]d\r\nContent-Length: 3\r\n\r\n%03[1]d", i)
	}
	for range clients {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("handler did not start")
		}
	}
	each := (heapAfterGC() - before) / count
	t.Logf("%d bytes of heap per waiting handler, client side included", each)
	if each > 9<<10 { // the client has a buffer of 4 KiB
		t.Error("a waiting handler holds too much memory")
	}
	other := dial(t, addr) // overwrites the buffers the waiting requests came in
	for range 200 {
		io.WriteString(other, "POST /fast HTTP/1.1\r\nHost: b\r\nContent-Length: 900\r\n\r\n"+strings.Repeat("z", 900))
		if status, _, _ := other.read(t); status != 200 {
			t.Fatal(status)
		}
	}
	release()
	for i, c := range clients {
		want := fmt.Sprintf("%dh%[1]d%03[1]d", i)
		if status, body, _ := c.read(t); status != 200 || body != want {
			t.Fatalf("got %d %q, want %q", status, body, want)
		}
	}
}

// Connections share buffers, so their messages must never mix.
func TestSharedBuffersStaySeparate(t *testing.T) {
	_, addr := serveApp(t, fastengine.Engine{}, func(r *forest.Router) {
		r.POST("/echo/:id", func(c *forest.Ctx) error {
			body, err := io.ReadAll(c.Request().Body)
			if err != nil {
				return err
			}
			c.SetHeader("X-Id", c.Header("X-Id"))
			if len(body)%2 == 0 {
				_, err = c.Response().Write(body) // collected before it is framed
				return err
			}
			return c.Text(200, string(body))
		})
	})
	var wg sync.WaitGroup
	for i := range 24 {
		c := dial(t, addr)
		wg.Go(func() {
			for j := range 60 {
				id := fmt.Sprintf("%d-%d", i, j)
				body := strings.Repeat(id+" ", 1+i*j%700)
				message := fmt.Sprintf("POST /echo/1 HTTP/1.1\r\nHost: a\r\nX-Id: %s\r\nContent-Length: %d\r\n\r\n%s", id, len(body), body)
				cut := j * 7 % len(message)
				io.WriteString(c, message[:cut])
				if j%8 == 0 {
					time.Sleep(time.Millisecond) // split the message
				}
				io.WriteString(c, message[cut:])
				res, err := http.ReadResponse(c.r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				got, err := io.ReadAll(res.Body)
				if err != nil || res.StatusCode != 200 || res.Header.Get("X-Id") != id || string(got) != body {
					t.Errorf("%s: %v, status %d, id %q, %d bytes", id, err, res.StatusCode, res.Header.Get("X-Id"), len(got))
					return
				}
			}
		})
	}
	wg.Wait()
}

type countingListener struct {
	net.Listener
	read *atomic.Int64
}

func (l countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return countingConn{c.(*net.TCPConn), l.read}, nil
}

// countingConn exposes SyscallConn of the socket, but must see every byte.
type countingConn struct {
	*net.TCPConn
	read *atomic.Int64
}

func (c countingConn) Read(p []byte) (int, error) {
	n, err := c.TCPConn.Read(p)
	c.read.Add(int64(n))
	return n, err
}

// shortDir stays under the length limit of a socket path.
func shortDir(t *testing.T) string {
	dir, err := os.MkdirTemp("", "fe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestOtherConnectionTypes(t *testing.T) {
	const message = "GET / HTTP/1.1\r\nHost: a\r\n\r\n"
	var read atomic.Int64
	for _, network := range []string{"wrapped", "unix"} {
		t.Run(network, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if network == "unix" {
				ln, err = net.Listen("unix", filepath.Join(shortDir(t), "s"))
			}
			if err != nil {
				t.Skip(err)
			}
			serving := ln
			if network == "wrapped" {
				serving = countingListener{ln, &read}
			}
			app := forest.New(nil, forest.WithHealthCheck(false))
			defer app.Close(nil)
			app.Router().GET("/", func(c *forest.Ctx) error { return c.Text(200, "ok") })
			if err := app.Bootstrap(t.Context()); err != nil {
				t.Fatal(err)
			}
			s, err := fastengine.New().NewServer(forest.HTTPServerConfig{Handler: app, ReadHeaderTimeout: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- s.Serve(serving) }()
			conn, err := net.Dial(ln.Addr().Network(), ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			reply := make([]byte, 512)
			for range 3 {
				io.WriteString(conn, message)
				if n, err := conn.Read(reply); err != nil || !strings.HasPrefix(string(reply[:n]), "HTTP/1.1 200") {
					t.Fatal(string(reply[:n]), err)
				}
			}
			if got := read.Load(); network == "wrapped" && got != int64(3*len(message)) {
				t.Errorf("the wrapper saw %d bytes", got)
			}
			if err := s.Shutdown(t.Context()); err != nil {
				t.Error(err)
			}
			<-done
		})
	}
}
