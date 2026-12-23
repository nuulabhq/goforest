package schedule_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
	"github.com/nuulabhq/goforest/schedule"
)

func TestSchedulerEveryAfterWithoutOverlappingAndModule(t *testing.T) {
	var intervalHits atomic.Int32
	var timeoutHits atomic.Int32
	var activeConcurrent atomic.Int32
	var overlapDetected atomic.Bool

	app := forest.New([]*forest.Module{
		schedule.Module(func(s *schedule.Scheduler) error {
			if err := s.Every("heartbeat", 25*time.Millisecond, func(_ context.Context) error {
				if activeConcurrent.Add(1) > 1 {
					overlapDetected.Store(true)
				}
				time.Sleep(40 * time.Millisecond) // slower than 25ms interval -> WithoutOverlapping must skip!
				activeConcurrent.Add(-1)
				intervalHits.Add(1)
				return nil
			}, schedule.WithoutOverlapping()); err != nil {
				return err
			}
			if err := s.After("warmup", 20*time.Millisecond, func(_ context.Context) error {
				timeoutHits.Add(1)
				return nil
			}); err != nil {
				return err
			}
			return s.Cron("nightly", "0 2 * * *", func(_ context.Context) error { return nil })
		}),
	})

	if err := app.Bootstrap(context.Background()); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	defer app.Close(context.Background())

	e2e.Eventually(t, 2*time.Second, 15*time.Millisecond, func() error {
		if intervalHits.Load() < 2 || timeoutHits.Load() != 1 {
			return fmt.Errorf("interval=%d timeout=%d", intervalHits.Load(), timeoutHits.Load())
		}
		return nil
	})

	if overlapDetected.Load() {
		t.Fatalf("WithoutOverlapping failed: detected concurrent overlap")
	}

	sched := forest.MustResolve[*schedule.Scheduler](app.Container())
	if len(sched.List()) != 3 {
		t.Fatalf("expected 3 registered jobs, got %d", len(sched.List()))
	}
	if err := sched.RunNow(context.Background(), "nightly"); err != nil {
		t.Fatalf("RunNow nightly: %v", err)
	}
}
