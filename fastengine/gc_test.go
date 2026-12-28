package fastengine

import (
	"math"
	"net"
	"net/http"
	"runtime/debug"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/internal/gctune"
)

// Creating a server must not change the process. Serving does.
func TestGCPercentAppliesOnServe(t *testing.T) {
	t.Setenv("GOGC", "")
	t.Setenv("GOMEMLIMIT", "")
	limit := debug.SetMemoryLimit(math.MaxInt64)
	t.Cleanup(func() { debug.SetMemoryLimit(limit) })
	prev := debug.SetGCPercent(100)
	t.Cleanup(func() { debug.SetGCPercent(prev) })
	entered := make(chan struct{})
	s, err := New().NewServer(forest.HTTPServerConfig{Handler: http.NotFoundHandler()})
	if err != nil {
		t.Fatal(err)
	}
	if got := debug.SetGCPercent(100); got != 100 {
		t.Fatalf("NewServer set %d", got)
	}
	if got := debug.SetMemoryLimit(-1); got != math.MaxInt64 {
		t.Fatalf("NewServer changed the memory limit to %d", got)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve(signalListener{ln, entered}) }()
	<-entered
	if err := s.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-done
	if got := debug.SetGCPercent(100); got != 400 {
		t.Fatalf("serving left %d", got)
	}
	want := int64(math.MaxInt64)
	if n := gctune.ContainerMemoryLimit(); n > 1 {
		want = n - (1 + (n-1)/10) // reserve 10%, rounded up
	}
	if got := debug.SetMemoryLimit(-1); got != want {
		t.Fatalf("memory limit after shutdown = %d, want %d", got, want)
	}
	if _, err := (Engine{GCPercent: math.MinInt}).NewServer(forest.HTTPServerConfig{Handler: http.NotFoundHandler()}); err != nil {
		t.Fatal("a negative GCPercent is an opt-out, not an error:", err)
	}
}

type signalListener struct {
	net.Listener
	entered chan struct{}
}

func (l signalListener) Accept() (net.Conn, error) {
	select {
	case <-l.entered:
	default:
		close(l.entered)
	}
	return l.Listener.Accept()
}
