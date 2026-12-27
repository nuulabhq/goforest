package fastengine_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/fastengine"
)

func TestHandlerLimitConfig(t *testing.T) {
	for _, e := range []fastengine.Engine{
		{MaxActiveHandlers: -1},
		{QueueTimeout: time.Second},
		{MaxActiveHandlers: 1, QueueTimeout: -1},
	} {
		if _, err := e.NewServer(forest.HTTPServerConfig{Handler: http.NotFoundHandler()}); err == nil {
			t.Errorf("accepted invalid limits %+v", e)
		}
	}
}

func TestHandlerQueueTimeout(t *testing.T) {
	started, blocked := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(blocked) })
	defer release()
	var calls atomic.Int32
	e := fastengine.Engine{MaxActiveHandlers: 1, QueueTimeout: 25 * time.Millisecond}
	_, addr := serveApp(t, e, func(r *forest.Router) {
		r.GET("/item/:id", func(c *forest.Ctx) error {
			if calls.Add(1) == 1 {
				close(started)
				<-blocked
			}
			return c.Text(200, c.Param("id"))
		})
	})
	first := dial(t, addr)
	fmt.Fprint(first, "GET /item/a HTTP/1.1\r\nHost: a\r\n\r\n")
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start")
	}
	// Plain and escaped paths take different parsers but share one limit.
	for _, path := range []string{"/item/b", "/item/%62"} {
		c := dial(t, addr)
		if status, _, closed := c.get(t, path); status != 503 || !closed {
			t.Fatalf("%s: got status %d, close %t", path, status, closed)
		}
		c.expectClosed(t)
	}
	if calls.Load() != 1 {
		t.Fatal("queued request reached the application")
	}
	release()
	if code, body, _ := first.read(t); code != 200 || body != "a" {
		t.Fatal(code, body)
	}
	if code, body, _ := first.get(t, "/item/c"); code != 200 || body != "c" {
		t.Fatal(code, body)
	}
}

func TestHandlerLimitAfterPanic(t *testing.T) {
	e := fastengine.Engine{MaxActiveHandlers: 1, QueueTimeout: time.Second}
	_, base := start(t, e, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/panic" {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(204)
	}))
	addr := strings.TrimPrefix(base, "http://")
	if code, _, _ := dial(t, addr).get(t, "/panic"); code != 500 {
		t.Fatal(code)
	}
	if code, _, _ := dial(t, addr).get(t, "/ok"); code != 204 {
		t.Fatal(code)
	}
}
