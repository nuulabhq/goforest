package cache_test

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/cache"
	"github.com/redis/go-redis/v9"
)

func TestPipelinedRedisRejectsInvalidOptions(t *testing.T) {
	client := redis.NewClient(&redis.Options{AutoPipelineOptions: &redis.AutoPipelineOptions{MaxBatchSize: -1}})
	defer client.Close()
	if store, err := cache.NewPipelinedRedis(cache.RedisConfig{Client: client}); err == nil {
		store.Close()
		t.Fatal("invalid batching options accepted")
	}
}

func TestPipelinedRedis(t *testing.T) {
	url := os.Getenv("FOREST_TEST_REDIS_URL")
	if url == "" {
		t.Skip("set FOREST_TEST_REDIS_URL to test Redis")
	}
	opt, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(opt)
	defer client.Close()
	prefix := fmt.Sprintf("foresttest:%d:", time.Now().UnixNano())
	store, err := cache.NewPipelinedRedis(cache.RedisConfig{Client: client, Prefix: prefix})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for i := range 16 {
		key := strconv.Itoa(i)
		if err := store.Set(ctx, key, []byte(key), time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() {
			key := strconv.Itoa(i % 16)
			b, ok, err := store.Get(ctx, key)
			if err != nil || !ok || string(b) != key {
				t.Errorf("GET %q = %q, hit=%t, err=%v", key, b, ok, err)
			}
		})
	}
	wg.Wait()
	if err := store.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.Get(ctx, "0"); err != nil || ok {
		t.Fatalf("after invalidation: hit=%t, err=%v", ok, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := client.Ping(ctx).Err(); err != nil {
		t.Fatal("caller-owned client closed", err)
	}
}
