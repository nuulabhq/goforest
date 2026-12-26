package services

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestRedisSessionInput(t *testing.T) {
	var nilClient *redis.Client
	for _, c := range []redis.UniversalClient{nil, nilClient, new(redis.Ring)} {
		if _, err := NewRedisSessionStore(c, "test"); err == nil {
			t.Fatal("accepted invalid Redis client")
		}
	}
	c := redis.NewClient(&redis.Options{})
	_ = c.Close()
	for _, ns := range []string{"", " ", "a{b}", "a\x00", strings.Repeat("z", 129)} {
		if _, err := NewRedisSessionStore(c, ns); err == nil {
			t.Fatalf("accepted namespace %q", ns)
		}
	}
	s, err := NewRedisSessionStore(c, "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := s.Ping(ctx); err == nil {
		t.Error("closed Redis reported ready")
	}
	if _, err := s.Get(ctx, "session"); err == nil {
		t.Error("failed read treated as absent")
	}
	for _, key := range []string{"", "\r", "\x00", "a\n", strings.Repeat("x", 129)} {
		if validateSessionKey(key) == nil {
			t.Errorf("accepted key %q", key)
		}
	}
	value := []byte("old")
	large := make([]byte, maxSessionValue+1)
	for _, tc := range []struct {
		old, next []byte
		ttl       time.Duration
	}{
		{nil, nil, 0}, {[]byte{}, value, time.Second}, {value, []byte{}, time.Second},
		{nil, value, 0}, {nil, value, -time.Second}, {large, nil, 0}, {nil, large, time.Second},
	} {
		if err := validateSessionSwap("key", tc.old, tc.next, tc.ttl); err == nil {
			t.Fatal("invalid session change accepted")
		}
	}
}

func redisSessionTestStore(t *testing.T, ns string) (*RedisSessionStore, *redis.Client) {
	t.Helper()
	dsn := os.Getenv("FOREST_TEST_REDIS_URL")
	if dsn == "" {
		t.Skip("set FOREST_TEST_REDIS_URL to a disposable Redis database")
	}
	opts, err := redis.ParseURL(dsn)
	if err != nil {
		t.Fatal("invalid FOREST_TEST_REDIS_URL")
	}
	c := redis.NewClient(opts)
	t.Cleanup(func() { _ = c.Close() })
	s, err := NewRedisSessionStore(c, ns)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s, c
}

func TestRedisSessionsExpiryAndIsolation(t *testing.T) {
	ns := "test:" + rand.Text()
	s, c := redisSessionTestStore(t, ns)
	other, _ := redisSessionTestStore(t, ns+":part")
	ctx := t.Context()
	const key = "part:key"
	original := []byte{0, 1, 0xff, 0}
	if ok, err := s.CompareAndSwap(ctx, key, nil, original, time.Minute); err != nil || !ok {
		t.Fatalf("create: %v %v", ok, err)
	}
	if got, err := other.Get(ctx, "key"); err != nil || got != nil {
		t.Fatalf("namespace collision: %x %v", got, err)
	}
	if got, err := s.Get(ctx, key); err != nil || !bytes.Equal(got, original) {
		t.Fatalf("binary round-trip: %x %v", got, err)
	}
	if ok, err := s.CompareAndSwap(ctx, key, []byte{0, 1, 0xfe, 0}, nil, 0); err != nil || ok {
		t.Fatalf("stale delete: %v %v", ok, err)
	}
	if ok, err := s.CompareAndSwap(ctx, key, nil, []byte("overwrite"), time.Hour); err != nil || ok {
		t.Fatalf("duplicate create: %v %v", ok, err)
	}
	ttl, err := c.PTTL(ctx, s.prefix+key).Result()
	if err != nil || ttl <= 0 || ttl > time.Minute {
		t.Fatalf("read or failed swap changed expiration: %v %v", ttl, err)
	}
	changed := []byte("new")
	if ok, err := s.CompareAndSwap(ctx, key, original, changed, 25*time.Millisecond); err != nil || !ok {
		t.Fatalf("replace: %v %v", ok, err)
	}
	until := time.Now().Add(3 * time.Second)
	for {
		got, err := s.Get(ctx, key)
		if err != nil || time.Now().After(until) {
			t.Fatalf("waiting for expiration: %v", err)
		}
		if got == nil {
			break
		}
		if !bytes.Equal(got, changed) {
			t.Fatalf("unexpected value after swap: %x", got)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if ok, err := s.CompareAndSwap(ctx, key, changed, original, time.Minute); err != nil || ok {
		t.Fatalf("expired record resurrected: %v %v", ok, err)
	}
	if ok, err := s.CompareAndSwap(ctx, key, nil, changed, time.Nanosecond); err != nil || !ok {
		t.Fatalf("submillisecond create: %v %v", ok, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Get(cancelled, key); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled read: %v", err)
	}
}

func TestRedisSessionsConcurrentSwap(t *testing.T) {
	ns := "test:" + rand.Text()
	a, _ := redisSessionTestStore(t, ns)
	b, _ := redisSessionTestStore(t, ns)
	ctx := t.Context()
	stores := []*RedisSessionStore{a, b}
	const key = "record"
	oneWinner := func(old, next []byte) {
		t.Helper()
		start := make(chan struct{})
		var wg sync.WaitGroup
		var winners atomic.Int32
		for i := range 32 {
			wg.Go(func() {
				<-start
				ok, err := stores[i%len(stores)].CompareAndSwap(ctx, key, old, next, time.Minute)
				if err != nil {
					t.Error(err)
				}
				if ok {
					winners.Add(1)
				}
			})
		}
		close(start)
		wg.Wait()
		if winners.Load() != 1 {
			t.Fatalf("successful swaps = %d, want 1", winners.Load())
		}
		for _, store := range stores {
			got, err := store.Get(ctx, key)
			if err != nil || !bytes.Equal(got, next) || (got == nil) != (next == nil) {
				t.Fatalf("read after concurrent swap = %x, %v", got, err)
			}
		}
	}
	oneWinner(nil, []byte("first"))
	oneWinner([]byte("first"), []byte("second"))
	oneWinner([]byte("second"), nil)
}
