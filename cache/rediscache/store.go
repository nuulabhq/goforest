// Package rediscache is an optional high-concurrency Redis store for Forest's
// cache API. It uses rueidis to multiplex concurrent commands over a few
// connections. Applications that do not import it do not link rueidis.
package rediscache

import (
	"context"
	"crypto/tls"
	"errors"
	"sync/atomic"
	"time"

	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/cache/internal/rediskeys"
	"github.com/redis/rueidis"
)

var (
	_ cache.Store  = (*Store)(nil)
	_ cache.Tagger = (*Store)(nil)
)

// Config configures a Store for one Redis primary. Redis Cluster is not
// supported.
type Config struct {
	// Client is an existing client that the caller must close. When set, the
	// connection fields below are ignored and its retry and pipelining options
	// apply unchanged.
	Client rueidis.Client

	Address   string // default "localhost:6379"
	Username  string
	Password  string
	DB        int
	TLSConfig *tls.Config
	// DisableTCPNoDelay allows TCP to combine small writes on owned
	// connections. Measure both latency and throughput before enabling it.
	DisableTCPNoDelay bool
	// SinglePipeline sends all commands on one connection instead of two.
	// Try it for many small concurrent reads. A large response or a slow
	// operation can delay every caller on that socket. Ignored with Client.
	SinglePipeline bool

	// MaxActiveReads limits simultaneous GET commands, including commands
	// draining after cancellation. Zero leaves admission to the driver.
	// It does not govern writes or commands from other users of Client.
	MaxActiveReads int

	Prefix     string        // default "forest:cache:", as in cache.NewRedis
	DefaultTTL time.Duration // default 5 minutes
}

// Store implements cache.Store and cache.Tagger. Its keys and tags are
// compatible with cache.RedisStore. Every Get waits for its own Redis reply;
// client-side caching is never used.
type Store struct {
	client   rueidis.Client
	owned    bool
	prefix   string
	ttl      time.Duration
	maxReads int64
	active   atomic.Int64
}

// ErrReadBusy reports that a read was refused before it reached Redis.
var ErrReadBusy = errors.New("rediscache: active read limit reached")

// New connects to Redis and returns a Store. Unlike cache.NewRedis it fails if
// Redis is unreachable. Close releases a client created by New.
//
// By default the client shares two pipelined connections and does not retry
// commands. Already queued commands can still run after cancellation. A full
// driver queue can delay cancellation. Use MaxActiveReads to shed excess load.
func New(cfg Config) (*Store, error) {
	if cfg.MaxActiveReads < 0 {
		return nil, errors.New("rediscache: MaxActiveReads must be nonnegative")
	}
	s := &Store{client: cfg.Client, prefix: cfg.Prefix, ttl: cfg.DefaultTTL, maxReads: int64(cfg.MaxActiveReads)}
	if s.prefix == "" {
		s.prefix = "forest:cache:"
	}
	if s.ttl <= 0 {
		s.ttl = 5 * time.Minute
	}
	if s.client != nil {
		return s, nil
	}
	addr := cfg.Address
	if addr == "" {
		addr = "localhost:6379"
	}
	// rueidis uses powers of two for both the number of pipelines and
	// their queue sizes. Keep the same total capacity in either mode.
	multiplex, ringScale := 1, rueidis.DefaultRingScale
	if cfg.SinglePipeline {
		multiplex, ringScale = -1, ringScale+1 // zero would auto-size by GOMAXPROCS
	}
	client, err := rueidis.NewClient(rueidis.ClientOption{
		InitAddress:         []string{addr},
		Username:            cfg.Username,
		Password:            cfg.Password,
		SelectDB:            cfg.DB,
		TLSConfig:           cfg.TLSConfig,
		ForceSingleClient:   true,
		DisableCache:        true,
		DisableRetry:        true,
		DisableTCPNoDelay:   cfg.DisableTCPNoDelay,
		AlwaysPipelining:    true, // keeps reads cancellable at low concurrency
		PipelineMultiplex:   multiplex,
		RingScaleEachConn:   ringScale,
		YieldBeforeFlush:    true, // batches ready callers without a timer
		ClientSetInfo:       rueidis.DisableClientSetInfo,
		ReadBufferEachConn:  64 << 10,
		WriteBufferEachConn: 64 << 10,
		ConnWriteTimeout:    5 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	s.client, s.owned = client, true
	return s, nil
}

// Get returns a value the caller may modify.
func (s *Store) Get(ctx context.Context, key string) ([]byte, bool, error) {
	v, hit, err := s.GetString(ctx, key)
	if !hit {
		return nil, false, err
	}
	return []byte(v), true, nil
}

// GetString reads a text value without allocating a mutable copy.
func (s *Store) GetString(ctx context.Context, key string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if s.maxReads == 0 {
		return readResult(s.client.Do(ctx, s.client.B().Get().Key(s.prefix+key).Build()))
	}
	reply, err := limitedRead(s, ctx, 1, func(c context.Context) rueidis.RedisResult {
		return s.client.Do(c, s.client.B().Get().Key(s.prefix+key).Build())
	})
	if err != nil {
		return "", false, err
	}
	return readResult(reply)
}

// The driver can return on cancellation before it drains the reply. In
// bounded mode the worker owns its permits until the driver actually finishes.
// A detached worker issues only the GETs already admitted, never later batches.
func limitedRead[T any](s *Store, ctx context.Context, count int64, read func(context.Context) T) (T, error) {
	var zero T
	for {
		n := s.active.Load()
		if count > s.maxReads-n {
			return zero, ErrReadBusy
		}
		if s.active.CompareAndSwap(n, n+count) {
			break
		}
	}
	if ctx.Done() == nil {
		defer s.active.Add(-count)
		return read(ctx), nil
	}
	done := make(chan T, 1)
	go func() {
		if ctx.Err() != nil {
			s.active.Add(-count)
			return
		}
		result := read(context.WithoutCancel(ctx))
		s.active.Add(-count)
		done <- result
	}()
	select {
	case result := <-done:
		return result, ctx.Err()
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

func readResult(reply rueidis.RedisResult) (string, bool, error) {
	v, err := reply.ToString()
	if rueidis.IsRedisNil(err) {
		return "", false, nil
	}
	return v, err == nil, err
}

// StringResult distinguishes a cache miss from a stored empty string.
type StringResult struct {
	Value string
	Found bool
}

// GetStrings pipelines independent GETs in caller order, including duplicates.
// It returns no partial results on a command error. The reads are not atomic.
func (s *Store) GetStrings(ctx context.Context, keys ...string) ([]StringResult, error) {
	if err := ctx.Err(); err != nil || len(keys) == 0 {
		return nil, err
	}
	// A one-key batch needs neither DoMulti's command and reply slices nor
	// a private copy of the key slice when a bounded read outlives its caller.
	if len(keys) == 1 {
		value, found, err := s.GetString(ctx, keys[0])
		if err != nil {
			return nil, err
		}
		return []StringResult{{Value: value, Found: found}}, nil
	}
	batch := min(128, len(keys))
	if s.maxReads > 0 {
		batch = int(min(int64(batch), s.maxReads))
	}
	out := make([]StringResult, len(keys))
	for start := 0; start < len(keys); start += batch {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ks := keys[start:min(start+batch, len(keys))]
		n := len(ks)
		var replies []rueidis.RedisResult
		if s.maxReads == 0 {
			replies = s.getBatch(ctx, ks)
		} else {
			// Callers may reuse the keys slice immediately after cancellation.
			owned := append([]string(nil), ks...)
			var err error
			replies, err = limitedRead(s, ctx, int64(n), func(c context.Context) []rueidis.RedisResult { return s.getBatch(c, owned) })
			if err != nil {
				return nil, err
			}
		}
		if len(replies) != n {
			return nil, errors.New("rediscache: incomplete Redis pipeline response")
		}
		for i, reply := range replies {
			v, ok, err := readResult(reply)
			if err != nil {
				return nil, err
			}
			out[start+i] = StringResult{Value: v, Found: ok}
		}
	}
	return out, nil
}

func (s *Store) getBatch(ctx context.Context, keys []string) []rueidis.RedisResult {
	cmds := make([]rueidis.Completed, len(keys))
	for i, k := range keys {
		cmds[i] = s.client.B().Get().Key(s.prefix + k).Build()
	}
	return s.client.DoMulti(ctx, cmds...)
}

func (s *Store) expiry(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		ttl = s.ttl
	}
	return max(ttl, time.Millisecond) // Redis's smallest expiry
}

func (s *Store) set(key string, value []byte, ttl time.Duration) rueidis.Completed {
	return s.client.B().Set().Key(s.prefix + key).Value(rueidis.BinaryString(value)).Px(ttl).Build()
}

func (s *Store) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// The driver may still write a queued command after ctx ends, when the
	// caller is free to reuse value.
	value = append([]byte(nil), value...)
	return s.client.Do(ctx, s.set(key, value, s.expiry(ttl))).Error()
}

func (s *Store) tagKey(tag string) string { return s.prefix + "tag:" + tag }

func (s *Store) SetWithTags(ctx context.Context, key string, value []byte, ttl time.Duration, tags ...string) error {
	if len(tags) == 0 {
		return s.Set(ctx, key, value, ttl)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	keys := rediskeys.TaggedKeys(s.prefix, key, tags)
	cmd := s.client.B().Eval().Script(rediskeys.SetTagged).Numkeys(int64(len(keys))).Key(keys...).Arg(string(value), rediskeys.Milliseconds(s.expiry(ttl))).Build()
	return s.client.Do(ctx, cmd).Error()
}

func (s *Store) InvalidateTag(ctx context.Context, tag string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := s.client.B().Eval().Script(rediskeys.Invalidate).Numkeys(1).Key(s.tagKey(tag)).Arg(s.prefix).Build()
	return s.client.Do(ctx, cmd).Error()
}

func (s *Store) del(ctx context.Context, keys ...string) error {
	return s.client.Do(ctx, s.client.B().Del().Key(keys...).Build()).Error()
}

func (s *Store) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.del(ctx, s.prefix+key)
}

// Clear removes every key under the store's prefix.
func (s *Store) Clear(ctx context.Context) error { return s.ClearPrefix(ctx, "") }

// ClearPrefix removes keys starting with the literal prefix within this store.
func (s *Store) ClearPrefix(ctx context.Context, prefix string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	pattern := rediskeys.Pattern(s.prefix + prefix)
	for cursor := uint64(0); ; {
		page, err := s.client.Do(ctx, s.client.B().Scan().Cursor(cursor).Match(pattern).Count(200).Build()).AsScanEntry()
		if err != nil {
			return err
		}
		if len(page.Elements) > 0 {
			if err := s.del(ctx, page.Elements...); err != nil {
				return err
			}
		}
		if cursor = page.Cursor; cursor == 0 {
			return nil
		}
	}
}

// Close closes a client created by New. A supplied client is left open.
func (s *Store) Close() error {
	if s.owned {
		s.client.Close()
	}
	return nil
}
