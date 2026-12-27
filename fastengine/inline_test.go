package fastengine_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/fastengine"
)

func serveApp(t *testing.T, e fastengine.Engine, routes func(*forest.Router)) (forest.HTTPServer, string) {
	t.Helper()
	app := forest.New(nil, forest.WithHealthCheck(false))
	routes(app.Router())
	if err := app.Bootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close(nil) })
	server, base := start(t, e, app)
	return server, strings.TrimPrefix(base, "http://")
}

type client struct {
	net.Conn
	r *bufio.Reader
}

func dial(t *testing.T, addr string) *client {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	return &client{conn, bufio.NewReader(conn)}
}

func (c *client) get(t *testing.T, path string) (int, string, bool) {
	t.Helper()
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: a\r\n\r\n", path)
	return c.read(t)
}

func (c *client) read(t *testing.T) (int, string, bool) {
	t.Helper()
	res, err := http.ReadResponse(c.r, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(body), res.Close
}

func (c *client) expectClosed(t *testing.T) {
	t.Helper()
	if n, err := c.r.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatal("connection still open")
	} else if e := net.Error(nil); errors.As(err, &e) && e.Timeout() {
		t.Fatal("connection still open after 10s")
	}
}

func TestRetainedRequest(t *testing.T) {
	var kept []*forest.Ctx
	_, addr := serveApp(t, fastengine.Engine{}, func(r *forest.Router) {
		r.POST("/keep/:id", func(c *forest.Ctx) error {
			kept = append(kept, c)
			return c.Text(200, "ok "+c.Param("id"))
		})
	})
	c := dial(t, addr)
	send := func(i int) {
		fmt.Fprintf(c, "POST /keep/%d?q=%[1]d HTTP/1.1\r\nHost: h%[1]d\r\nX-N: %[1]d\r\nContent-Type: a/b\r\nContent-Length: 1\r\n\r\n%[1]d", i)
		if status, body, _ := c.read(t); status != 200 || body != fmt.Sprintf("ok %d", i) {
			t.Fatalf("reply %d %q", status, body)
		}
	}
	for i := range 5 {
		send(i)
		// A late write must fail, and must not reach a later response.
		if err := kept[i].Text(500, "late"); !errors.Is(err, http.ErrHandlerTimeout) {
			t.Errorf("late write: %v", err)
		}
		kept[i].SetHeader("X-Late", "1")
	}
	for i, k := range kept {
		want := fmt.Sprint(i)
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() { k.Request() })
		}
		wg.Wait()
		body, err := io.ReadAll(k.Request().Body)
		if err != nil || string(body) != want || k.Param("id") != want || k.Query("q") != want || k.Header("x-n") != want ||
			k.Request().Host != "h"+want || k.Request().Header.Get("X-N") != want || k.Request().PathValue("id") != want {
			t.Errorf("request %d changed: %q %+v", i, body, k.Request())
		}
		if !errors.Is(k.Context().Err(), context.Canceled) {
			t.Error("context is still live")
		}
		select {
		case <-k.Context().Done():
		case <-time.After(time.Second):
			t.Error("a late Done channel stays open")
		}
	}
}

func TestInlineContext(t *testing.T) {
	type key struct{}
	done := make(chan string, 4)
	_, addr := serveApp(t, fastengine.Engine{}, func(r *forest.Router) {
		r.GET("/", func(c *forest.Ctx) error {
			ctx := c.Context()
			if ctx.Err() != nil || context.Cause(ctx) != nil || ctx.Value(key{}) != nil {
				return errors.New("unexpected context state")
			}
			if a, ok := ctx.Value(http.LocalAddrContextKey).(net.Addr); !ok || a.String() != addrOf(c) {
				return fmt.Errorf("local address %v", ctx.Value(http.LocalAddrContextKey))
			}
			child, cancel := context.WithCancel(context.WithValue(ctx, key{}, 1))
			context.AfterFunc(child, func() { done <- "child" })
			context.AfterFunc(ctx, func() { done <- "request" })
			detached := context.WithoutCancel(ctx)
			context.AfterFunc(ctx, func() {
				if detached.Err() == nil {
					done <- "detached"
				}
			})
			_ = cancel
			return c.NoContent()
		})
	})
	if status, body, _ := dial(t, addr).get(t, "/?addr="+addr); status != 204 {
		t.Fatal(status, body)
	}
	for range 3 {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("cancellation did not reach every context")
		}
	}
}

func addrOf(c *forest.Ctx) string { return c.Query("addr") }

func TestInlineFailures(t *testing.T) {
	e := fastengine.Engine{HandlerTimeout: 50 * time.Millisecond, MaxResponseBodySize: 100}
	_, addr := serveApp(t, e, func(r *forest.Router) {
		r.GET("/ok", func(c *forest.Ctx) error { return c.JSON(200, "ok") })
		r.GET("/slow", func(c *forest.Ctx) error {
			<-c.Context().Done()
			return c.JSON(200, "private")
		})
		r.GET("/own", func(c *forest.Ctx) error {
			ctx, cancel := context.WithTimeout(c.Context(), time.Nanosecond)
			defer cancel()
			c.WithContext(ctx)
			<-ctx.Done()
			return c.JSON(200, "partial")
		})
		r.GET("/large", func(c *forest.Ctx) error { return c.JSON(200, strings.Repeat("x", 200)) })
		r.GET("/grows", func(w http.ResponseWriter, _ *http.Request) {
			for range 20 {
				io.WriteString(w, "private data")
			}
		})
		r.GET("/abort", func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, "private")
			panic(http.ErrAbortHandler)
		})
	})
	for _, test := range []struct {
		path   string
		status int
		body   string
		closed bool
	}{
		{"/slow", 504, "Gateway Timeout", true}, {"/own", 200, "\"partial\"\n", false},
		{"/large", 500, "Internal Server Error", true}, {"/grows", 500, "Internal Server Error", true},
	} {
		c := dial(t, addr)
		// The earlier reply in the same batch must survive the failure.
		io.WriteString(c, "GET /ok HTTP/1.1\r\nHost: a\r\n\r\n")
		status, body, closed := c.get(t, test.path)
		if status != 200 || body != "\"ok\"\n" || closed {
			t.Fatal(status, body, closed)
		}
		if status, body, closed = c.read(t); status != test.status || body != test.body || closed != test.closed {
			t.Errorf("%s: got %d %q, closed %t", test.path, status, body, closed)
		}
		if test.closed {
			c.expectClosed(t)
		} else if status, _, _ := c.get(t, "/ok"); status != 200 {
			t.Error(status)
		}
	}
	c := dial(t, addr)
	if status, body, _ := c.get(t, "/abort"); status != 500 || strings.Contains(body, "private") {
		t.Errorf("abort: %d %q", status, body)
	}
}

func TestSlowClients(t *testing.T) {
	e := fastengine.Engine{IdleTimeout: 300 * time.Millisecond}
	_, addr := serveApp(t, e, func(r *forest.Router) {
		r.POST("/", func(c *forest.Ctx) error { return c.JSON(200, "ok") })
	})
	const message = "POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 2\r\n\r\n{}"
	exchange := func(c *client) {
		t.Helper()
		io.WriteString(c, message)
		if status, _, _ := c.read(t); status != 200 {
			t.Fatal(status)
		}
	}
	idle := dial(t, addr)
	exchange(idle)
	began := time.Now()
	idle.expectClosed(t)
	if wait := time.Since(began); wait < 200*time.Millisecond || wait > 2*time.Second {
		t.Errorf("idle connection closed after %v", wait)
	}
	// Bytes must not extend the read timeout (one second in these tests).
	drip := dial(t, addr)
	exchange(drip)
	began = time.Now()
	go func() {
		for i := range len(message) - 1 {
			if _, err := io.WriteString(drip, message[i:i+1]); err != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
	io.Copy(io.Discard, drip.r)
	if wait := time.Since(began); wait < 500*time.Millisecond || wait > 3500*time.Millisecond {
		t.Errorf("dripping connection closed after %v", wait)
	}
}

func TestInlineShutdown(t *testing.T) {
	entered, resume := make(chan struct{}), make(chan struct{})
	server, addr := serveApp(t, fastengine.Engine{}, func(r *forest.Router) {
		r.GET("/", func(c *forest.Ctx) error { return c.JSON(200, "ok") })
		r.GET("/slow", func(c *forest.Ctx) error {
			close(entered)
			<-resume
			return c.JSON(200, "finished")
		})
	})
	idle, busy := dial(t, addr), dial(t, addr)
	idle.get(t, "/")
	busy.get(t, "/")
	io.WriteString(busy, "GET /slow HTTP/1.1\r\nHost: a\r\n\r\n")
	<-entered
	done := make(chan error, 1)
	go func() { done <- server.Shutdown(t.Context()) }()
	began := time.Now()
	idle.expectClosed(t)
	if wait := time.Since(began); wait > time.Second {
		t.Errorf("idle connection closed after %v", wait)
	}
	select {
	case err := <-done:
		t.Fatal("shutdown abandoned a request", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(resume)
	if status, body, closed := busy.read(t); status != 200 || body != "\"finished\"\n" || !closed {
		t.Errorf("drained reply %d %q, closed %t", status, body, closed)
	}
	busy.expectClosed(t)
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(2 * time.Second):
		t.Error("shutdown did not finish")
	}
}

func TestInlineUploads(t *testing.T) {
	_, addr := serveApp(t, fastengine.Engine{MaxRequestBodySize: 100_000}, func(r *forest.Router) {
		r.POST("/size", func(c *forest.Ctx) error {
			body, err := io.ReadAll(c.Request().Body)
			if err != nil {
				return err
			}
			return c.JSON(200, len(body))
		})
	})
	c := dial(t, addr)
	// Sizes around the read buffer move between the two ways of serving.
	for _, n := range []int{1, 16_000, 16_300, 16_384, 16_385, 50_000, 3, 100_000, 0, 2} {
		fmt.Fprintf(c, "POST /size HTTP/1.1\r\nHost: a\r\nContent-Length: %d\r\n\r\n%s", n, strings.Repeat("a", n))
		if status, body, _ := c.read(t); status != 200 || body != fmt.Sprintf("%d\n", n) {
			t.Fatalf("%d bytes: %d %q", n, status, body)
		}
	}
	fmt.Fprintf(c, "POST /size HTTP/1.1\r\nHost: a\r\nContent-Length: 100001\r\n\r\n")
	if status, _, closed := c.read(t); status != 413 || !closed {
		t.Fatal(status, closed)
	}
}

// Response state belongs to the connection, so a second request must not see
// headers of the first, and a retained writer must not reach the second.
func TestResponseStateIsNotShared(t *testing.T) {
	var kept http.ResponseWriter
	_, addr := serveApp(t, fastengine.Engine{}, func(r *forest.Router) {
		r.GET("/first", func(c *forest.Ctx) error {
			kept = c.Response()
			c.SetHeader("X-Secret", "one")
			c.AddHeader("X-Secret", "two")
			return c.Text(http.StatusAccepted, "first")
		})
		r.GET("/map", func(c *forest.Ctx) error {
			c.SetHeader("X-Secret", "three")
			c.Response().Header().Set("X-Map", "four")
			return c.Text(http.StatusOK, "map")
		})
		r.GET("/second", func(c *forest.Ctx) error {
			kept.Header().Set("X-Late", "five")
			kept.WriteHeader(http.StatusTeapot)
			if _, err := kept.Write([]byte("late")); err == nil {
				t.Error("a finished response accepted a write")
			}
			return c.Text(http.StatusOK, "second")
		})
	})
	c := dial(t, addr)
	for _, tc := range []struct {
		path, body, headers string
		status              int
	}{
		{"/first", "first", "[one two] [] []", 202},
		{"/second", "second", "[] [] []", 200},
		{"/map", "map", "[three] [four] []", 200},
		{"/second", "second", "[] [] []", 200},
	} {
		fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: a\r\n\r\n", tc.path)
		res, err := http.ReadResponse(c.r, nil)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		headers := fmt.Sprint(res.Header["X-Secret"], res.Header["X-Map"], res.Header["X-Late"])
		if res.StatusCode != tc.status || string(body) != tc.body || headers != tc.headers {
			t.Fatalf("%s: %d %q %s", tc.path, res.StatusCode, body, headers)
		}
	}
}
