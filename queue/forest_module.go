package queue

import (
	"context"

	"github.com/nuulabhq/goforest"
)

// Module creates a global Forest QueueModule providing queue.Queue (defaults to
// an in-memory queue when q is nil) and closing it on graceful shutdown.
func Module(q Queue) *forest.Module {
	if q == nil {
		q = NewMemoryQueue(Config{QueueName: "default"})
	}
	return forest.NewModule("queue").
		Global().
		Providers(forest.Value[Queue](q)).
		OnDestroy(func(_ context.Context, _ *forest.Container) error {
			return q.Close()
		})
}
