package microservice

import (
	"context"
	"errors"
	"sync"
)

// MemoryTransport is an in-process ServerTransport + ClientTransport ideal for
// unit/integration tests and modular monoliths that can later split over TCP/gRPC/Redis
// by swapping a single transport line.
type MemoryTransport struct {
	mu       sync.RWMutex
	dispatch Dispatcher
	closed   bool
	wg       sync.WaitGroup
}

// NewMemoryTransport creates a paired in-memory ServerTransport and ClientTransport.
func NewMemoryTransport() *MemoryTransport {
	return &MemoryTransport{}
}

func (m *MemoryTransport) Name() string { return "memory" }

func (m *MemoryTransport) Serve(_ context.Context, dispatch Dispatcher) error {
	m.mu.Lock()
	m.dispatch = dispatch
	m.closed = false
	m.mu.Unlock()
	return nil
}

func (m *MemoryTransport) Send(ctx context.Context, env Envelope) (*Reply, error) {
	m.mu.RLock()
	d := m.dispatch
	closed := m.closed
	m.mu.RUnlock()
	if closed || d == nil {
		return nil, errors.New("microservice/memory: server is not started")
	}

	replyCh := make(chan *Reply, 1)
	go func() {
		replyCh <- d(ctx, env)
	}()

	select {
	case rep := <-replyCh:
		return rep, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *MemoryTransport) Emit(ctx context.Context, env Envelope) error {
	m.mu.RLock()
	d := m.dispatch
	closed := m.closed
	m.mu.RUnlock()
	if closed || d == nil {
		return errors.New("microservice/memory: server is not started")
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		_ = d(ctx, env)
	}()
	return nil
}

// Close waits for in-flight async events to finish.
func (m *MemoryTransport) Close(ctx context.Context) error {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	if ctx != nil {
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	<-done
	return nil
}

// CloseClient satisfies ClientTransport.Close() alongside ServerTransport.Close(ctx).
type MemoryClientTransport struct {
	bus *MemoryTransport
}

// Client returns a ClientTransport connected to this MemoryTransport.
func (m *MemoryTransport) Client() ClientTransport {
	return &MemoryClientTransport{bus: m}
}

func (c *MemoryClientTransport) Name() string { return "memory" }
func (c *MemoryClientTransport) Send(ctx context.Context, env Envelope) (*Reply, error) {
	return c.bus.Send(ctx, env)
}
func (c *MemoryClientTransport) Emit(ctx context.Context, env Envelope) error {
	return c.bus.Emit(ctx, env)
}
func (c *MemoryClientTransport) Close() error { return nil }
