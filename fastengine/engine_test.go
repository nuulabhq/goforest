package fastengine_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/fastengine"
)

func start(t *testing.T, e fastengine.Engine, handler http.Handler) (forest.HTTPServer, string) {
	t.Helper()
	server, err := e.NewServer(forest.HTTPServerConfig{
		Handler: handler, ReadHeaderTimeout: time.Second, Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				t.Error(err)
			}
		case <-ctx.Done():
			t.Error("Serve blocked after shutdown")
		}
	})
	return server, "http://" + ln.Addr().String()
}

func checkStatus(t *testing.T, req *http.Request, want int) string {
	t.Helper()
	client := &http.Client{Timeout: 3 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want || res.Header.Get("X-Partial") != "" {
		t.Fatalf("%s returned %d %q with headers %v, want %d (%v)", req.URL, res.StatusCode, body, res.Header, want, err)
	}
	return string(body)
}

func TestBufferedLimits(t *testing.T) {
	var calls atomic.Int32
	engine := fastengine.Engine{MaxRequestBodySize: 5, MaxResponseBodySize: 5}
	_, base := start(t, engine, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/short":
			w.Header().Set("Content-Length", "5")
			io.WriteString(w, "part")
		case "/panic":
			w.Header().Set("X-Partial", "private")
			io.WriteString(w, "first")
			panic("private state")
		case "/large":
			w.Header().Set("X-Partial", "private")
			io.WriteString(w, "first")
			if _, err := io.WriteString(w, "!"); !errors.Is(err, fastengine.ErrResponseTooLarge) {
				t.Errorf("overflow error %v", err)
			}
		default:
			io.Copy(w, r.Body)
		}
	}))
	for _, size := range []int64{6, -1} {
		req, _ := http.NewRequest("POST", base, strings.NewReader("123456"))
		req.ContentLength = size
		checkStatus(t, req, 413)
	}
	if calls.Load() != 0 {
		t.Fatal("oversized upload reached the handler")
	}
	req, _ := http.NewRequest("POST", base, strings.NewReader("12345"))
	if got := checkStatus(t, req, 200); got != "12345" {
		t.Fatal(got)
	}
	for _, path := range []string{"/large", "/short", "/panic"} {
		req, _ := http.NewRequest("GET", base+path, nil)
		if got := checkStatus(t, req, 500); got != "Internal Server Error" {
			t.Errorf("leaked output %q", got)
		}
	}
}

func TestBufferedStreaming(t *testing.T) {
	app := forest.New(nil)
	defer app.Close(nil)
	r := app.Router()
	r.GET("/events", func(c *forest.Ctx) error { _, err := c.SSE(); return err })
	r.GET("/records", func(c *forest.Ctx) error {
		return c.StreamNDJSON(func(func(any) error) error { t.Error("started stream"); return nil })
	})
	r.GET("/chunks", func(c *forest.Ctx) error {
		return c.StreamChunks("", func(func([]byte) error) error { t.Error("started stream"); return nil })
	})
	r.GET("/plain", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := w.(http.Flusher); ok {
			t.Error("advertised Flush")
		}
		if err := http.NewResponseController(w).Flush(); !errors.Is(err, http.ErrNotSupported) {
			t.Error(err)
		}
		w.WriteHeader(204)
	})
	_, base := start(t, fastengine.Engine{}, app)
	for _, path := range []string{"/events", "/records", "/chunks", "/upgrade"} {
		req, _ := http.NewRequest("GET", base+path, nil)
		if path == "/upgrade" {
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
		}
		checkStatus(t, req, 501)
	}
	req, _ := http.NewRequest("GET", base+"/plain", nil)
	checkStatus(t, req, 204)
}

func TestRequestOwnsBufferedBody(t *testing.T) {
	app := forest.New(nil)
	defer app.Close(nil)
	retained := make(chan *http.Request, 2)
	app.Router().POST("/", func(w http.ResponseWriter, r *http.Request) {
		retained <- r
		w.WriteHeader(204)
	})
	conn := contractConn(t, app, true)
	reader := bufio.NewReader(conn)
	for _, data := range []string{"first", "later"} {
		req, _ := http.NewRequest("POST", "http://EXAMPLE.org/", strings.NewReader(data))
		req.ContentLength = -1
		if err := req.Write(conn); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(reader, req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 204 {
			t.Fatal(resp.Status)
		}
	}
	for _, want := range []string{"first", "later"} {
		req := <-retained
		body, err := io.ReadAll(req.Body)
		if err != nil || string(body) != want || req.ContentLength != -1 || req.Host != "EXAMPLE.org" {
			t.Fatalf("retained body %q, length %d, host %q, error %v", body, req.ContentLength, req.Host, err)
		}
	}
}

func TestHandlerDeadline(t *testing.T) {
	_, base := start(t, fastengine.Engine{HandlerTimeout: 20 * time.Millisecond}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Context().Deadline(); !ok {
			t.Error("no deadline")
			return
		}
		w.Header().Set("X-Partial", "private")
		io.WriteString(w, "unfinished")
		<-r.Context().Done()
	}))
	req, _ := http.NewRequest("GET", base, nil)
	checkStatus(t, req, 504)
}

func TestShutdownBudgetCancelsWork(t *testing.T) {
	entered, exited := make(chan struct{}), make(chan struct{})
	server, base := start(t, fastengine.Engine{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(exited)
	}))
	client := &http.Client{Timeout: 3 * time.Second}
	go func() {
		if resp, err := client.Get(base); err == nil {
			resp.Body.Close()
		}
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("request did not arrive")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := server.Shutdown(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown error %v", err)
	}
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Error("handler did not receive cancellation")
	}
}

func TestShutdownBeforeServe(t *testing.T) {
	cfg := forest.HTTPServerConfig{Handler: http.NotFoundHandler()}
	if _, err := (fastengine.Engine{MaxResponseBodySize: -1}).NewServer(cfg); err == nil {
		t.Fatal("negative limit accepted")
	}
	s, err := fastengine.New().NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := s.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		t.Error(err)
	}
}
