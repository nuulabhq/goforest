// Package resilience provides fault-tolerance policies for Forest applications
// (NestJS @nestjs/resilience equivalent): Timeout, Retry with exponential backoff
// and jitter, Circuit Breaker (Closed / Open / Half-Open with count and failure
// ratio thresholds), Bulkhead concurrency isolation, Fallback, and Hedging.
package resilience

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"sync"
	"time"
)

// Sentinel resilience errors.
var (
	ErrTimeout      = errors.New("resilience: operation timed out")
	ErrCircuitOpen  = errors.New("resilience: circuit breaker is open")
	ErrBulkheadFull = errors.New("resilience: bulkhead capacity exceeded")
)

// CircuitOpenError is returned when a CircuitBreaker rejects a call while open.
// Callers may check errors.Is(err, ErrCircuitOpen) or inspect RetryAfter.
type CircuitOpenError struct {
	Name       string
	RetryAfter time.Duration
}

func (e *CircuitOpenError) Error() string {
	if e.Name != "" {
		return fmt.Sprintf("resilience: circuit %q is open (retry after %s)", e.Name, e.RetryAfter.Round(time.Millisecond))
	}
	return fmt.Sprintf("resilience: circuit breaker is open (retry after %s)", e.RetryAfter.Round(time.Millisecond))
}

func (e *CircuitOpenError) Unwrap() error { return ErrCircuitOpen }

/* ───────────────────────── Retry Policy ───────────────────────── */

// RetryConfig configures automatic retries with exponential backoff and optional jitter.
type RetryConfig struct {
	// MaxAttempts is the total number of attempts (including the initial attempt).
	// Default: 3.
	MaxAttempts int
	// BaseDelay is the delay before the first retry (default: 100ms).
	BaseDelay time.Duration
	// MaxDelay caps the exponential backoff delay (default: 5s).
	MaxDelay time.Duration
	// Multiplier scales delay on each retry (default: 2.0).
	Multiplier float64
	// Jitter randomizes backoff between 50% and 100% of the computed delay to avoid thundering herds.
	Jitter bool
	// RetryIf decides whether an error is retryable. When nil, all non-context errors are retried
	// except ErrCircuitOpen and ErrBulkheadFull.
	RetryIf func(err error) bool
	// OnRetry is called before sleeping prior to each retry attempt (attempt is 1-based).
	OnRetry func(attempt int, err error, delay time.Duration)
}

func (c RetryConfig) normalized() RetryConfig {
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = 3
	}
	if c.BaseDelay <= 0 {
		c.BaseDelay = 100 * time.Millisecond
	}
	if c.MaxDelay <= 0 {
		c.MaxDelay = 5 * time.Second
	}
	if c.Multiplier <= 0 {
		c.Multiplier = 2.0
	}
	return c
}

func (c RetryConfig) shouldRetry(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, ErrCircuitOpen) || errors.Is(err, ErrBulkheadFull) {
		return false
	}
	if c.RetryIf != nil {
		return c.RetryIf(err)
	}
	return true
}

func (c RetryConfig) delayFor(attempt int) time.Duration {
	delay := float64(c.BaseDelay) * math.Pow(c.Multiplier, float64(attempt-1))
	if delay > float64(c.MaxDelay) {
		delay = float64(c.MaxDelay)
	}
	if c.Jitter {
		delay = delay * (0.5 + rand.Float64()*0.5)
	}
	return time.Duration(delay)
}

/* ───────────────────────── Circuit Breaker ───────────────────────── */

// CircuitState represents the state of a CircuitBreaker.
type CircuitState string

const (
	StateClosed   CircuitState = "closed"
	StateOpen     CircuitState = "open"
	StateHalfOpen CircuitState = "half_open"
)

// CircuitBreakerConfig configures a stateful CircuitBreaker.
type CircuitBreakerConfig struct {
	Name string
	// FailureThreshold opens the circuit after this many consecutive failures (default: 5).
	FailureThreshold int
	// FailureRatio, when in (0, 1], opens the circuit when failures/requests >= FailureRatio
	// once at least MinimumRequests have been observed in the current window.
	FailureRatio float64
	// MinimumRequests is the minimum sample count before FailureRatio is evaluated (default: 10).
	MinimumRequests int
	// ResetTimeout is how long the circuit stays open before transitioning to HalfOpen (default: 15s).
	ResetTimeout time.Duration
	// HalfOpenMaxRequests is the number of probe successes needed to close the circuit (default: 1).
	HalfOpenMaxRequests int
	// IsFailure classifies whether err counts as a circuit failure (default: err != nil && !context.Canceled).
	IsFailure func(err error) bool
	// OnStateChange is invoked whenever the circuit transitions states.
	OnStateChange func(name string, from, to CircuitState)
}

// CircuitStats snapshots the live state and counters of a CircuitBreaker.
type CircuitStats struct {
	Name                string       `json:"name"`
	State               CircuitState `json:"state"`
	ConsecutiveFailures int          `json:"consecutive_failures"`
	TotalRequests       int64        `json:"total_requests"`
	TotalFailures       int64        `json:"total_failures"`
	TotalSuccesses      int64        `json:"total_successes"`
	OpenedAt            time.Time    `json:"opened_at,omitempty"`
}

// CircuitBreaker protects downstream dependencies by failing fast when errors spike.
type CircuitBreaker struct {
	cfg CircuitBreakerConfig

	mu                  sync.Mutex
	state               CircuitState
	consecutiveFailures int
	windowRequests      int
	windowFailures      int
	halfOpenInFlight    int
	halfOpenSuccesses   int
	openedAt            time.Time
	totalRequests       int64
	totalFailures       int64
	totalSuccesses      int64
	now                 func() time.Time
}

// NewCircuitBreaker creates a stateful CircuitBreaker.
func NewCircuitBreaker(cfg CircuitBreakerConfig) *CircuitBreaker {
	if cfg.FailureThreshold <= 0 && cfg.FailureRatio <= 0 {
		cfg.FailureThreshold = 5
	}
	if cfg.MinimumRequests <= 0 {
		cfg.MinimumRequests = 10
	}
	if cfg.ResetTimeout <= 0 {
		cfg.ResetTimeout = 15 * time.Second
	}
	if cfg.HalfOpenMaxRequests <= 0 {
		cfg.HalfOpenMaxRequests = 1
	}
	return &CircuitBreaker{
		cfg:   cfg,
		state: StateClosed,
		now:   time.Now,
	}
}

// State returns the current state of the circuit breaker.
func (cb *CircuitBreaker) State() CircuitState {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	cb.maybeTransitionLocked()
	return cb.state
}

// Stats returns a point-in-time snapshot of circuit breaker counters.
func (cb *CircuitBreaker) Stats() CircuitStats {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	cb.maybeTransitionLocked()
	return CircuitStats{
		Name:                cb.cfg.Name,
		State:               cb.state,
		ConsecutiveFailures: cb.consecutiveFailures,
		TotalRequests:       cb.totalRequests,
		TotalFailures:       cb.totalFailures,
		TotalSuccesses:      cb.totalSuccesses,
		OpenedAt:            cb.openedAt,
	}
}

// Reset forces the circuit breaker back into the Closed state.
func (cb *CircuitBreaker) Reset() {
	cb.mu.Lock()
	prev := cb.state
	cb.state = StateClosed
	cb.consecutiveFailures = 0
	cb.windowRequests = 0
	cb.windowFailures = 0
	cb.halfOpenInFlight = 0
	cb.halfOpenSuccesses = 0
	cb.openedAt = time.Time{}
	cb.mu.Unlock()
	if prev != StateClosed && cb.cfg.OnStateChange != nil {
		cb.cfg.OnStateChange(cb.cfg.Name, prev, StateClosed)
	}
}

func (cb *CircuitBreaker) maybeTransitionLocked() (CircuitState, CircuitState, bool) {
	if cb.state == StateOpen && cb.now().Sub(cb.openedAt) >= cb.cfg.ResetTimeout {
		cb.state = StateHalfOpen
		cb.halfOpenInFlight = 0
		cb.halfOpenSuccesses = 0
		return StateOpen, StateHalfOpen, true
	}
	return cb.state, cb.state, false
}

func (cb *CircuitBreaker) allow() (func(err error), error) {
	cb.mu.Lock()
	from, to, changed := cb.maybeTransitionLocked()

	switch cb.state {
	case StateOpen:
		retryAfter := cb.cfg.ResetTimeout - cb.now().Sub(cb.openedAt)
		if retryAfter < 0 {
			retryAfter = 0
		}
		cb.mu.Unlock()
		return nil, &CircuitOpenError{Name: cb.cfg.Name, RetryAfter: retryAfter}

	case StateHalfOpen:
		if cb.halfOpenInFlight >= cb.cfg.HalfOpenMaxRequests {
			cb.mu.Unlock()
			return nil, &CircuitOpenError{Name: cb.cfg.Name, RetryAfter: cb.cfg.ResetTimeout}
		}
		cb.halfOpenInFlight++
		cb.totalRequests++
		cb.mu.Unlock()
		if changed && cb.cfg.OnStateChange != nil {
			cb.cfg.OnStateChange(cb.cfg.Name, from, to)
		}
		return cb.finishHalfOpen, nil

	default: // StateClosed
		cb.totalRequests++
		cb.mu.Unlock()
		return cb.finishClosed, nil
	}
}

func (cb *CircuitBreaker) isFailure(err error) bool {
	if err == nil {
		return false
	}
	if cb.cfg.IsFailure != nil {
		return cb.cfg.IsFailure(err)
	}
	return !errors.Is(err, context.Canceled)
}

func (cb *CircuitBreaker) finishClosed(err error) {
	cb.mu.Lock()
	var transitioned bool
	var from, to CircuitState

	if cb.isFailure(err) {
		cb.totalFailures++
		cb.consecutiveFailures++
		cb.windowRequests++
		cb.windowFailures++

		tripCount := cb.cfg.FailureThreshold > 0 && cb.consecutiveFailures >= cb.cfg.FailureThreshold
		tripRatio := cb.cfg.FailureRatio > 0 && cb.windowRequests >= cb.cfg.MinimumRequests &&
			float64(cb.windowFailures)/float64(cb.windowRequests) >= cb.cfg.FailureRatio

		if (tripCount || tripRatio) && cb.state == StateClosed {
			from, to, transitioned = StateClosed, StateOpen, true
			cb.state = StateOpen
			cb.openedAt = cb.now()
		}
	} else {
		cb.totalSuccesses++
		cb.consecutiveFailures = 0
		cb.windowRequests++
	}
	cb.mu.Unlock()

	if transitioned && cb.cfg.OnStateChange != nil {
		cb.cfg.OnStateChange(cb.cfg.Name, from, to)
	}
}

func (cb *CircuitBreaker) finishHalfOpen(err error) {
	cb.mu.Lock()
	if cb.halfOpenInFlight > 0 {
		cb.halfOpenInFlight--
	}
	var transitioned bool
	var from, to CircuitState

	if cb.isFailure(err) {
		cb.totalFailures++
		cb.state = StateOpen
		cb.openedAt = cb.now()
		cb.halfOpenSuccesses = 0
		from, to, transitioned = StateHalfOpen, StateOpen, true
	} else {
		cb.totalSuccesses++
		cb.halfOpenSuccesses++
		if cb.halfOpenSuccesses >= cb.cfg.HalfOpenMaxRequests {
			cb.state = StateClosed
			cb.consecutiveFailures = 0
			cb.windowRequests = 0
			cb.windowFailures = 0
			cb.openedAt = time.Time{}
			from, to, transitioned = StateHalfOpen, StateClosed, true
		}
	}
	cb.mu.Unlock()

	if transitioned && cb.cfg.OnStateChange != nil {
		cb.cfg.OnStateChange(cb.cfg.Name, from, to)
	}
}

/* ───────────────────────── Bulkhead ───────────────────────── */

// BulkheadConfig configures concurrency isolation and optional bounded queueing.
type BulkheadConfig struct {
	// MaxConcurrent limits simultaneous in-flight executions (default: 16).
	MaxConcurrent int
	// MaxQueue bounds how many additional callers may wait for a slot (0 = fail fast immediately).
	MaxQueue int
	// QueueTimeout bounds how long a queued caller waits before receiving ErrBulkheadFull.
	QueueTimeout time.Duration
}

// Bulkhead isolates concurrency so slow dependencies cannot exhaust all server resources.
type Bulkhead struct {
	execSem      chan struct{}
	queueSem     chan struct{}
	queueTimeout time.Duration
}

// NewBulkhead creates a concurrency-limiting Bulkhead.
func NewBulkhead(cfg BulkheadConfig) *Bulkhead {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 16
	}
	b := &Bulkhead{
		execSem:      make(chan struct{}, cfg.MaxConcurrent),
		queueTimeout: cfg.QueueTimeout,
	}
	if cfg.MaxQueue > 0 {
		b.queueSem = make(chan struct{}, cfg.MaxQueue)
	}
	return b
}

func (b *Bulkhead) acquire(ctx context.Context) (func(), error) {
	// Fast path: immediate execution slot available.
	select {
	case b.execSem <- struct{}{}:
		return func() { <-b.execSem }, nil
	default:
	}

	if b.queueSem == nil {
		return nil, ErrBulkheadFull
	}

	// Try to enter the bounded wait queue.
	select {
	case b.queueSem <- struct{}{}:
		defer func() { <-b.queueSem }()
	default:
		return nil, ErrBulkheadFull
	}

	waitCtx := ctx
	var cancel context.CancelFunc
	if b.queueTimeout > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, b.queueTimeout)
		defer cancel()
	}

	select {
	case b.execSem <- struct{}{}:
		return func() { <-b.execSem }, nil
	case <-waitCtx.Done():
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrBulkheadFull
	}
}

/* ───────────────────────── Hedging ───────────────────────── */

// HedgeConfig configures speculative parallel hedging for latency-sensitive read operations.
type HedgeConfig struct {
	// MaxHedges is the number of additional speculative requests launched after Delay (default: 1).
	MaxHedges int
	// Delay is how long to wait before launching the next speculative attempt (default: 100ms).
	Delay time.Duration
}

/* ───────────────────────── Composable Policy Pipeline ───────────────────────── */

// PolicyConfig declaratively configures a composable resilience Policy.
type PolicyConfig struct {
	Name           string
	Timeout        time.Duration
	Retry          *RetryConfig
	CircuitBreaker *CircuitBreakerConfig
	Bulkhead       *BulkheadConfig
	Hedge          *HedgeConfig
}

// Policy composes Bulkhead → Retry/Hedge → CircuitBreaker → Timeout in the
// standard production resilience order.
type Policy struct {
	Name           string
	Timeout        time.Duration
	Retry          *RetryConfig
	CircuitBreaker *CircuitBreaker
	Bulkhead       *Bulkhead
	Hedge          *HedgeConfig
}

// NewPolicy constructs a stateful Policy from PolicyConfig.
func NewPolicy(cfg PolicyConfig) *Policy {
	p := &Policy{
		Name:    cfg.Name,
		Timeout: cfg.Timeout,
		Hedge:   cfg.Hedge,
	}
	if cfg.Retry != nil {
		rc := cfg.Retry.normalized()
		p.Retry = &rc
	}
	if cfg.CircuitBreaker != nil {
		cbCfg := *cfg.CircuitBreaker
		if cbCfg.Name == "" {
			cbCfg.Name = cfg.Name
		}
		p.CircuitBreaker = NewCircuitBreaker(cbCfg)
	}
	if cfg.Bulkhead != nil {
		p.Bulkhead = NewBulkhead(*cfg.Bulkhead)
	}
	return p
}

// Execute runs fn through policy (Bulkhead -> Retry / Hedge -> CircuitBreaker -> Timeout).
func Execute[T any](ctx context.Context, p *Policy, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	if p == nil {
		return fn(ctx)
	}

	if p.Bulkhead != nil {
		release, err := p.Bulkhead.acquire(ctx)
		if err != nil {
			return zero, err
		}
		defer release()
	}

	attemptOnce := func(attemptCtx context.Context) (T, error) {
		var doneCB func(error)
		if p.CircuitBreaker != nil {
			var err error
			doneCB, err = p.CircuitBreaker.allow()
			if err != nil {
				return zero, err
			}
		}

		res, err := runWithTimeout(attemptCtx, p.Timeout, fn)
		if doneCB != nil {
			doneCB(err)
		}
		return res, err
	}

	if p.Hedge != nil && p.Hedge.MaxHedges > 0 {
		return executeHedged(ctx, *p.Hedge, attemptOnce)
	}

	if p.Retry == nil {
		return attemptOnce(ctx)
	}

	rc := p.Retry.normalized()
	var lastErr error
	for attempt := 1; attempt <= rc.MaxAttempts; attempt++ {
		res, err := attemptOnce(ctx)
		if err == nil {
			return res, nil
		}
		lastErr = err
		if attempt == rc.MaxAttempts || !rc.shouldRetry(err) {
			break
		}
		delay := rc.delayFor(attempt)
		if rc.OnRetry != nil {
			rc.OnRetry(attempt, err, delay)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return zero, ctx.Err()
		case <-timer.C:
		}
	}
	return zero, lastErr
}

// ExecuteWithFallback runs fn through policy and invokes fallback if Execute fails.
func ExecuteWithFallback[T any](
	ctx context.Context,
	p *Policy,
	fn func(context.Context) (T, error),
	fallback func(context.Context, error) (T, error),
) (T, error) {
	res, err := Execute(ctx, p, fn)
	if err != nil && fallback != nil {
		return fallback(ctx, err)
	}
	return res, err
}

func runWithTimeout[T any](ctx context.Context, timeout time.Duration, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	if timeout <= 0 {
		return fn(ctx)
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	type outcome struct {
		val T
		err error
	}
	ch := make(chan outcome, 1)
	go func() {
		v, err := fn(tctx)
		ch <- outcome{val: v, err: err}
	}()

	select {
	case out := <-ch:
		if out.err != nil && errors.Is(tctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return zero, fmt.Errorf("%w after %s: %v", ErrTimeout, timeout, out.err)
		}
		return out.val, out.err
	case <-tctx.Done():
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		return zero, fmt.Errorf("%w after %s", ErrTimeout, timeout)
	}
}

func executeHedged[T any](ctx context.Context, cfg HedgeConfig, attempt func(context.Context) (T, error)) (T, error) {
	var zero T
	delay := cfg.Delay
	if delay <= 0 {
		delay = 100 * time.Millisecond
	}
	totalAttempts := cfg.MaxHedges + 1

	hctx, cancelAll := context.WithCancel(ctx)
	defer cancelAll()

	type result struct {
		val T
		err error
	}
	ch := make(chan result, totalAttempts)
	launch := func() {
		go func() {
			v, err := attempt(hctx)
			ch <- result{val: v, err: err}
		}()
	}

	launched := 1
	completed := 0
	var lastErr error
	launch()

	timer := time.NewTimer(delay)
	defer timer.Stop()

	for completed < totalAttempts {
		select {
		case res := <-ch:
			completed++
			if res.err == nil {
				cancelAll()
				return res.val, nil
			}
			lastErr = res.err
			if launched < totalAttempts {
				launched++
				launch()
				timer.Reset(delay)
			}
		case <-timer.C:
			if launched < totalAttempts {
				launched++
				launch()
				if launched < totalAttempts {
					timer.Reset(delay)
				}
			}
		case <-ctx.Done():
			cancelAll()
			return zero, ctx.Err()
		}
	}
	return zero, lastErr
}

/* ───────────────────────── Named Preset Registry ───────────────────────── */

// Config configures resilience.Module with global defaults and named presets.
type Config struct {
	Defaults *PolicyConfig
	Presets  map[string]PolicyConfig
}

// Registry stores named resilience policies (including stateful CircuitBreakers
// and Bulkheads) shared across controllers, services, and workers via Forest DI.
type Registry struct {
	mu       sync.RWMutex
	defaults *PolicyConfig
	policies map[string]*Policy
}

// NewRegistry builds a Registry from Config.
func NewRegistry(cfg Config) *Registry {
	r := &Registry{
		defaults: cfg.Defaults,
		policies: make(map[string]*Policy, len(cfg.Presets)+1),
	}
	if cfg.Defaults != nil {
		d := *cfg.Defaults
		if d.Name == "" {
			d.Name = "default"
		}
		r.policies["default"] = NewPolicy(d)
	}
	for name, pc := range cfg.Presets {
		merged := mergePolicyConfigs(cfg.Defaults, pc)
		if merged.Name == "" {
			merged.Name = name
		}
		r.policies[name] = NewPolicy(merged)
	}
	return r
}

func mergePolicyConfigs(defaults *PolicyConfig, override PolicyConfig) PolicyConfig {
	if defaults == nil {
		return override
	}
	out := override
	if out.Timeout == 0 {
		out.Timeout = defaults.Timeout
	}
	if out.Retry == nil && defaults.Retry != nil {
		rc := *defaults.Retry
		out.Retry = &rc
	}
	if out.CircuitBreaker == nil && defaults.CircuitBreaker != nil {
		cb := *defaults.CircuitBreaker
		out.CircuitBreaker = &cb
	}
	if out.Bulkhead == nil && defaults.Bulkhead != nil {
		bh := *defaults.Bulkhead
		out.Bulkhead = &bh
	}
	if out.Hedge == nil && defaults.Hedge != nil {
		h := *defaults.Hedge
		out.Hedge = &h
	}
	return out
}

// Register adds or replaces a named resilience Policy in the registry.
func (r *Registry) Register(name string, p *Policy) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p.Name == "" {
		p.Name = name
	}
	r.policies[name] = p
}

// Get retrieves a named Policy (or "default" when name is "").
func (r *Registry) Get(name string) (*Policy, bool) {
	if name == "" {
		name = "default"
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.policies[name]
	return p, ok
}

// MustGet retrieves a named Policy or panics if not registered.
func (r *Registry) MustGet(name string) *Policy {
	p, ok := r.Get(name)
	if !ok {
		panic(fmt.Sprintf("resilience: preset %q not found", name))
	}
	return p
}

// CircuitStats returns live stats for every circuit breaker in the registry.
func (r *Registry) CircuitStats() map[string]CircuitStats {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]CircuitStats)
	for name, p := range r.policies {
		if p != nil && p.CircuitBreaker != nil {
			out[name] = p.CircuitBreaker.Stats()
		}
	}
	return out
}
