# Tool discovery and dependent calls

Combine multiple providers behind one interface, pass a lookup result into a second operation and return only the fields the caller needs.

## Combine local tools with an upstream directory

A park assistant has local itinerary tools and access to a separate trail directory. Register the local registry as one provider and an open [MCP client](/docs/ai-workflows-mcp/mcp-client) as another. The hub uses provider names to distinguish similar tool names. Keep the upstream client open while the hub serves traffic.

```go
package example

import (
	"context"
	"encoding/json"

	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/mcp/toolhub"
	"github.com/nuulabhq/goforest/tools"
)

func VisitorHub(registry *tools.Registry, directory *mcp.Client) (*toolhub.Hub, error) {
	hub := toolhub.New(toolhub.WithLimits(toolhub.Limits{
		MaxCallsPerBatch: 8, DefaultConcurrency: 2, DefaultMaxOutputBytes: 2048,
	}))
	if err := hub.Add(toolhub.RegistryProvider("itinerary", registry)); err != nil {
		return nil, err
	}
	if err := hub.Add(directory.Provider()); err != nil {
		return nil, err
	}
	return hub, nil
}

func PlanWalk(ctx context.Context, hub *toolhub.Hub, slug string) (*toolhub.BatchResult, error) {
	args, err := json.Marshal(map[string]string{"slug": slug})
	if err != nil {
		return nil, err
	}
	return hub.Batch(ctx, toolhub.BatchRequest{
		Calls: []toolhub.BatchCall{
			{ID: "trail", Tool: "park.lookup_trail", Args: args},
			{ID: "walk", Tool: "itinerary.estimate", Args: json.RawMessage(`{"km":{"$ref":"trail.km"}}`)},
		},
		Return: []string{"walk"},
	})
}
```

This composition expects the MCP client namespace `park`, a remote `lookup_trail` returning `{"km":4}` and a local `estimate` accepting `{"km":4}`. The second call waits for the first because its argument contains a reference. Only the walk estimate comes back to the caller. A successful batch dispatch can still contain failed calls.

```go
batch, err := PlanWalk(ctx, hub, "cedar")
if err != nil { return err }
if len(batch.Results) != 1 || !batch.Results[0].OK {
    return errors.New("walk estimate unavailable")
}
return json.Unmarshal(batch.Results[0].Output, &estimate)
```

## Offer a smaller discovery interface

Expose the hub through [NewGatewayServer](/reference/mcp#NewGatewayServer) when a client should search before asking for complete schemas. A nil runner leaves code execution out of the gateway. The hub still needs the same caller isolation and authorization as its providers.

```go
server := mcp.NewGatewayServer(hub, nil, &mcp.GatewayOptions{Name: "visitor-tools"})
module := mcp.Module(server, "/visitors/tools")
```

Clients can use `search_tools`, `describe_tools` and `call_tools`. Use distinct hubs for different sets of permitted providers, and filter sensitive records at the point of access. The size limit controls the returned representation. It cannot make a private upstream operation safe for an unauthorized caller.

## Choose direct registration or a hub

A small server with three stable tools can describe them all when a client connects. A service combining a directory, reservations and an inventory system can quickly expose dozens of unrelated operations. A client that needs only the trail distance should be able to discover and inspect that one function.

A [toolhub.Hub](/reference/mcp/toolhub#Hub) groups operations by provider. The qualified name `park.distance` means the tool named `distance` on the provider named `park`. Register an existing Forest registry with `RegistryProvider`, adapt a connected MCP server with `client.Provider()`, or supply Go functions with `FuncProvider`.

An [MCP gateway](/reference/mcp#NewGatewayServer) over that hub publishes `search_tools`, `describe_tools` and `call_tools`. When supplied with a code runner it can also publish `run_code`. The examples here use only declared functions and a batch request.

## Resolve a dependent call locally

Save `hub_test.go` and run `go test -v hub_test.go`. The caller begins with a display name. The first function resolves a stable trail ID. The second requires that ID and returns a distance plus additional details. The batch asks to see only the distance.

```go
package example_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nuulabhq/goforest/mcp/toolhub"
)

func TestTrailBatch(t *testing.T) {
	hub := toolhub.New(toolhub.WithLimits(toolhub.Limits{
		MaxCallsPerBatch: 4, DefaultConcurrency: 2, DefaultMaxOutputBytes: 1024,
	}))
	lookup := toolhub.Func{
		Name: "lookup", ReadOnly: true, Description: "Find a trail by name",
		Handler: func(_ context.Context, args json.RawMessage) (any, error) {
			var in struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, err
			}
			if in.Name != "Cedar Loop" {
				return nil, fmt.Errorf("trail missing")
			}
			return map[string]string{"id": "cedar"}, nil
		},
	}
	distance := toolhub.Func{
		Name: "distance", ReadOnly: true, Description: "Trail distance by id",
		Handler: func(_ context.Context, args json.RawMessage) (any, error) {
			var in struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, err
			}
			if in.ID != "cedar" {
				return nil, fmt.Errorf("expected a resolved trail id")
			}
			return map[string]any{"km": 4, "source": "survey"}, nil
		},
	}
	if err := hub.Add(toolhub.FuncProvider("park", lookup, distance)); err != nil {
		t.Fatal(err)
	}
	request := toolhub.BatchRequest{
		Calls: []toolhub.BatchCall{
			{ID: "trail", Tool: "park.lookup",
				Args: json.RawMessage(`{"name":"Cedar Loop"}`)},
			{ID: "length", Tool: "park.distance",
				Args:   json.RawMessage(`{"id":{"$ref":"trail.id"}}`),
				Select: []string{"km"}},
		},
		Return: []string{"length"},
	}
	batch, err := hub.Batch(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Results) != 1 || !batch.Results[0].OK ||
		string(batch.Results[0].Output) != "4" {
		t.Fatalf("unexpected results %+v", batch.Results)
	}
}
```

Expect a single visible result named `length` with output `4`. Both functions must run. The `Return` list controls which results reach the caller. It does not remove unlisted operations from execution.

## Read a batch as a dependency graph

The `$ref` object names another call by its ID and selects a path inside the result. It preserves the JSON value's type. A reference to `trail.items.0.id` would read the ID on the first item in an array. String interpolation is useful for labels when the destination wants text.

Independent calls can run concurrently. A dependent call waits for its inputs. `Select` projects fields from its result. When diagnosing a batch, remove `Return` and `Select` temporarily in a test with non-sensitive fixtures. This lets you inspect the intermediate shape, identify a misspelled path and check which operation failed first.

A default hub accepts up to 50 calls in a batch, uses a default concurrency of eight and a default output budget of 4,096 bytes per call. Override these with [WithLimits](/reference/mcp/toolhub#WithLimits). A concurrency default controls scheduling when the caller omits its own value. Keep independent service limits for expensive operations.

## Handle partial failure

Change `Cedar Loop` in the request to `Unknown`. The lookup returns a tool error and the dependent distance operation is skipped. Inspect each result's `OK`, `Error` and `Skipped`. A successfully planned batch can contain failed calls without returning a top-level Go error.

Use `StopOnError` when later independent work should stop after failure. Calls already running may finish before they see cancellation. Do not rely on this setting to undo completed writes. Keep mutation endpoints independently authorized and [idempotent](/docs/reliability-standalone).

## Discover only the required schema

`hub.Search(ctx, "distance", 5)` returns matching summaries. With a nonpositive limit the default is 20. Fetch detailed schemas for selected names before constructing a batch. For a small tool catalog, [Server.AddHubTools](/reference/mcp#Server.AddHubTools) can instead publish individual tools directly.

Run the [batch and gateway tests](https://github.com/nuulabhq/goforest/blob/v0.6.0/mcp/toolhub/hub_test.go) from the Forest repository.

```bash
go test -count=1 -v ./mcp/toolhub ./mcp -run '^Test(BatchParallelRefsSelectReturn|BatchDependencyFailureAndStopOnError|GatewayServerEndToEnd)$'
```

For upstream connections see the [client guide](/docs/ai-workflows-mcp/mcp-client). Review the [permission boundaries](/docs/ai-workflows-mcp/mcp-permissions) before combining providers with different access rules.
