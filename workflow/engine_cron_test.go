package workflow_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/workflow"
)

func TestParseCron_InvalidStepAndRange(t *testing.T) {
	invalid := []string{
		"*/0 * * * *",
		"*/-2 * * * *",
		"10-5 * * * *",
		"0-99 * * * *",
	}

	for _, expr := range invalid {
		if _, err := workflow.ParseCron(expr); err == nil {
			t.Fatalf("expected error for invalid cron expression %q, got nil", expr)
		}
	}
}

func TestEngine_ConcurrentExecuteAndSignalCancel(t *testing.T) {
	engine := workflow.NewEngine(nil)
	wf := workflow.New("concurrent-wf").
		Step("step1", func(ctx context.Context, state *workflow.State) (any, error) {
			return "ok", nil
		}).
		Compensate(func(ctx context.Context, state *workflow.State) error {
			return nil
		}).
		Then().
		Checkpoint("cp1").
		Build()

	engine.Register(wf)

	var wg sync.WaitGroup
	ids := make([]string, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			state, err := engine.Execute(context.Background(), wf, map[string]any{"i": idx})
			if err != nil {
				t.Errorf("Execute failed: %v", err)
				return
			}
			ids[idx] = state.ID
		}(i)
	}
	wg.Wait()

	seen := make(map[string]bool)
	for _, id := range ids {
		if id == "" {
			t.Fatal("empty workflow state ID")
		}
		if seen[id] {
			t.Fatalf("duplicate workflow state ID: %s", id)
		}
		seen[id] = true
	}

	// Verify cancelled signal waiter returns context error cleanly
	sm := workflow.NewSignalManager()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	if _, err := sm.Wait(ctx, "sig"); err != context.DeadlineExceeded {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	sm.Send("sig", "payload")
}
