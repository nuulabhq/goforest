// Package lock provides distributed locking with monotonic fencing tokens,
// automatic lease renewal watchdogs, lease-loss context cancellation
// (AbortSignal equivalent), and scheduled job coordination (`OnOneInstance` /
// `WithoutOverlapping`) across Memory, Redis, and SQL/PostgreSQL backends
// (NestJS @nestjs/locks equivalent).
package lock

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nuulabhq/goforest"
)

// Common distributed lock errors.
var (
	ErrNotAcquired = errors.New("lock: could not acquire lock")
	ErrLeaseLost   = errors.New("lock: lease expired or lost")
)

// Store is the pluggable distributed lock backend (Memory, Redis, SQL, Postgres Advisory).
type Store interface {
	// Acquire attempts to acquire key under owner token for ttl, returning a
	// monotonically increasing fencing token on success.
	Acquire(ctx context.Context, key, owner string, ttl time.Duration) (fencingToken uint64, ok bool, err error)
	// Extend refreshes key's TTL only if still held by owner. Returns false if lost.
	Extend(ctx context.Context, key, owner string, ttl time.Duration) (ok bool, err error)
	// Release deletes key only if still held by owner.
	Release(ctx context.Context, key, owner string) error
}

// AcquireOptions controls lock acquisition, retry wait, and background lease renewal.
type AcquireOptions struct {
	// TTL is the initial lease duration (default: 30s).
	TTL time.Duration
	// Wait is how long to retry with backoff if the lock is currently held (0 = fail fast).
	Wait time.Duration
	// RetryInterval is the initial retry delay when Wait > 0 (default: 25ms).
	RetryInterval time.Duration
	// AutoRenew runs a background watchdog renewing the lease every TTL/3 while held.
	// If renewal fails (e.g. network partition), Lease.Context() is cancelled immediately.
	AutoRenew bool
}

// Option customizes AcquireOptions.
type Option func(*AcquireOptions)

// WithTTL sets the lock lease duration.
func WithTTL(d time.Duration) Option { return func(o *AcquireOptions) { o.TTL = d } }

// WithWait retries acquiring the lock for up to d before returning ErrNotAcquired.
func WithWait(d time.Duration) Option { return func(o *AcquireOptions) { o.Wait = d } }

// WithRetryInterval sets the base retry delay while waiting.
func WithRetryInterval(d time.Duration) Option { return func(o *AcquireOptions) { o.RetryInterval = d } }

// WithAutoRenew enables the background lease renewal watchdog (and lease-loss cancellation).
func WithAutoRenew(enabled bool) Option { return func(o *AcquireOptions) { o.AutoRenew = enabled } }

// Lease represents an actively held distributed lock.
type Lease struct {
	store   Store
	key     string
	owner   string
	fencing uint64
	ttl     time.Duration

	ctx      context.Context
	cancel   context.CancelCauseFunc
	stopCh   chan struct{}
	doneCh   chan struct{}
	mu       sync.Mutex
	released bool
}

// Key returns the locked resource key.
func (l *Lease) Key() string { return l.key }

// Owner returns the crypto-random owner token holding this lease.
func (l *Lease) Owner() string { return l.owner }

// FencingToken returns the monotonically increasing fencing token issued when
// this lease was acquired. Pass it to downstream storage writes so stale lock
// holders can be rejected safely.
func (l *Lease) FencingToken() uint64 { return l.fencing }

// Context returns a context bound to this lease. When WithAutoRenew(true) is
// enabled and lease renewal fails, this context is cancelled immediately with
// ErrLeaseLost (NestJS AbortSignal equivalent).
func (l *Lease) Context() context.Context { return l.ctx }

// Extend manually extends the lease TTL.
func (l *Lease) Extend(ctx context.Context, ttl time.Duration) error {
	l.mu.Lock()
	if l.released {
		l.mu.Unlock()
		return ErrLeaseLost
	}
	l.mu.Unlock()

	if ttl <= 0 {
		ttl = l.ttl
	}
	ok, err := l.store.Extend(ctx, l.key, l.owner, ttl)
	if err != nil {
		return err
	}
	if !ok {
		l.cancel(ErrLeaseLost)
		return ErrLeaseLost
	}
	return nil
}

// Release stops any renewal watchdog and releases the lock in the backend store.
func (l *Lease) Release(ctx context.Context) error {
	l.mu.Lock()
	if l.released {
		l.mu.Unlock()
		return nil
	}
	l.released = true
	stopCh := l.stopCh
	doneCh := l.doneCh
	l.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
		<-doneCh
	}
	l.cancel(nil)
	if ctx == nil {
		ctx = context.Background()
	}
	return l.store.Release(ctx, l.key, l.owner)
}

func (l *Lease) startWatchdog() {
	interval := l.ttl / 3
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	l.stopCh = make(chan struct{})
	l.doneCh = make(chan struct{})

	go func() {
		defer close(l.doneCh)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-l.stopCh:
				return
			case <-l.ctx.Done():
				return
			case <-ticker.C:
				renewCtx, cancel := context.WithTimeout(context.Background(), interval)
				ok, err := l.store.Extend(renewCtx, l.key, l.owner, l.ttl)
				cancel()
				if err != nil || !ok {
					l.cancel(ErrLeaseLost)
					return
				}
			}
		}
	}()
}

// Manager coordinates distributed lock acquisition, fencing tokens, watchdogs,
// and scheduled job execution.
type Manager struct {
	store Store
}

// NewManager creates a Manager backed by store (defaults to NewMemoryStore()).
func NewManager(store Store) *Manager {
	if store == nil {
		store = NewMemoryStore()
	}
	return &Manager{store: store}
}

// Store returns the underlying Store.
func (m *Manager) Store() Store { return m.store }

// Acquire acquires a distributed lock on key.
func (m *Manager) Acquire(ctx context.Context, key string, opts ...Option) (*Lease, error) {
	if key == "" {
		return nil, errors.New("lock: key is required")
	}
	cfg := AcquireOptions{
		TTL:           30 * time.Second,
		RetryInterval: 25 * time.Millisecond,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.TTL <= 0 {
		cfg.TTL = 30 * time.Second
	}
	if cfg.RetryInterval <= 0 {
		cfg.RetryInterval = 25 * time.Millisecond
	}

	owner := newOwnerToken()
	deadline := time.Now().Add(cfg.Wait)
	delay := cfg.RetryInterval

	for {
		fencing, ok, err := m.store.Acquire(ctx, key, owner, cfg.TTL)
		if err != nil {
			return nil, err
		}
		if ok {
			leaseCtx, cancel := context.WithCancelCause(ctx)
			lease := &Lease{
				store:   m.store,
				key:     key,
				owner:   owner,
				fencing: fencing,
				ttl:     cfg.TTL,
				ctx:     leaseCtx,
				cancel:  cancel,
			}
			if cfg.AutoRenew {
				lease.startWatchdog()
			}
			return lease, nil
		}
		if cfg.Wait <= 0 || !time.Now().Before(deadline) {
			return nil, ErrNotAcquired
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		delay *= 2
		if delay > 500*time.Millisecond {
			delay = 500 * time.Millisecond
		}
	}
}

// WithLock acquires key, executes fn with the active *Lease (whose Lease.Context()
// cancels if AutoRenew loses the lease), and always releases the lock on return.
func (m *Manager) WithLock(ctx context.Context, key string, fn func(ctx context.Context, lease *Lease) error, opts ...Option) error {
	lease, err := m.Acquire(ctx, key, opts...)
	if err != nil {
		return err
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = lease.Release(releaseCtx)
	}()
	return fn(lease.Context(), lease)
}

/* ───────────────────────── Scheduled Job & HTTP Helpers ───────────────────────── */

// OnOneInstance wraps a scheduled/cron task so only ONE horizontally scaled
// instance executes it per trigger window (NestJS @OnOneInstance() equivalent).
// If another instance already holds the lock, this call skips silently and returns nil.
func OnOneInstance(mgr *Manager, jobKey string, fn func(ctx context.Context) error, opts ...Option) func(context.Context) error {
	baseOpts := append([]Option{WithTTL(30 * time.Second), WithAutoRenew(true)}, opts...)
	return func(ctx context.Context) error {
		lease, err := mgr.Acquire(ctx, "cron:"+jobKey, baseOpts...)
		if errors.Is(err, ErrNotAcquired) {
			return nil // Another instance is already running this job.
		}
		if err != nil {
			return err
		}
		defer func() {
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = lease.Release(rctx)
		}()
		return fn(lease.Context())
	}
}

// WithoutOverlapping wraps a recurring task so overlapping ticks never run
// concurrently on the same instance or across a cluster (NestJS @WithoutOverlapping() equivalent).
// Uses both a fast local atomic guard and the distributed lock when mgr != nil.
func WithoutOverlapping(mgr *Manager, jobKey string, fn func(ctx context.Context) error, opts ...Option) func(context.Context) error {
	var localMu sync.Mutex
	running := false

	wrapped := fn
	if mgr != nil {
		wrapped = OnOneInstance(mgr, jobKey, fn, opts...)
	}

	return func(ctx context.Context) error {
		localMu.Lock()
		if running {
			localMu.Unlock()
			return nil
		}
		running = true
		localMu.Unlock()
		defer func() {
			localMu.Lock()
			running = false
			localMu.Unlock()
		}()
		return wrapped(ctx)
	}
}

// Interceptor protects a Forest HTTP route with a distributed lock keyed by keyFn.
// If the lock cannot be acquired, returns 409 Conflict.
func Interceptor(mgr *Manager, keyFn func(ctx *forest.Ctx) string, opts ...Option) forest.Interceptor {
	return forest.InterceptorFunc(func(ctx *forest.Ctx, next forest.HandlerFunc) error {
		if mgr == nil || keyFn == nil {
			return next(ctx)
		}
		key := keyFn(ctx)
		if key == "" {
			return next(ctx)
		}
		err := mgr.WithLock(ctx.Context(), key, func(_ context.Context, lease *Lease) error {
			ctx.Set("lock.fencing_token", lease.FencingToken())
			ctx.Set("lock.key", lease.Key())
			return next(ctx)
		}, opts...)
		if errors.Is(err, ErrNotAcquired) {
			return forest.Conflict("resource %q is currently locked", key)
		}
		return err
	})
}

// Module creates a global Forest LockModule providing *lock.Manager and lock.Store in DI.
func Module(store Store) *forest.Module {
	mgr := NewManager(store)
	return forest.NewModule("lock").
		Global().
		Providers(
			forest.Value(mgr),
			forest.Value[Store](mgr.Store()),
		)
}

func newOwnerToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("owner-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
