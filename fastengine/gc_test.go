package fastengine

import (
	"math"
	"net"
	"net/http"
	"runtime/debug"
	"testing"

	"github.com/nuulabhq/goforest"
)

func TestGCPercent(t *testing.T) {
	prev := debug.SetGCPercent(goGCPercent)
	t.Cleanup(func() { debug.SetGCPercent(prev) })
	for _, tc := range []struct {
		name          string
		env           string
		app, engine   int
		want, applied int
	}{
		{"default", "", 100, 0, 400, 400},
		{"engine setting", "", 100, 250, 250, 250},
		{"opt out", "", 100, -1, 100, 0},
		{"environment", "150", 150, 0, 150, 0},
		{"environment over engine setting", "150", 150, 250, 150, 0},
		{"collector off in environment", "off", -1, 0, -1, 0},
		{"application setting", "", 60, 0, 60, 0},
		{"collector off in application", "", -1, 0, -1, 0},
		{"engine over application setting", "", 60, 250, 250, 250},
		{"already set", "", 400, 0, 400, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOGC", tc.env)
			debug.SetGCPercent(tc.app)
			applied := tuneGC(tc.engine)
			if got := debug.SetGCPercent(goGCPercent); got != tc.want || applied != tc.applied {
				t.Fatalf("percent %d, reported %d; want %d and %d", got, applied, tc.want, tc.applied)
			}
		})
	}
}

// Creating a server must not change the process. Serving does.
func TestGCPercentAppliesOnServe(t *testing.T) {
	t.Setenv("GOGC", "")
	t.Setenv("GOMEMLIMIT", "")
	limit := debug.SetMemoryLimit(math.MaxInt64)
	t.Cleanup(func() { debug.SetMemoryLimit(limit) })
	prev := debug.SetGCPercent(goGCPercent)
	t.Cleanup(func() { debug.SetGCPercent(prev) })
	entered := make(chan struct{})
	s, err := New().NewServer(forest.HTTPServerConfig{Handler: http.NotFoundHandler()})
	if err != nil {
		t.Fatal(err)
	}
	if got := debug.SetGCPercent(goGCPercent); got != goGCPercent {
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
	if got := debug.SetGCPercent(goGCPercent); got != defaultGCPercent {
		t.Fatalf("serving left %d", got)
	}
	want := int64(math.MaxInt64)
	if n := containerMemoryLimit(); n > 1 {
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
