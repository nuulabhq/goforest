// Package events provides an in-process typed EventEmitter / PubSub bus for
// Forest modules (NestJS EventEmitterModule style).
package events

import (
	"context"
	"strings"
	"sync"

	"github.com/nuulabhq/goforest"
)

// Event carries a topic name and typed payload.
type Event struct {
	Topic   string
	Payload any
}

// Listener handles an emitted event.
type Listener func(ctx context.Context, evt Event) error

type subscription struct {
	id      uint64
	pattern string
	async   bool
	fn      Listener
}

// Bus dispatches events synchronously or asynchronously to matching subscribers.
// Supports exact topics ("user.created") and prefix wildcards ("user.*", "*").
type Bus struct {
	mu     sync.RWMutex
	nextID uint64
	subs   []subscription
	wg     sync.WaitGroup
}

// New creates a new event Bus.
func New() *Bus {
	return &Bus{}
}

// On subscribes a synchronous listener to a topic pattern. Returns an unsubscribe func.
func (b *Bus) On(pattern string, fn Listener) func() {
	return b.add(pattern, false, fn)
}

// OnAsync subscribes an asynchronous listener executed in a tracked goroutine.
func (b *Bus) OnAsync(pattern string, fn Listener) func() {
	return b.add(pattern, true, fn)
}

// OnTyped subscribes a type-safe listener for payload type T.
func OnTyped[T any](b *Bus, pattern string, fn func(ctx context.Context, payload T) error) func() {
	return b.On(pattern, func(ctx context.Context, evt Event) error {
		if typed, ok := evt.Payload.(T); ok {
			return fn(ctx, typed)
		}
		return nil
	})
}

func (b *Bus) add(pattern string, async bool, fn Listener) func() {
	b.mu.Lock()
	b.nextID++
	id := b.nextID
	b.subs = append(b.subs, subscription{id: id, pattern: pattern, async: async, fn: fn})
	b.mu.Unlock()

	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		for i, s := range b.subs {
			if s.id == id {
				b.subs = append(b.subs[:i], b.subs[i+1:]...)
				return
			}
		}
	}
}

// Emit dispatches an event to all matching listeners. Synchronous listeners run
// inline and return the first error; asynchronous listeners run in tracked goroutines.
func (b *Bus) Emit(ctx context.Context, topic string, payload any) error {
	b.mu.RLock()
	matched := make([]subscription, 0, len(b.subs))
	for _, s := range b.subs {
		if matchTopic(s.pattern, topic) {
			matched = append(matched, s)
		}
	}
	b.mu.RUnlock()

	evt := Event{Topic: topic, Payload: payload}
	var firstErr error
	for _, s := range matched {
		if s.async {
			sub := s
			b.wg.Add(1)
			go func() {
				defer b.wg.Done()
				_ = sub.fn(ctx, evt)
			}()
			continue
		}
		if err := s.fn(ctx, evt); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Wait blocks until all in-flight async listeners complete.
func (b *Bus) Wait() {
	b.wg.Wait()
}

// OnModuleDestroy waits for async event handlers to drain during graceful shutdown.
func (b *Bus) OnModuleDestroy(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func matchTopic(pattern, topic string) bool {
	if pattern == "*" || pattern == topic {
		return true
	}
	if strings.HasSuffix(pattern, ".*") {
		prefix := strings.TrimSuffix(pattern, "*")
		return strings.HasPrefix(topic, prefix)
	}
	return false
}

// Module registers a global *events.Bus in Forest's DI container.
func Module() *forest.Module {
	return forest.NewModule("events").
		Global().
		Providers(forest.Provider(New))
}
