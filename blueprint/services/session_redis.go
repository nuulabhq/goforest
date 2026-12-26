package services

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisSessionStore uses one expiring Redis string per record. Each operation
// targets one key, including on Redis Cluster. The caller owns the client.
type RedisSessionStore struct {
	client redis.UniversalClient
	prefix string
}

// NewRedisSessionStore configures an isolated namespace on Redis 6.2+.
// Use a writable primary with durable persistence and no eviction. Call Ping
// to verify the connection and permissions before accepting traffic.
func NewRedisSessionStore(client redis.UniversalClient, namespace string) (*RedisSessionStore, error) {
	if client == nil || (reflect.ValueOf(client).Kind() == reflect.Ptr && reflect.ValueOf(client).IsNil()) {
		return nil, errors.New("a Redis client is required for sessions")
	}
	if _, ok := client.(*redis.Ring); ok {
		// A ring may remap a key to another server during a short outage.
		return nil, errors.New("Redis sessions require a stable primary or Redis Cluster")
	}
	if err := validateSessionNamespace(namespace); err != nil {
		return nil, err
	}
	// Both the namespace and the key may contain colons.
	prefix := "forest:sessions:v1:" + strconv.Itoa(len(namespace)) + ":" + namespace + ":"
	return &RedisSessionStore{client: client, prefix: prefix}, nil
}

// Ping tests insert, read, update and delete on a short-lived probe record.
func (s *RedisSessionStore) Ping(ctx context.Context) error {
	return pingSessionStore(ctx, s)
}

// Get reads the current record or returns nil when absent or expired.
func (s *RedisSessionStore) Get(ctx context.Context, key string) ([]byte, error) {
	if err := validateSessionKey(key); err != nil {
		return nil, err
	}
	// GETEX without options keeps the TTL intact and routes to the primary
	// even with read-only replica routing enabled. GetEx(key, 0) would
	// append PERSIST and make the session permanent.
	raw, err := s.client.Do(ctx, "getex", s.prefix+key).Text()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, redisSessionError(ctx)
	}
	if len(raw) == 0 || len(raw) > maxSessionValue {
		return nil, errors.New("invalid Redis session record")
	}
	return []byte(raw), nil
}

// Nil arguments arrive as empty bulk strings. Empty records are forbidden
// above, so neither sentinel can match an actual record.
var redisSessionSwap = redis.NewScript(`
local current = redis.call("GET", KEYS[1])
if ARGV[1] == "" then
    if current then return 0 end
elseif current ~= ARGV[1] then
    return 0
end
if ARGV[2] == "" then
    return redis.call("DEL", KEYS[1])
end
redis.call("SET", KEYS[1], ARGV[2], "PX", ARGV[3])
return 1
`)

// CompareAndSwap atomically compares bytes and sets the new TTL or deletes
// the record. A nil old value requires absence. A nil next value deletes.
func (s *RedisSessionStore) CompareAndSwap(ctx context.Context, key string, old, next []byte, ttl time.Duration) (bool, error) {
	if err := validateSessionSwap(key, old, next, ttl); err != nil {
		return false, err
	}
	var ms int64
	if next != nil {
		ms = (ttl - 1).Milliseconds() + 1
	}
	n, err := redisSessionSwap.Run(ctx, s.client, []string{s.prefix + key}, old, next, ms).Int64()
	if err != nil {
		return false, redisSessionError(ctx)
	}
	return n == 1, nil
}

func redisSessionError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Redis errors can include command arguments or connection details.
	return errors.New("Redis session store unavailable")
}
