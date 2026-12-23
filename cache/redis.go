package cache

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

/* ───────────────────────── Redis Distributed Cache Store ───────────────────────── */

// RedisConfig configures Forest's distributed Redis cache backend.
type RedisConfig struct {
	Client     *redis.Client
	Address    string
	Password   string
	DB         int
	Prefix     string        // default "forest:cache:"
	DefaultTTL time.Duration // default 5 minutes
}

// RedisStore implements Store and Tagger over Redis / DragonflyDB.
type RedisStore struct {
	rdb        *redis.Client
	owned      bool
	prefix     string
	defaultTTL time.Duration
}

// NewRedis creates a Redis-backed distributed cache Store.
func NewRedis(cfg RedisConfig) *RedisStore {
	rdb := cfg.Client
	owned := false
	if rdb == nil {
		addr := cfg.Address
		if addr == "" {
			addr = "localhost:6379"
		}
		rdb = redis.NewClient(&redis.Options{
			Addr:     addr,
			Password: cfg.Password,
			DB:       cfg.DB,
		})
		owned = true
	}
	pfx := cfg.Prefix
	if pfx == "" {
		pfx = "forest:cache:"
	}
	ttl := cfg.DefaultTTL
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return &RedisStore{rdb: rdb, owned: owned, prefix: pfx, defaultTTL: ttl}
}

func (r *RedisStore) Get(ctx context.Context, key string) ([]byte, bool, error) {
	b, err := r.rdb.Get(ctx, r.prefix+key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return b, true, nil
}

func (r *RedisStore) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = r.defaultTTL
	}
	return r.rdb.Set(ctx, r.prefix+key, value, ttl).Err()
}

func (r *RedisStore) SetWithTags(ctx context.Context, key string, value []byte, ttl time.Duration, tags ...string) error {
	if ttl <= 0 {
		ttl = r.defaultTTL
	}
	pipe := r.rdb.Pipeline()
	pipe.Set(ctx, r.prefix+key, value, ttl)
	for _, tag := range tags {
		tKey := r.prefix + "tag:" + tag
		pipe.SAdd(ctx, tKey, r.prefix+key)
		pipe.Expire(ctx, tKey, ttl)
	}
	_, err := pipe.Exec(ctx)
	return err
}

func (r *RedisStore) InvalidateTag(ctx context.Context, tag string) error {
	tKey := r.prefix + "tag:" + tag
	keys, err := r.rdb.SMembers(ctx, tKey).Result()
	if err != nil {
		return err
	}
	pipe := r.rdb.Pipeline()
	if len(keys) > 0 {
		pipe.Del(ctx, keys...)
	}
	pipe.Del(ctx, tKey)
	_, err = pipe.Exec(ctx)
	return err
}

func (r *RedisStore) Delete(ctx context.Context, key string) error {
	return r.rdb.Del(ctx, r.prefix+key).Err()
}

func (r *RedisStore) Clear(ctx context.Context) error {
	var cursor uint64
	for {
		keys, next, err := r.rdb.Scan(ctx, cursor, r.prefix+"*", 200).Result()
		if err != nil {
			return err
		}
		if len(keys) > 0 {
			if err := r.rdb.Del(ctx, keys...).Err(); err != nil {
				return err
			}
		}
		cursor = next
		if cursor == 0 {
			break
		}
	}
	return nil
}

func (r *RedisStore) Close() error {
	if r.owned {
		return r.rdb.Close()
	}
	return nil
}

/* ───────────────────────── L1 + L2 Multi-Tier Cache (cache-manager v6 style) ───────────────────────── */

// TieredStore combines a fast local L1 cache (e.g. LRU MemoryStore) with a shared
// L2 cache (e.g. RedisStore), automatically backfilling L1 on L2 hits.
type TieredStore struct {
	l1    Store
	l2    Store
	l1TTL time.Duration
}

// NewTiered constructs a multi-tier L1 + L2 cache.
// l1TTL caps how long L2 hits are backfilled into L1 (defaults to 30s).
func NewTiered(l1, l2 Store, l1TTL ...time.Duration) *TieredStore {
	ttl := 30 * time.Second
	if len(l1TTL) > 0 && l1TTL[0] > 0 {
		ttl = l1TTL[0]
	}
	return &TieredStore{l1: l1, l2: l2, l1TTL: ttl}
}

func (t *TieredStore) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if v, ok, err := t.l1.Get(ctx, key); err == nil && ok {
		return v, true, nil
	}
	v, ok, err := t.l2.Get(ctx, key)
	if err != nil || !ok {
		return nil, false, err
	}
	_ = t.l1.Set(ctx, key, v, t.l1TTL)
	return v, true, nil
}

func (t *TieredStore) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	l1TTL := ttl
	if l1TTL <= 0 || l1TTL > t.l1TTL {
		l1TTL = t.l1TTL
	}
	_ = t.l1.Set(ctx, key, value, l1TTL)
	return t.l2.Set(ctx, key, value, ttl)
}

func (t *TieredStore) SetWithTags(ctx context.Context, key string, value []byte, ttl time.Duration, tags ...string) error {
	l1TTL := ttl
	if l1TTL <= 0 || l1TTL > t.l1TTL {
		l1TTL = t.l1TTL
	}
	if tg, ok := t.l1.(Tagger); ok {
		_ = tg.SetWithTags(ctx, key, value, l1TTL, tags...)
	} else {
		_ = t.l1.Set(ctx, key, value, l1TTL)
	}
	if tg, ok := t.l2.(Tagger); ok {
		return tg.SetWithTags(ctx, key, value, ttl, tags...)
	}
	return t.l2.Set(ctx, key, value, ttl)
}

func (t *TieredStore) InvalidateTag(ctx context.Context, tag string) error {
	if tg, ok := t.l1.(Tagger); ok {
		_ = tg.InvalidateTag(ctx, tag)
	}
	if tg, ok := t.l2.(Tagger); ok {
		return tg.InvalidateTag(ctx, tag)
	}
	return nil
}

func (t *TieredStore) Delete(ctx context.Context, key string) error {
	_ = t.l1.Delete(ctx, key)
	return t.l2.Delete(ctx, key)
}

func (t *TieredStore) Clear(ctx context.Context) error {
	_ = t.l1.Clear(ctx)
	return t.l2.Clear(ctx)
}
