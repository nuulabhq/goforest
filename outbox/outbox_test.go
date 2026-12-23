package outbox_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/outbox"
)

func TestOutboxRelayRetryDeadLetterReplayAndModule(t *testing.T) {
	ctx := context.Background()
	store := outbox.NewMemoryStore()

	var mu sync.Mutex
	var published []string
	var failTopic atomic.Bool
	failTopic.Store(true)

	deadCount := atomic.Int32{}
	relay := outbox.NewRelay(outbox.RelayConfig{
		Store:        store,
		BatchSize:    10,
		PollInterval: 10 * time.Millisecond,
		BaseBackoff:  5 * time.Millisecond,
		MaxBackoff:   20 * time.Millisecond,
		Publisher: outbox.PublisherFunc(func(_ context.Context, msg *outbox.Message) error {
			if msg.Topic == "flaky.event" && failTopic.Load() {
				return errors.New("broker unavailable")
			}
			mu.Lock()
			published = append(published, msg.Topic+":"+msg.Key)
			mu.Unlock()
			return nil
		}),
		OnDeadLetter: func(_ context.Context, _ *outbox.Message, _ error) {
			deadCount.Add(1)
		},
	})

	// Enqueue one good event and one failing event (max 2 attempts)
	m1, err := outbox.NewMessage("order.created", map[string]any{"id": "ord_1"}, outbox.WithKey("ord_1"))
	if err != nil {
		t.Fatalf("NewMessage: %v", err)
	}
	m2, err := outbox.NewMessage("flaky.event", map[string]any{"id": "ord_2"}, outbox.WithKey("ord_2"), outbox.WithMaxAttempts(2))
	if err != nil {
		t.Fatalf("NewMessage flaky: %v", err)
	}
	_ = store.Enqueue(ctx, m1)
	_ = store.Enqueue(ctx, m2)

	// Pass 1: m1 publishes, m2 fails attempt 1/2
	n, err := relay.ProcessOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("ProcessOnce #1: n=%d err=%v", n, err)
	}
	time.Sleep(10 * time.Millisecond)

	// Pass 2: m2 fails attempt 2/2 -> moved to Dead-Letter Queue
	_, _ = relay.ProcessOnce(ctx)
	if deadCount.Load() != 1 {
		t.Fatalf("expected 1 dead-letter callback, got %d", deadCount.Load())
	}
	dead, err := store.ListDead(ctx, 10)
	if err != nil || len(dead) != 1 || dead[0].ID != m2.ID {
		t.Fatalf("expected m2 in DLQ, got err=%v dead=%+v", err, dead)
	}

	// Broker recovers -> ReplayDead + ProcessOnce succeeds!
	failTopic.Store(false)
	if err := store.ReplayDead(ctx, m2.ID); err != nil {
		t.Fatalf("ReplayDead: %v", err)
	}
	n, err = relay.ProcessOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("ProcessOnce after ReplayDead: n=%d err=%v", n, err)
	}
	mu.Lock()
	if len(published) != 2 {
		t.Fatalf("expected 2 published messages, got %v", published)
	}
	mu.Unlock()

	// Verify Forest DI Module starts and stops Relay cleanly
	app, err := forest.CreateApplicationContext(ctx, []*forest.Module{outbox.Module(relay)})
	if err != nil {
		t.Fatalf("CreateApplicationContext with outbox.Module: %v", err)
	}
	if err := app.Close(ctx); err != nil {
		t.Fatalf("app.Close: %v", err)
	}
}

func TestIdempotentConsumerInbox(t *testing.T) {
	ctx := context.Background()
	inbox := outbox.NewInbox(outbox.NewMemoryInboxStore())
	sideEffects := 0

	// 1. Failed handler releases inbox marker so broker redelivery retries!
	ran, err := inbox.ProcessOnce(ctx, "billing-worker", "evt_100", func(context.Context) error {
		return errors.New("temporary DB blip")
	})
	if err == nil || ran {
		t.Fatalf("expected failure and ran=false, got ran=%v err=%v", ran, err)
	}

	// 2. Retry succeeds and records message ID
	ran, err = inbox.ProcessOnce(ctx, "billing-worker", "evt_100", func(context.Context) error {
		sideEffects++
		return nil
	})
	if err != nil || !ran || sideEffects != 1 {
		t.Fatalf("expected successful processing, got ran=%v err=%v effects=%d", ran, err, sideEffects)
	}

	// 3. Duplicate redelivery is skipped cleanly (sideEffects remains 1)
	ran, err = inbox.ProcessOnce(ctx, "billing-worker", "evt_100", func(context.Context) error {
		sideEffects++
		return nil
	})
	if err != nil || ran || sideEffects != 1 {
		t.Fatalf("duplicate should be skipped: ran=%v err=%v effects=%d", ran, err, sideEffects)
	}

	// 4. Different consumer group still processes evt_100 independently
	ran, err = inbox.ProcessOnce(ctx, "analytics-worker", "evt_100", func(context.Context) error {
		sideEffects++
		return nil
	})
	if err != nil || !ran || sideEffects != 2 {
		t.Fatalf("other consumer should process evt_100: ran=%v err=%v effects=%d", ran, err, sideEffects)
	}
}
