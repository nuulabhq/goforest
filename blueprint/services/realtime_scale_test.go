package services

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	forest "github.com/nuulabhq/goforest"

	"github.com/nuulabhq/goforest/blueprint/api"
)

func TestTenantWakeIsolation(t *testing.T) {
	s, _ := server(t, Options{})
	a := api.Principal{TenantID: "north"}
	b := api.Principal{TenantID: "south"}
	release := s.stream.subscribe(a.TenantID)
	same := s.stream.subscribe(a.TenantID)
	release()
	other := s.stream.subscribe(b.TenantID)
	_, _, shared, local := s.replay(t.Context(), a, nil, "")
	_, _, _, foreign := s.replay(t.Context(), b, nil, "")
	s.stream.record(delivery{Tenant: "north", Event: Event{ID: "1", Event: "broadcast"}})
	select {
	case <-local:
	default:
		t.Fatal("missing wake")
	}
	select {
	case <-shared:
		t.Fatal("private event woke every stream")
	case <-foreign:
		t.Fatal("unrelated tenant woke")
	default:
	}
	s.stream.record(delivery{Event: Event{ID: "2", Event: "reset"}})
	select {
	case <-shared:
	default:
		t.Fatal("missed reset")
	}
	other()
	same()
	if len(s.stream.tenants) != 0 {
		t.Fatal("tenant subscriptions retained")
	}
}

type countingSessions struct {
	SessionStore
	reads atomic.Int64
}

func (c *countingSessions) Get(ctx context.Context, k string) ([]byte, error) {
	c.reads.Add(1)
	return c.SessionStore.Get(ctx, k)
}

func BenchmarkStreamRevalidation(b *testing.B) {
	store := &countingSessions{SessionStore: NewMemorySessionStore()}
	s, err := New(Options{Sessions: store})
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	u := User{ID: "reader", TenantID: "tenant-1"}
	sess, err := s.issue(forest.NewCtx(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil)), u, "", loginGuard{})
	if err != nil {
		b.Fatal(err)
	}
	id, _, _ := strings.Cut(strings.TrimPrefix(sess.AccessToken, "fs_"), ".")
	key := accountKey(u.ID)
	for _, label := range []string{"resolve-locator", "connected"} {
		b.Run(label, func(b *testing.B) {
			store.reads.Store(0)
			for b.Loop() {
				if label == "resolve-locator" {
					if _, _, err := s.locate(b.Context(), sess.AccessToken, "fs_"); err != nil {
						b.Fatal(err)
					}
				}
				if got, _, err := s.lookupDevice(b.Context(), id, key, sess.AccessToken); err != nil || got == "" {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(store.reads.Load())/float64(b.N), "reads/check")
		})
	}
}

func BenchmarkTenantWake(b *testing.B) {
	for _, n := range []int{1, 1000, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			h := &hub{tenants: make(map[string]*subscribers), wake: make(chan struct{})}
			for i := range n {
				h.subscribe(fmt.Sprint(i))
			}
			for b.Loop() {
				h.record(delivery{Tenant: "0", Event: Event{ID: "x", Event: "broadcast"}})
			}
		})
	}
}

// BenchmarkIdleRevocation measures a complete revocation wave. Each iteration
// opens 256 independent subscriptions, then signs them out on another replica.
// No event is required to observe a signed-out device. Run with -benchtime=1x.
func BenchmarkIdleRevocation(b *testing.B) {
	const subscribers = 256
	store := &countingSessions{SessionStore: NewMemorySessionStore()}
	s, err := New(Options{Sessions: store})
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	other, err := New(Options{Sessions: store})
	if err != nil {
		b.Fatal(err)
	}
	defer other.Close()
	var total time.Duration
	var reads int64
	b.ReportAllocs()
	for b.Loop() {
		ctx, cancel := context.WithTimeout(b.Context(), 5*time.Second)
		ready := make(chan struct{}, subscribers)
		done := make(chan error, subscribers)
		var sessions []Session
		for i := range subscribers {
			u := User{ID: fmt.Sprint(i), TenantID: fmt.Sprintf("shop-%d", i)}
			c := forest.NewCtx(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, "GET", "/realtime", nil))
			sess, err := s.issue(c, u, "", loginGuard{})
			if err != nil {
				cancel()
				b.Fatal(err)
			}
			sessions = append(sessions, sess)
			c.Request().Header.Set("Authorization", "Bearer "+sess.AccessToken)
			initial, _, err := s.streamUser(c)
			if err != nil {
				cancel()
				b.Fatal(err)
			}
			go func() {
				done <- s.runStream(c, initial, func(e Event) error {
					if e.Event != "reset" {
						return fmt.Errorf("unexpected event %s", e.Event)
					}
					ready <- struct{}{}
					return nil
				}, func() error { return nil })
			}()
		}
		for range subscribers {
			select {
			case <-ready:
			case <-ctx.Done():
				cancel()
				b.Fatal("missing initial event")
			}
		}
		before := store.reads.Load()
		for i := range 64 {
			s.stream.record(delivery{Tenant: "unrelated", Event: Event{ID: fmt.Sprint(i), Event: "broadcast"}})
		}
		start := time.Now()
		for _, sess := range sessions {
			if _, _, err := other.exchange(ctx, sess.RefreshToken, "", true); err != nil {
				cancel()
				b.Fatal(err)
			}
		}
		for range subscribers {
			select {
			case err := <-done:
				if err != nil {
					cancel()
					b.Fatal(err)
				}
			case <-ctx.Done():
				cancel()
				b.Fatal("idle sessions remained open")
			}
		}
		if ctx.Err() != nil {
			cancel()
			b.Fatal("revocation timed out")
		}
		total += time.Since(start)
		// The writer reads the locator and account during each sign-out.
		reads += store.reads.Load() - before - 2*subscribers
		cancel()
	}
	b.ReportMetric(float64(total.Milliseconds())/float64(b.N), "ms/wave")
	b.ReportMetric(float64(reads)/float64(subscribers*b.N), "reads/stream")
}
