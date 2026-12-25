package main

import (
	"testing"

	"github.com/nuulabhq/goforest/mcp"
)

func TestDistance(t *testing.T) {
	ctx := t.Context()
	client, err := mcp.NewTestClient(ctx, newServer())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	tools, err := client.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "trail_distance" {
		t.Fatal("expected the distance tool")
	}
	hints := tools[0].Annotations
	if hints == nil || !hints.ReadOnlyHint || hints.OpenWorldHint == nil || *hints.OpenWorldHint {
		t.Fatal("expected a read-only local tool")
	}

	var got Distance
	if err := client.CallToolJSON(ctx, "trail_distance", DistanceRequest{Slug: "fern"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Kilometers != 4 {
		t.Fatalf("unexpected distance: %v", got)
	}
	res, err := client.CallTool(ctx, "trail_distance", DistanceRequest{Slug: "unknown"})
	if err != nil || !res.IsError {
		t.Fatalf("expected a tool error, got %v, %v", res, err)
	}
}
