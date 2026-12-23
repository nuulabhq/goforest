package observe_test

import (
	"context"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/trace"
)

func TestObserveMCPTools(t *testing.T) {
	ctx := context.Background()
	store := trace.NewMemoryStore(100)
	collector := observe.NewCollector(store)

	// Record one traced operation
	tctx := trace.WithRecorder(ctx, collector)
	_, sp := trace.Start(tctx, trace.KindHTTP, "GET /api/orders")
	sp.End(nil)

	app := forest.New([]*forest.Module{forest.NewModule("orders")})
	if err := app.Init(ctx); err != nil {
		t.Fatalf("app.Init: %v", err)
	}

	srv := mcp.NewServer("forest-observe", "0.3.0", nil)
	observe.RegisterMCPTools(srv, collector, app)

	tc, err := mcp.NewTestClient(ctx, srv)
	if err != nil {
		t.Fatalf("NewTestClient: %v", err)
	}
	defer tc.Close()

	var analytics map[string]any
	if err := tc.CallToolJSON(ctx, "observe_analytics", map[string]any{}, &analytics); err != nil {
		t.Fatalf("observe_analytics: %v", err)
	}
	if int(analytics["count"].(float64)) != 1 {
		t.Fatalf("expected 1 operation in analytics, got %+v", analytics)
	}

	var opDetail map[string]any
	if err := tc.CallToolJSON(ctx, "observe_operation", map[string]any{"name": "GET /api/orders"}, &opDetail); err != nil {
		t.Fatalf("observe_operation: %v", err)
	}

	var graph map[string]any
	if err := tc.CallToolJSON(ctx, "observe_graph", map[string]any{}, &graph); err != nil {
		t.Fatalf("observe_graph: %v", err)
	}
}
