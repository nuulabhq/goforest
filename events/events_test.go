package events_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest/events"
)

func TestBusExactWildcardAndAsync(t *testing.T) {
	bus := events.New()
	var syncHits atomic.Int32
	var asyncHits atomic.Int32

	unsub := events.OnTyped[string](bus, "user.created", func(_ context.Context, name string) error {
		if name == "paul" {
			syncHits.Add(1)
		}
		return nil
	})
	bus.OnAsync("user.*", func(_ context.Context, _ events.Event) error {
		asyncHits.Add(1)
		return nil
	})

	if err := bus.Emit(context.Background(), "user.created", "paul"); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	bus.Wait()
	if syncHits.Load() != 1 || asyncHits.Load() != 1 {
		t.Fatalf("unexpected hit counts: sync=%d async=%d", syncHits.Load(), asyncHits.Load())
	}

	unsub()
	_ = bus.Emit(context.Background(), "user.created", "paul")
	bus.Wait()
	if syncHits.Load() != 1 || asyncHits.Load() != 2 {
		t.Fatalf("expected unsubscribed listener not to run: sync=%d async=%d", syncHits.Load(), asyncHits.Load())
	}
}
