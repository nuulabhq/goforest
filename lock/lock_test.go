package lock_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/lock"
)

func TestDistributedLockFencingTokensWaitAndWatchdog(t *testing.T) {
	ctx := context.Background()
	store := lock.NewMemoryStore()
	mgr := lock.NewManager(store)

	// 1. Acquire returns monotonically increasing fencing tokens
	l1, err := mgr.Acquire(ctx, "inv:100", lock.WithTTL(200*time.Millisecond))
	if err != nil {
		t.Fatalf("Acquire #1: %v", err)
	}
	if l1.FencingToken() != 1 {
		t.Fatalf("expected fencing token 1, got %d", l1.FencingToken())
	}

	// Fail-fast contention returns ErrNotAcquired
	if _, err := mgr.Acquire(ctx, "inv:100", lock.WithTTL(200*time.Millisecond)); !errors.Is(err, lock.ErrNotAcquired) {
		t.Fatalf("expected ErrNotAcquired while locked, got %v", err)
	}

	// Wait retries until l1 releases, then obtains fencing token 2
	go func() {
		time.Sleep(35 * time.Millisecond)
		_ = l1.Release(ctx)
	}()
	l2, err := mgr.Acquire(ctx, "inv:100", lock.WithTTL(200*time.Millisecond), lock.WithWait(300*time.Millisecond), lock.WithRetryInterval(10*time.Millisecond))
	if err != nil {
		t.Fatalf("Acquire #2 with wait: %v", err)
	}
	if l2.FencingToken() <= l1.FencingToken() {
		t.Fatalf("expected strictly increasing fencing token, got %d <= %d", l2.FencingToken(), l1.FencingToken())
	}
	_ = l2.Release(ctx)

	// 2. AutoRenew watchdog keeps short-TTL lease alive past its initial TTL
	l3, err := mgr.Acquire(ctx, "long-job", lock.WithTTL(60*time.Millisecond), lock.WithAutoRenew(true))
	if err != nil {
		t.Fatalf("Acquire auto-renew: %v", err)
	}
	time.Sleep(110 * time.Millisecond)
	if _, err := mgr.Acquire(ctx, "long-job", lock.WithTTL(60*time.Millisecond)); !errors.Is(err, lock.ErrNotAcquired) {
		t.Fatalf("expected watchdog to keep lock alive, got %v", err)
	}
	if l3.Context().Err() != nil {
		t.Fatalf("expected active lease context, got %v", l3.Context().Err())
	}
	_ = l3.Release(ctx)

	// 3. Lease loss triggers Lease.Context() cancellation with ErrLeaseLost
	l4, err := mgr.Acquire(ctx, "flaky-lease", lock.WithTTL(40*time.Millisecond), lock.WithAutoRenew(true))
	if err != nil {
		t.Fatalf("Acquire flaky-lease: %v", err)
	}
	// Simulate store eviction / network partition losing ownership
	_ = store.Release(ctx, "flaky-lease", l4.Owner())
	select {
	case <-l4.Context().Done():
		if !errors.Is(context.Cause(l4.Context()), lock.ErrLeaseLost) {
			t.Fatalf("expected ErrLeaseLost cause, got %v", context.Cause(l4.Context()))
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatalf("expected Lease.Context() to cancel when lease was lost")
	}
	_ = l4.Release(ctx)
}

func TestOnOneInstanceWithoutOverlappingAndHTTPInterceptor(t *testing.T) {
	ctx := context.Background()
	mgr := lock.NewManager(lock.NewMemoryStore())

	// 1. OnOneInstance ensures only 1 of 5 concurrent cluster instances runs a cron tick
	var runs atomic.Int32
	job := lock.OnOneInstance(mgr, "nightly-billing", func(_ context.Context) error {
		runs.Add(1)
		time.Sleep(50 * time.Millisecond)
		return nil
	})
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = job(ctx)
		}()
	}
	wg.Wait()
	if runs.Load() != 1 {
		t.Fatalf("OnOneInstance should execute exactly once, got %d", runs.Load())
	}

	// 2. WithoutOverlapping prevents overlapping local/cluster ticks
	var overlapRuns atomic.Int32
	noOverlap := lock.WithoutOverlapping(mgr, "sync-inventory", func(_ context.Context) error {
		overlapRuns.Add(1)
		time.Sleep(50 * time.Millisecond)
		return nil
	})
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = noOverlap(ctx)
		}()
	}
	wg.Wait()
	if overlapRuns.Load() != 1 {
		t.Fatalf("WithoutOverlapping should execute once, got %d", overlapRuns.Load())
	}

	// 3. HTTP lock.Interceptor returns 409 Conflict on concurrent access to same resource
	gate := make(chan struct{})
	entered := make(chan struct{})
	app := forest.New([]*forest.Module{
		lock.Module(mgr.Store()),
		forest.NewModule("seats").Controllers(forest.ControllerFunc(func(r *forest.Router) {
			r.POST("/seats/:id/reserve", func(c *forest.Ctx) error {
				close(entered)
				<-gate
				tok, _ := c.Get("lock.fencing_token")
				return c.OK(map[string]any{"fencing": tok})
			}).Interceptors(lock.Interceptor(mgr, func(c *forest.Ctx) string {
				return "seat:" + c.Param("id")
			}))
		})),
	})
	if err := app.Init(ctx); err != nil {
		t.Fatalf("app.Init: %v", err)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/seats/A1/reserve", nil))
	}()
	<-entered
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/seats/A1/reserve", nil))
	close(gate)
	wg.Wait()
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on locked seat, got %d", rec.Code)
	}
}
