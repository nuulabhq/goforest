// Package outbox implements the Transactional Outbox and Idempotent Consumer
// Inbox patterns for Forest (NestJS @nestjs/outbox equivalent).
//
// Outbox solves the dual-write problem by storing domain events inside the same
// SQL transaction as business data mutations, then asynchronously relaying them
// to any message broker or event bus with leasing, exponential retry backoff,
// and Dead-Letter Queue (DLQ) management.
package outbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/nuulabhq/goforest"
)

// Common outbox errors.
var (
	ErrMessageNotFound = errors.New("outbox: message not found")
)

// Status tracks the delivery lifecycle of an outbox message.
type Status string

const (
	StatusPending    Status = "pending"
	StatusProcessing Status = "processing"
	StatusPublished  Status = "published"
	StatusDead       Status = "dead"
)

// Message represents one event stored in the transactional outbox.
type Message struct {
	ID            string            `json:"id"`
	Topic         string            `json:"topic"`
	Key           string            `json:"key,omitempty"`
	Payload       json.RawMessage   `json:"payload"`
	Headers       map[string]string `json:"headers,omitempty"`
	Status        Status            `json:"status"`
	Attempts      int               `json:"attempts"`
	MaxAttempts   int               `json:"max_attempts"`
	NextAttemptAt time.Time         `json:"next_attempt_at"`
	LeaseUntil    *time.Time        `json:"lease_until,omitempty"`
	LastError     string            `json:"last_error,omitempty"`
	CreatedAt     time.Time         `json:"created_at"`
	PublishedAt   *time.Time        `json:"published_at,omitempty"`
}

// MessageOption customizes NewMessage.
type MessageOption func(*Message)

// WithID assigns an explicit unique ID to the outbox message.
func WithID(id string) MessageOption { return func(m *Message) { m.ID = id } }

// WithKey assigns a partition/ordering key (e.g. aggregate ID) to the message.
func WithKey(key string) MessageOption { return func(m *Message) { m.Key = key } }

// WithHeader attaches a metadata header (e.g. traceparent, tenant_id) to the message.
func WithHeader(k, v string) MessageOption {
	return func(m *Message) {
		if m.Headers == nil {
			m.Headers = make(map[string]string)
		}
		m.Headers[k] = v
	}
}

// WithMaxAttempts overrides the maximum delivery attempts before dead-lettering (default 5).
func WithMaxAttempts(n int) MessageOption { return func(m *Message) { m.MaxAttempts = n } }

// NewMessage marshals payload to JSON and constructs a pending outbox Message.
func NewMessage(topic string, payload any, opts ...MessageOption) (*Message, error) {
	if topic == "" {
		return nil, errors.New("outbox: topic is required")
	}
	var raw json.RawMessage
	switch v := payload.(type) {
	case json.RawMessage:
		raw = append(json.RawMessage(nil), v...)
	case []byte:
		raw = append(json.RawMessage(nil), v...)
	default:
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("outbox: marshal payload: %w", err)
		}
		raw = b
	}
	now := time.Now().UTC()
	m := &Message{
		ID:            newOutboxID(),
		Topic:         topic,
		Payload:       raw,
		Status:        StatusPending,
		MaxAttempts:   5,
		NextAttemptAt: now,
		CreatedAt:     now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	if m.ID == "" {
		m.ID = newOutboxID()
	}
	if m.MaxAttempts <= 0 {
		m.MaxAttempts = 5
	}
	return m, nil
}

// Store persists outbox messages and coordinates atomic batch leasing.
type Store interface {
	Enqueue(ctx context.Context, msg *Message) error
	ClaimBatch(ctx context.Context, limit int, leaseTTL time.Duration) ([]*Message, error)
	MarkPublished(ctx context.Context, id string) error
	MarkFailed(ctx context.Context, id string, errMsg string, nextAttempt time.Time, dead bool) error
	ListDead(ctx context.Context, limit int) ([]*Message, error)
	ReplayDead(ctx context.Context, id string) error
}

// Publisher delivers an outbox Message to a message broker, queue, webhook, or event bus.
type Publisher interface {
	Publish(ctx context.Context, msg *Message) error
}

// PublisherFunc adapts a function into a Publisher.
type PublisherFunc func(ctx context.Context, msg *Message) error

// Publish invokes f.
func (f PublisherFunc) Publish(ctx context.Context, msg *Message) error { return f(ctx, msg) }

// RelayConfig configures the background Outbox Relay worker.
type RelayConfig struct {
	Store        Store
	Publisher    Publisher
	BatchSize    int
	PollInterval time.Duration
	LeaseTTL     time.Duration
	BaseBackoff  time.Duration
	MaxBackoff   time.Duration
	OnDeadLetter func(ctx context.Context, msg *Message, err error)
}

func (c RelayConfig) normalized() RelayConfig {
	if c.Store == nil {
		c.Store = NewMemoryStore()
	}
	if c.BatchSize <= 0 {
		c.BatchSize = 50
	}
	if c.PollInterval <= 0 {
		c.PollInterval = 250 * time.Millisecond
	}
	if c.LeaseTTL <= 0 {
		c.LeaseTTL = 30 * time.Second
	}
	if c.BaseBackoff <= 0 {
		c.BaseBackoff = 500 * time.Millisecond
	}
	if c.MaxBackoff <= 0 {
		c.MaxBackoff = 60 * time.Second
	}
	return c
}

// Relay continuously polls pending outbox messages, publishes them reliably,
// retries transient failures with exponential backoff, and dead-letters exhausted events.
type Relay struct {
	cfg    RelayConfig
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// NewRelay constructs a background Outbox Relay.
func NewRelay(cfg RelayConfig) *Relay {
	return &Relay{cfg: cfg.normalized()}
}

// Store returns the relay's underlying outbox Store.
func (r *Relay) Store() Store { return r.cfg.Store }

// ProcessOnce claims up to BatchSize due messages and attempts to publish each one.
// Returns the number of messages successfully published in this pass.
func (r *Relay) ProcessOnce(ctx context.Context) (int, error) {
	if r.cfg.Publisher == nil {
		return 0, errors.New("outbox: publisher is required")
	}
	batch, err := r.cfg.Store.ClaimBatch(ctx, r.cfg.BatchSize, r.cfg.LeaseTTL)
	if err != nil {
		return 0, err
	}
	published := 0
	for _, msg := range batch {
		if ctx.Err() != nil {
			return published, ctx.Err()
		}
		if err := r.cfg.Publisher.Publish(ctx, msg); err != nil {
			attempts := msg.Attempts
			dead := attempts >= msg.MaxAttempts
			delay := r.backoffFor(attempts)
			nextAt := time.Now().UTC().Add(delay)
			_ = r.cfg.Store.MarkFailed(ctx, msg.ID, err.Error(), nextAt, dead)
			if dead && r.cfg.OnDeadLetter != nil {
				r.cfg.OnDeadLetter(ctx, msg, err)
			}
			continue
		}
		if err := r.cfg.Store.MarkPublished(ctx, msg.ID); err == nil {
			published++
		}
	}
	return published, nil
}

func (r *Relay) backoffFor(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	d := float64(r.cfg.BaseBackoff) * math.Pow(2, float64(attempts-1))
	if d > float64(r.cfg.MaxBackoff) {
		d = float64(r.cfg.MaxBackoff)
	}
	return time.Duration(d)
}

// Start launches the background polling loop. Call Stop to shut down gracefully.
func (r *Relay) Start(ctx context.Context) {
	r.mu.Lock()
	if r.cancel != nil {
		r.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	r.cancel = cancel
	r.done = done
	r.mu.Unlock()

	go func() {
		defer close(done)
		ticker := time.NewTicker(r.cfg.PollInterval)
		defer ticker.Stop()
		for {
			_, _ = r.ProcessOnce(runCtx)
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// Stop stops the background polling loop and waits for any in-flight batch to finish.
func (r *Relay) Stop(ctx context.Context) error {
	r.mu.Lock()
	cancel := r.cancel
	done := r.done
	r.cancel = nil
	r.done = nil
	r.mu.Unlock()

	if cancel == nil {
		return nil
	}
	cancel()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Module creates a global Forest OutboxModule providing *outbox.Relay and outbox.Store
// in DI, automatically starting the relay on app bootstrap and draining on shutdown.
func Module(relay *Relay) *forest.Module {
	return forest.NewModule("outbox").
		Global().
		Providers(
			forest.Value(relay),
			forest.Value[Store](relay.Store()),
		).
		OnBootstrap(func(ctx context.Context, _ *forest.Container) error {
			relay.Start(context.Background())
			return nil
		}).
		OnShutdown(func(ctx context.Context, _ *forest.Container) error {
			return relay.Stop(ctx)
		})
}

func newOutboxID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "obx_" + hex.EncodeToString(b[:])
}
