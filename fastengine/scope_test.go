package fastengine

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/valyala/fasthttp"
)

func contextApp(tb testing.TB, e Engine, handlers map[string]forest.HandlerFunc) *server {
	app := forest.New(nil, forest.WithHealthCheck(false))
	tb.Cleanup(func() { app.Close(nil) })
	for path, h := range handlers {
		app.Router().GET(path, h)
	}
	if err := app.Bootstrap(tb.Context()); err != nil {
		tb.Fatal(err)
	}
	managed, err := e.NewServer(forest.HTTPServerConfig{Handler: app})
	if err != nil {
		tb.Fatal(err)
	}
	return managed.(*server)
}

// watch derives a context and waits on it, like a database or HTTP client.
func watch(c *forest.Ctx) error {
	ctx, cancel := context.WithCancel(c.Context())
	defer cancel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return c.Text(200, "ok")
}

// mixedPeer rotates through messages and times each from its read to the next.
type mixedPeer struct {
	replayConn
	messages [][]byte
	last     time.Time
	took     []time.Duration
}

func (c *mixedPeer) Read(p []byte) (int, error) {
	now := time.Now()
	if !c.last.IsZero() {
		c.took = append(c.took, now.Sub(c.last))
	}
	if c.left == 0 {
		return 0, io.EOF
	}
	c.left--
	n := copy(p, c.messages[c.left%len(c.messages)])
	c.last = time.Now()
	return n, nil
}

// BenchmarkMixedLatency serves one long-lived connection per processor. A
// quarter, or all, of the requests watch their context.
func BenchmarkMixedLatency(b *testing.B) {
	plain := activeMessage("GET", "/plain", "")
	watched := activeMessage("GET", "/watch", "")
	for _, test := range []struct {
		name     string
		messages [][]byte
	}{
		{"Plain", [][]byte{plain}},
		{"Mixed", [][]byte{plain, plain, plain, watched}},
		{"Watched", [][]byte{watched}},
	} {
		b.Run(test.name, func(b *testing.B) {
			s := contextApp(b, Engine{}, map[string]forest.HandlerFunc{
				"/plain": func(c *forest.Ctx) error { return c.Text(200, "ok") },
				"/watch": watch,
			})
			peers := make([]*mixedPeer, runtime.GOMAXPROCS(0))
			for i := range peers {
				n := b.N/len(peers) + 1
				peers[i] = &mixedPeer{replayConn: replayConn{left: n}, messages: test.messages, took: make([]time.Duration, 0, n)}
			}
			var wg sync.WaitGroup
			b.ReportAllocs()
			b.ResetTimer()
			for _, peer := range peers {
				wg.Go(func() {
					if err := s.track(peer).(*conn).serve(); err != io.EOF {
						b.Error(err)
					}
				})
			}
			wg.Wait()
			b.StopTimer()
			var all []time.Duration
			for _, peer := range peers {
				all = append(all, peer.took...)
			}
			slices.Sort(all)
			b.ReportMetric(float64(all[len(all)/2]), "p50-ns")
			b.ReportMetric(float64(all[len(all)*99/100]), "p99-ns")
		})
	}
}

// Requests that fasthttp frames always register a context.
func BenchmarkFallbackParallel(b *testing.B) {
	s := contextApp(b, Engine{}, map[string]forest.HandlerFunc{
		"/plain": func(c *forest.Ctx) error { return c.Text(200, "ok") },
	})
	fs := &fasthttp.Server{Handler: s.handle, NoDefaultServerHeader: true}
	message := activeMessage("GET", "/plain", "")
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		n := 0
		for pb.Next() {
			n++
		}
		if err := fs.ServeConn(&replayConn{message: message, left: n}); err != nil && err != io.EOF {
			b.Error(err)
		}
	})
}

// Cancelling the server's context must reach waiting requests on every scope,
// whichever side frames them, and requests which start waiting afterwards.
func TestShutdownCancelsEveryScope(t *testing.T) {
	for _, test := range []struct {
		name   string
		engine Engine
	}{{"Plain", Engine{}}, {"HandlerTimeout", Engine{HandlerTimeout: time.Minute}}} {
		t.Run(test.name, func(t *testing.T) {
			const count = 2*scopeCount + 1
			entered, results := make(chan struct{}, 2*count), make(chan error, 2*count)
			var local sync.Map
			s := contextApp(t, test.engine, map[string]forest.HandlerFunc{
				"/wait": func(c *forest.Ctx) error {
					ctx, cancel := context.WithCancel(c.Context())
					defer cancel()
					local.Store(ctx.Value(http.LocalAddrContextKey), true)
					entered <- struct{}{}
					select {
					case <-ctx.Done():
						results <- ctx.Err()
					case <-time.After(10 * time.Second):
						results <- errors.New("not cancelled")
					}
					return c.Text(200, "ok")
				},
			})
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			served := make(chan error, 1)
			go func() { served <- s.Serve(ln) }()
			defer ln.Close()
			defer s.cancel()
			deadline := time.After(10 * time.Second)
			// fasthttp frames a message with an escaped path.
			for _, target := range []string{"/wait", "/%77ait"} {
				for range count {
					c, err := net.Dial("tcp", ln.Addr().String())
					if err != nil {
						t.Fatal(err)
					}
					defer c.Close()
					if _, err := c.Write(activeMessage("GET", target, "")); err != nil {
						t.Fatal(err)
					}
					// Keep all handlers active for shutdown without overflowing the
					// OS listen backlog when the accept goroutine is descheduled.
					select {
					case <-entered:
					case <-deadline:
						t.Fatal("a request did not start")
					}
				}
			}
			select {
			case err := <-results:
				t.Fatal("cancelled early:", err)
			default:
			}
			expired, cancel := context.WithCancel(t.Context())
			cancel()
			_ = s.Shutdown(expired)
			for range 2 * count {
				if err := <-results; !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			}
			<-served
			local.Range(func(addr, _ any) bool {
				if addr != ln.Addr() {
					t.Error("local address:", addr)
				}
				return true
			})
			late := &requestContext{scope: s.scope(0)}
			select {
			case <-late.Done():
			default:
				t.Error("a late waiter was not cancelled")
			}
			late.finish()
		})
	}
}

// A request ends only its own context, not those which share its scope.
func TestScopeOutlivesRequests(t *testing.T) {
	s := contextApp(t, Engine{}, map[string]forest.HandlerFunc{"/watch": watch})
	other := &requestContext{scope: s.scope(0)}
	done := other.Done()
	for range 2 * scopeCount {
		peer := &replayConn{message: activeMessage("GET", "/watch", ""), left: 3}
		if err := s.track(peer).(*conn).serve(); err != io.EOF {
			t.Fatal(err)
		}
	}
	first := &requestContext{scope: s.scope(0)}
	ended := first.Done()
	first.finish()
	select {
	case <-ended:
	default:
		t.Error("the request's own context is still live")
	}
	select {
	case <-done:
		t.Error("another request's context was cancelled")
	default:
	}
	if other.Err() != nil || !errors.Is(first.Err(), context.Canceled) {
		t.Error(other.Err(), first.Err())
	}
	other.finish()
}
