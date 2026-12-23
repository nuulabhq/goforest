package workflow

import (
	"context"

	"github.com/nuulabhq/goforest"
)

// Module creates a global Forest WorkflowModule providing *workflow.Engine and
// *workflow.Cron, starting the cron scheduler on bootstrap and stopping it on shutdown.
func Module(engine *Engine) *forest.Module {
	if engine == nil {
		engine = NewEngine(nil)
	}
	cron := NewCron(engine)
	return forest.NewModule("workflow").
		Global().
		Providers(
			forest.Value(engine),
			forest.Value(cron),
		).
		OnBootstrap(func(ctx context.Context, _ *forest.Container) error {
			cron.Start(ctx)
			return nil
		}).
		OnDestroy(func(_ context.Context, _ *forest.Container) error {
			cron.Stop()
			return nil
		})
}
