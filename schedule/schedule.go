// Package schedule provides Forest's general-purpose task scheduler
// (NestJS @nestjs/schedule equivalent): Cron expressions, fixed Intervals (Every),
// one-shot Timeouts (After), overlap prevention (WithoutOverlapping), pause/resume,
// distributed tracing spans, and graceful shutdown via schedule.Module().
package schedule

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/workflow"
)

// TaskFunc is the signature for scheduled background functions.
type TaskFunc func(ctx context.Context) error

// JobOption configures a scheduled task.
type JobOption func(*job)

// WithoutOverlapping skips a scheduled tick if the previous execution is still running.
func WithoutOverlapping() JobOption {
	return func(j *job) { j.noOverlap = true }
}

// JobInfo summarizes a registered scheduled job for introspection.
type JobInfo struct {
	Name      string    `json:"name"`
	Kind      string    `json:"kind"` // "cron" | "interval" | "timeout"
	Spec      string    `json:"spec"`
	Paused    bool      `json:"paused"`
	Running   bool      `json:"running"`
	RunCount  int64     `json:"run_count"`
	LastRunAt time.Time `json:"last_run_at,omitzero"`
	NextRunAt time.Time `json:"next_run_at,omitzero"`
	LastError string    `json:"last_error,omitempty"`
}

type job struct {
	name      string
	kind      string
	spec      string
	fn        TaskFunc
	cronExpr  *workflow.CronExpression
	interval  time.Duration
	delay     time.Duration
	noOverlap bool

	mu        sync.Mutex
	paused    bool
	done      bool
	running   atomic.Bool
	runCount  atomic.Int64
	lastRunAt time.Time
	nextRunAt time.Time
	lastErr   string
}

// Scheduler executes cron jobs, fixed intervals, and one-shot timeouts.
type Scheduler struct {
	mu      sync.RWMutex
	jobs    map[string]*job
	logger  *slog.Logger
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	started bool
}

// New creates a new Scheduler.
func New(logger ...*slog.Logger) *Scheduler {
	l := slog.Default()
	if len(logger) > 0 && logger[0] != nil {
		l = logger[0]
	}
	return &Scheduler{
		jobs:   make(map[string]*job),
		logger: l,
	}
}

// Cron registers a cron-scheduled task (standard 5-field cron or "@every 5s").
func (s *Scheduler) Cron(name, expr string, fn TaskFunc, opts ...JobOption) error {
	parsed, err := workflow.ParseCron(expr)
	if err != nil {
		return fmt.Errorf("schedule: invalid cron %q for %q: %w", expr, name, err)
	}
	j := &job{
		name:      name,
		kind:      "cron",
		spec:      expr,
		fn:        fn,
		cronExpr:  parsed,
		nextRunAt: parsed.Next(time.Now()),
	}
	for _, o := range opts {
		if o != nil {
			o(j)
		}
	}
	s.mu.Lock()
	s.jobs[name] = j
	s.mu.Unlock()
	return nil
}

// Every registers a fixed-interval recurring task (NestJS @Interval equivalent).
func (s *Scheduler) Every(name string, interval time.Duration, fn TaskFunc, opts ...JobOption) error {
	if interval <= 0 {
		return fmt.Errorf("schedule: interval for %q must be > 0", name)
	}
	j := &job{
		name:      name,
		kind:      "interval",
		spec:      interval.String(),
		fn:        fn,
		interval:  interval,
		nextRunAt: time.Now().Add(interval),
	}
	for _, o := range opts {
		if o != nil {
			o(j)
		}
	}
	s.mu.Lock()
	s.jobs[name] = j
	s.mu.Unlock()
	return nil
}

// After registers a one-shot delayed task (NestJS @Timeout equivalent).
func (s *Scheduler) After(name string, delay time.Duration, fn TaskFunc) error {
	if delay < 0 {
		delay = 0
	}
	j := &job{
		name:      name,
		kind:      "timeout",
		spec:      delay.String(),
		fn:        fn,
		delay:     delay,
		nextRunAt: time.Now().Add(delay),
	}
	s.mu.Lock()
	s.jobs[name] = j
	s.mu.Unlock()
	return nil
}

// Pause temporarily disables a named job.
func (s *Scheduler) Pause(name string) {
	s.mu.RLock()
	j := s.jobs[name]
	s.mu.RUnlock()
	if j != nil {
		j.mu.Lock()
		j.paused = true
		j.mu.Unlock()
	}
}

// Resume re-enables a paused job.
func (s *Scheduler) Resume(name string) {
	s.mu.RLock()
	j := s.jobs[name]
	s.mu.RUnlock()
	if j != nil {
		j.mu.Lock()
		j.paused = false
		if j.cronExpr != nil {
			j.nextRunAt = j.cronExpr.Next(time.Now())
		} else if j.interval > 0 {
			j.nextRunAt = time.Now().Add(j.interval)
		}
		j.mu.Unlock()
	}
}

// Remove deletes a job from the scheduler.
func (s *Scheduler) Remove(name string) {
	s.mu.Lock()
	delete(s.jobs, name)
	s.mu.Unlock()
}

// RunNow triggers a registered job immediately in the caller's context.
func (s *Scheduler) RunNow(ctx context.Context, name string) error {
	s.mu.RLock()
	j, ok := s.jobs[name]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("schedule: job %q not found", name)
	}
	return s.execJob(ctx, j)
}

// List returns snapshots of all registered jobs.
func (s *Scheduler) List() []JobInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]JobInfo, 0, len(s.jobs))
	for _, j := range s.jobs {
		j.mu.Lock()
		out = append(out, JobInfo{
			Name:      j.name,
			Kind:      j.kind,
			Spec:      j.spec,
			Paused:    j.paused,
			Running:   j.running.Load(),
			RunCount:  j.runCount.Load(),
			LastRunAt: j.lastRunAt,
			NextRunAt: j.nextRunAt,
			LastError: j.lastErr,
		})
		j.mu.Unlock()
	}
	return out
}

// Start begins running due jobs in the background until Stop or ctx cancellation.
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case now := <-ticker.C:
				s.tick(runCtx, now)
			}
		}
	}()
}

// Stop halts the scheduler loop and waits for active tasks to finish.
func (s *Scheduler) Stop(ctx context.Context) error {
	s.mu.Lock()
	cancel := s.cancel
	s.started = false
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	if ctx == nil {
		<-done
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Scheduler) tick(ctx context.Context, now time.Time) {
	s.mu.RLock()
	list := make([]*job, 0, len(s.jobs))
	for _, j := range s.jobs {
		list = append(list, j)
	}
	s.mu.RUnlock()

	for _, j := range list {
		j.mu.Lock()
		if j.paused || j.done || j.nextRunAt.IsZero() || now.Before(j.nextRunAt) {
			j.mu.Unlock()
			continue
		}
		if j.noOverlap && j.running.Load() {
			// Advance next schedule without running concurrently
			j.advanceLocked(now)
			j.mu.Unlock()
			continue
		}
		j.advanceLocked(now)
		j.mu.Unlock()

		s.wg.Add(1)
		go func(target *job) {
			defer s.wg.Done()
			_ = s.execJob(ctx, target)
		}(j)
	}
}

func (j *job) advanceLocked(now time.Time) {
	switch j.kind {
	case "cron":
		j.nextRunAt = j.cronExpr.Next(now)
	case "interval":
		j.nextRunAt = now.Add(j.interval)
	case "timeout":
		j.done = true
		j.nextRunAt = time.Time{}
	}
}

func (s *Scheduler) execJob(ctx context.Context, j *job) error {
	if j.noOverlap && !j.running.CompareAndSwap(false, true) {
		return nil
	}
	if !j.noOverlap {
		j.running.Store(true)
	}
	defer j.running.Store(false)

	runCtx, sp := trace.Start(ctx, trace.KindInternal, "schedule."+j.name,
		trace.WithAttrs(map[string]any{"schedule.kind": j.kind, "schedule.spec": j.spec}),
	)
	err := j.fn(runCtx)
	sp.End(err)

	j.runCount.Add(1)
	j.mu.Lock()
	j.lastRunAt = time.Now().UTC()
	if err != nil {
		j.lastErr = err.Error()
		if s.logger != nil {
			s.logger.Error("scheduled task failed", "job", j.name, "error", err)
		}
	} else {
		j.lastErr = ""
	}
	j.mu.Unlock()
	return err
}

// Module registers a global *schedule.Scheduler in Forest DI, starts it on
// OnAppBootstrap, and drains active tasks cleanly on OnModuleDestroy.
func Module(configure ...func(s *Scheduler) error) *forest.Module {
	sched := New()
	return forest.NewModule("schedule").
		Global().
		Providers(forest.Value(sched)).
		OnInit(func(_ context.Context, _ *forest.Container) error {
			for _, fn := range configure {
				if fn != nil {
					if err := fn(sched); err != nil {
						return err
					}
				}
			}
			return nil
		}).
		OnBootstrap(func(ctx context.Context, _ *forest.Container) error {
			sched.Start(ctx)
			return nil
		}).
		OnDestroy(func(ctx context.Context, _ *forest.Container) error {
			return sched.Stop(ctx)
		})
}
