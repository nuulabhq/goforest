package microservice

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/redis/go-redis/v9"
)

// RedisConfig configures Forest's Redis Pub/Sub microservice transport.
type RedisConfig struct {
	Client    *redis.Client
	Address   string
	Password  string
	DB        int
	Namespace string // channel prefix (default "forest:ms")
}

func (c RedisConfig) namespace() string {
	if c.Namespace != "" {
		return c.Namespace
	}
	return "forest:ms"
}

func (c RedisConfig) redisClient() (*redis.Client, bool) {
	if c.Client != nil {
		return c.Client, false
	}
	addr := c.Address
	if addr == "" {
		addr = "localhost:6379"
	}
	return redis.NewClient(&redis.Options{
		Addr:     addr,
		Password: c.Password,
		DB:       c.DB,
	}), true
}

/* ───────────────────────── Redis Server Transport ───────────────────────── */

// RedisServerTransport receives RPC requests and Pub/Sub events over Redis channels.
type RedisServerTransport struct {
	rdb    *redis.Client
	owned  bool
	ns     string
	mu     sync.Mutex
	pubsub *redis.PubSub
	wg     sync.WaitGroup
}

// NewRedisServer creates a Redis Pub/Sub ServerTransport.
func NewRedisServer(cfg RedisConfig) *RedisServerTransport {
	rdb, owned := cfg.redisClient()
	return &RedisServerTransport{
		rdb:   rdb,
		owned: owned,
		ns:    cfg.namespace(),
	}
}

func (r *RedisServerTransport) Name() string { return "redis" }

func (r *RedisServerTransport) Serve(ctx context.Context, dispatch Dispatcher) error {
	ps := r.rdb.PSubscribe(ctx, r.ns+":req:*", r.ns+":evt:*")
	if _, err := ps.Receive(ctx); err != nil {
		_ = ps.Close()
		return fmt.Errorf("microservice/redis: subscribe failed: %w", err)
	}
	r.mu.Lock()
	r.pubsub = ps
	r.mu.Unlock()

	ch := ps.Channel()
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case msg, ok := <-ch:
				if !ok {
					return
				}
				var env Envelope
				if err := json.Unmarshal([]byte(msg.Payload), &env); err != nil {
					continue
				}
				r.wg.Add(1)
				go func(e Envelope) {
					defer r.wg.Done()
					reply := dispatch(ctx, e)
					if e.Kind == KindEvent || reply == nil {
						return
					}
					raw, err := json.Marshal(reply)
					if err != nil {
						return
					}
					_ = r.rdb.Publish(ctx, r.ns+":reply:"+e.ID, raw).Err()
				}(env)
			}
		}
	}()
	return nil
}

func (r *RedisServerTransport) Close(ctx context.Context) error {
	r.mu.Lock()
	ps := r.pubsub
	r.pubsub = nil
	r.mu.Unlock()

	if ps != nil {
		_ = ps.Close()
	}
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	if r.owned {
		return r.rdb.Close()
	}
	return nil
}

/* ───────────────────────── Redis Client Transport ───────────────────────── */

// RedisClientTransport sends RPC requests and Pub/Sub events over Redis channels.
type RedisClientTransport struct {
	rdb   *redis.Client
	owned bool
	ns    string
}

// NewRedisClient creates a Redis Pub/Sub ClientTransport.
func NewRedisClient(cfg RedisConfig) *RedisClientTransport {
	rdb, owned := cfg.redisClient()
	return &RedisClientTransport{
		rdb:   rdb,
		owned: owned,
		ns:    cfg.namespace(),
	}
}

func (c *RedisClientTransport) Name() string { return "redis" }

func (c *RedisClientTransport) Send(ctx context.Context, env Envelope) (*Reply, error) {
	replyChanName := c.ns + ":reply:" + env.ID
	ps := c.rdb.Subscribe(ctx, replyChanName)
	defer ps.Close()

	if _, err := ps.Receive(ctx); err != nil {
		return nil, fmt.Errorf("microservice/redis: subscribe reply channel: %w", err)
	}

	raw, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}
	if err := c.rdb.Publish(ctx, c.ns+":req:"+env.Pattern, raw).Err(); err != nil {
		return nil, fmt.Errorf("microservice/redis: publish request: %w", err)
	}

	ch := ps.Channel()
	select {
	case msg, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("microservice/redis: reply channel closed")
		}
		var rep Reply
		if err := json.Unmarshal([]byte(msg.Payload), &rep); err != nil {
			return nil, err
		}
		return &rep, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *RedisClientTransport) Emit(ctx context.Context, env Envelope) error {
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return c.rdb.Publish(ctx, c.ns+":evt:"+env.Pattern, raw).Err()
}

func (c *RedisClientTransport) Close() error {
	if c.owned {
		return c.rdb.Close()
	}
	return nil
}
