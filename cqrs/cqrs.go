// Package cqrs implements NestJS @nestjs/cqrs in pure Go: type-safe generic CommandBus,
// QueryBus, AggregateRoot domain event recording, and reactive Sagas.
package cqrs

import (
	"context"
	"fmt"
	"reflect"
	"sync"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/events"
)

/* ───────────────────────── CommandBus ───────────────────────── */

// CommandMiddleware intercepts every CommandBus execution (logging, tracing, validation, tx).
type CommandMiddleware func(ctx context.Context, cmd any, next func(context.Context, any) (any, error)) (any, error)

// CommandBus dispatches typed commands 1-to-1 to their registered handlers.
type CommandBus struct {
	mu       sync.RWMutex
	handlers map[reflect.Type]func(context.Context, any) (any, error)
	mw       []CommandMiddleware
}

// NewCommandBus constructs a CommandBus.
func NewCommandBus() *CommandBus {
	return &CommandBus{
		handlers: make(map[reflect.Type]func(context.Context, any) (any, error)),
	}
}

// Use appends CommandMiddleware to the bus.
func (b *CommandBus) Use(mw ...CommandMiddleware) *CommandBus {
	b.mu.Lock()
	b.mw = append(b.mw, mw...)
	b.mu.Unlock()
	return b
}

// RegisterCommand binds a strongly-typed handler for command type C returning R.
func RegisterCommand[C any, R any](b *CommandBus, fn func(ctx context.Context, cmd C) (R, error)) {
	t := reflect.TypeOf((*C)(nil)).Elem()
	b.mu.Lock()
	b.handlers[t] = func(ctx context.Context, raw any) (any, error) {
		cmd, ok := raw.(C)
		if !ok {
			return nil, fmt.Errorf("cqrs: expected command %v, got %T", t, raw)
		}
		return fn(ctx, cmd)
	}
	b.mu.Unlock()
}

// Execute dispatches cmd through middleware and its registered handler, returning R.
func Execute[C any, R any](ctx context.Context, b *CommandBus, cmd C) (R, error) {
	var zero R
	t := reflect.TypeOf((*C)(nil)).Elem()
	b.mu.RLock()
	h, ok := b.handlers[t]
	mws := append([]CommandMiddleware(nil), b.mw...)
	b.mu.RUnlock()
	if !ok {
		return zero, fmt.Errorf("cqrs: no command handler registered for %v", t)
	}
	fn := h
	for i := len(mws) - 1; i >= 0; i-- {
		m := mws[i]
		next := fn
		fn = func(c context.Context, v any) (any, error) {
			return m(c, v, next)
		}
	}
	raw, err := fn(ctx, cmd)
	if err != nil {
		return zero, err
	}
	if raw == nil {
		return zero, nil
	}
	res, ok := raw.(R)
	if !ok {
		return zero, fmt.Errorf("cqrs: command %v returned %T, expected %T", t, raw, zero)
	}
	return res, nil
}

/* ───────────────────────── QueryBus ───────────────────────── */

// QueryMiddleware intercepts every QueryBus execution (caching, tracing, metrics).
type QueryMiddleware func(ctx context.Context, query any, next func(context.Context, any) (any, error)) (any, error)

// QueryBus dispatches typed read queries 1-to-1 to their registered handlers.
type QueryBus struct {
	mu       sync.RWMutex
	handlers map[reflect.Type]func(context.Context, any) (any, error)
	mw       []QueryMiddleware
}

// NewQueryBus constructs a QueryBus.
func NewQueryBus() *QueryBus {
	return &QueryBus{
		handlers: make(map[reflect.Type]func(context.Context, any) (any, error)),
	}
}

// Use appends QueryMiddleware to the bus.
func (b *QueryBus) Use(mw ...QueryMiddleware) *QueryBus {
	b.mu.Lock()
	b.mw = append(b.mw, mw...)
	b.mu.Unlock()
	return b
}

// RegisterQuery binds a strongly-typed handler for query type Q returning R.
func RegisterQuery[Q any, R any](b *QueryBus, fn func(ctx context.Context, query Q) (R, error)) {
	t := reflect.TypeOf((*Q)(nil)).Elem()
	b.mu.Lock()
	b.handlers[t] = func(ctx context.Context, raw any) (any, error) {
		q, ok := raw.(Q)
		if !ok {
			return nil, fmt.Errorf("cqrs: expected query %v, got %T", t, raw)
		}
		return fn(ctx, q)
	}
	b.mu.Unlock()
}

// Ask dispatches query through middleware and its registered handler, returning R.
func Ask[Q any, R any](ctx context.Context, b *QueryBus, query Q) (R, error) {
	var zero R
	t := reflect.TypeOf((*Q)(nil)).Elem()
	b.mu.RLock()
	h, ok := b.handlers[t]
	mws := append([]QueryMiddleware(nil), b.mw...)
	b.mu.RUnlock()
	if !ok {
		return zero, fmt.Errorf("cqrs: no query handler registered for %v", t)
	}
	fn := h
	for i := len(mws) - 1; i >= 0; i-- {
		m := mws[i]
		next := fn
		fn = func(c context.Context, v any) (any, error) {
			return m(c, v, next)
		}
	}
	raw, err := fn(ctx, query)
	if err != nil {
		return zero, err
	}
	if raw == nil {
		return zero, nil
	}
	res, ok := raw.(R)
	if !ok {
		return zero, fmt.Errorf("cqrs: query %v returned %T, expected %T", t, raw, zero)
	}
	return res, nil
}

/* ───────────────────────── AggregateRoot & Reactive Sagas ───────────────────────── */

// DomainEvent carries a topic name and structured payload recorded by an AggregateRoot.
type DomainEvent struct {
	Topic   string
	Payload any
}

// AggregateRoot is embeddable in domain entities to stage domain events until Commit.
type AggregateRoot struct {
	mu     sync.Mutex
	staged []DomainEvent
}

// Record stages a domain event on the aggregate.
func (a *AggregateRoot) Record(topic string, payload any) {
	a.mu.Lock()
	a.staged = append(a.staged, DomainEvent{Topic: topic, Payload: payload})
	a.mu.Unlock()
}

// PullEvents drains and returns all staged domain events.
func (a *AggregateRoot) PullEvents() []DomainEvent {
	a.mu.Lock()
	out := a.staged
	a.staged = nil
	a.mu.Unlock()
	return out
}

// Commit publishes all staged domain events to the Forest events.Bus synchronously.
func (a *AggregateRoot) Commit(ctx context.Context, bus *events.Bus) error {
	if bus == nil {
		return nil
	}
	for _, ev := range a.PullEvents() {
		if err := bus.Emit(ctx, ev.Topic, ev.Payload); err != nil {
			return err
		}
	}
	return nil
}

// SagaBus wires reactive domain event subscriptions to follow-up CommandBus commands
// (NestJS @Saga() equivalent).
type SagaBus struct {
	events   *events.Bus
	commands *CommandBus
}

// NewSagaBus constructs a SagaBus connecting events.Bus to CommandBus.
func NewSagaBus(ev *events.Bus, cmd *CommandBus) *SagaBus {
	return &SagaBus{events: ev, commands: cmd}
}

// On subscribes a reactive saga reaction to event topic (supports wildcards via events.Bus).
func OnSaga[E any](s *SagaBus, topic string, react func(ctx context.Context, evt E, cmds *CommandBus) error) func() {
	return events.OnTyped[E](s.events, topic, func(ctx context.Context, evt E) error {
		return react(ctx, evt, s.commands)
	})
}

// Module creates a global Forest CQRSModule providing *CommandBus, *QueryBus, and *SagaBus.
func Module() *forest.Module {
	return forest.NewModule("cqrs").
		Global().
		Providers(
			forest.Value(NewCommandBus()),
			forest.Value(NewQueryBus()),
			forest.Factory(func(c *forest.Container) (*SagaBus, error) {
				ev, err := forest.Resolve[*events.Bus](c)
				if err != nil || ev == nil {
					ev = events.New()
				}
				cb, err := forest.Resolve[*CommandBus](c)
				if err != nil {
					return nil, err
				}
				return NewSagaBus(ev, cb), nil
			}),
		)
}
