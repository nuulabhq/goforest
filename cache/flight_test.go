package cache_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/cache"
)

func TestRememberIsolatedWaiters(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	store := cache.NewMemory()
	a, b := cache.WithNamespace(store, "a"), cache.WithNamespace(store, "b")
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		_, _ = cache.Remember(ctx, a, "name", time.Minute, func(context.Context) (string, error) {
			close(started)
			select {
			case <-release:
				return "alice", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		})
	}()
	<-started
	defer func() { close(release); <-finished }()
	got, err := cache.Remember(ctx, b, "name", time.Minute, func(context.Context) (string, error) { return "bob", nil })
	if err != nil || got != "bob" {
		t.Fatalf("wrong namespace result %q, %v", got, err)
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	_, err = cache.Remember(canceled, a, "name", time.Minute, func(context.Context) (string, error) { t.Fatal("second loader ran"); return "", nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting caller: %v", err)
	}
}

func TestRememberPanicReleasesKey(t *testing.T) {
	store := cache.NewMemory()
	func() {
		defer func() {
			if recover() != "loader" {
				t.Error("loader panic lost")
			}
		}()
		_, _ = cache.Remember(t.Context(), store, "retry", time.Minute, func(context.Context) (int, error) { panic("loader") })
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	v, err := cache.Remember(ctx, store, "retry", time.Minute, func(context.Context) (int, error) { return 9, nil })
	if err != nil || v != 9 {
		t.Fatalf("retry: %d, %v", v, err)
	}
}
