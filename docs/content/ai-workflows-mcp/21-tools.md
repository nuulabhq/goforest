# Typed tools and registries

Turn an ordinary Go function into a discoverable tool, validate its arguments and test both success and failure without a model.

## Register an estimator with your application

Keep the business rule in a Go function your web handlers can call directly. Wrap it in [NewTool](/reference/tools#NewTool) to make its arguments discoverable. The park’s operations team sets the group size when the registry is constructed. Only the visitor count comes from the model.

```go
package example

import (
	"context"
	"errors"

	"github.com/nuulabhq/goforest/tools"
)

type EstimateInput struct {
	Hikers int `json:"hikers" description:"Number of visitors on the reservation"`
}
type Estimate struct {
	Guides int `json:"guides"`
}

func BookingTools(groupSize int) (*tools.Registry, error) {
	if groupSize < 1 || groupSize > 100 {
		return nil, errors.New("invalid group size")
	}
	estimate := tools.NewTool("estimate_guides", "Calculate guide staffing for one reservation.",
		func(ctx context.Context, in EstimateInput) (Estimate, error) {
			if in.Hikers < 1 || in.Hikers > 1000 {
				return Estimate{}, errors.New("hikers must be between 1 and 1000")
			}
			return Estimate{Guides: (in.Hikers + groupSize - 1) / groupSize}, nil
		})
	registry := tools.NewRegistry()
	if err := registry.Register(estimate); err != nil {
		return nil, err
	}
	return registry, nil
}
```

For an eight-person limit, 17 hikers require three guides. You can use the registry directly in an API handler, a job or a workflow. This call is useful when the application already knows the operation and its arguments.

```go
registry, err := BookingTools(8)
if err != nil { return err }
raw, err := registry.Execute(ctx, "estimate_guides", `{"hikers":17}`)
if err != nil { return err }
// raw contains {"guides":3}
```

To let a model choose the operation, pass the same registry to an [agent](/docs/ai-workflows-mcp/agents). An estimate by itself makes no reservation. Keep the separate, state-changing operation behind [approval](/docs/ai-workflows-mcp/approvals).

```go
assistant := agent.New(model, registry, agent.WithMaxIterations(3))
answer, err := assistant.Run(ctx, "How many guides for a group of seventeen?")
```

Register tools before accepting requests and return registration errors during startup. A description helps a model choose between similar operations. It cannot establish a caller’s identity or enforce a maximum group size. For a park-specific estimate, resolve the authorized park and its policy before building the registry.

## Design an operation a model can select

Suppose a group leader needs to know how many guides to book. The park requires one guide per eight hikers. A small deterministic function can compute that number. Its description should tell the caller **what question it answers**, which unit the input uses, and when the answer is inapplicable. Keep price lookup and booking in separate tools. A request for an estimate should never create a reservation.

A [tools.Tool](/reference/tools#Tool) carries a name, description, parameter schema and execution function. A [Registry](/reference/tools#Registry) indexes those tools by name. Both a model and an HTTP service can use the same registry. Test it directly first. That separates input decoding and business rules from the model's choice of action.

## Define and call a typed function

Save the following test as `tools_test.go` in your module and run `go test -v tools_test.go`. The test checks the advertised input, a successful call, an omitted field and a wrong JSON type.

```go
package example_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nuulabhq/goforest/tools"
)

func TestGuideEstimate(t *testing.T) {
	type input struct {
		Hikers int `json:"hikers" description:"Number of hikers, from 1 through 80"`
	}
	type estimate struct {
		Guides int `json:"guides"`
	}
	invalid := errors.New("hikers must be between 1 and 80")
	tool := tools.NewTool("estimate_guides",
		"Estimate staff for a day hike. Takes hikers as a head count.",
		func(_ context.Context, in input) (estimate, error) {
			if in.Hikers < 1 || in.Hikers > 80 {
				return estimate{}, invalid
			}
			return estimate{Guides: (in.Hikers + 7) / 8}, nil
		})

	registry := tools.NewRegistry()
	if err := registry.Register(tool); err != nil {
		t.Fatal(err)
	}
	if len(tool.Parameters.Required) != 1 || tool.Parameters.Required[0] != "hikers" {
		t.Fatalf("unexpected schema %+v", tool.Parameters)
	}
	call := func(args string) (string, error) {
		return registry.Execute(t.Context(), "estimate_guides", args)
	}
	got, err := call(`{"hikers":17}`)
	if err != nil || got != `{"guides":3}` {
		t.Fatalf("estimate %q, error %v", got, err)
	}
	if _, err := call(`{}`); !errors.Is(err, invalid) {
		t.Fatalf("expected a range error, got %v", err)
	}
	if _, err := call(`{"hikers":"seventeen"}`); err == nil {
		t.Fatal("expected JSON decoding to fail")
	}
}
```

For 17 hikers the response is `{"guides":3}`. To see the boundary cases, try 8 and 9. Expect one guide and two guides respectively. Calling the tool with an empty object still reaches the Go handler. The decoded value of `Hikers` is zero, which the range check rejects.

## Distinguish schema hints from validation

[NewTool](/reference/tools#NewTool) reflects exported struct fields into an object schema. The tags below affect how the tool is described.

| Field tag | Effect on the advertised schema | What to check in the handler |
| --- | --- | --- |
| `json:"hikers"` | Uses `hikers` as the property name and includes it in `required`. | Verify the value is positive and within the supported range. |
| `json:"note,omitempty"` | Leaves `note` out of the required list. | Decide what an empty note means. |
| `description:"Distance in km"` | Describes the unit for this property. | Convert or reject unsupported units explicitly. |
| `enum:"short,full"` | Advertises a fixed list of strings. | Reject other strings in the function. |
| `json:"-"` | Omits the field from the schema. | Get trusted application context from the caller. |

Execution uses `json.Unmarshal`, invokes your function and marshals its output. It does not automatically enforce every property advertised by the schema. In particular, use an explicit validator if unknown fields or ambiguous zero values matter. A returned Go string becomes a quoted JSON string. If your caller expects an object, return a struct so Forest can encode it directly.

For methods shared with Forest guards, [test a tool through both a registry and an MCP client](/docs/ai-workflows-mcp/guarded-tools) using [ai.AgentFunction](/reference/ai#AgentFunction). It supports `Validate() error` and tool-specific guards and interceptors. Attach the caller's identity in the application layer. Keep fields such as an authenticated account ID out of the model's argument schema.

## Assemble the right registry

Build the registry during initialization, check every registration error and expose only the tools a particular agent needs. Name collisions fail with `tools: tool "estimate_guides" already registered`. A lookup using a missing name returns `tools: unknown tool` followed by the name. Registry lookups are safe from concurrent callers. Any shared state inside your handler still needs its own synchronization.

A toolkit groups related functions and can register them with `RegisterTo`. `AllToolkits()` includes web, data and math. File access and command execution require separate toolkits. For the guide estimate above, none of those capabilities is necessary. When adding a toolkit, inspect `registry.List()` and check the names before handing the registry to a model. The list comes from a map, so sort it yourself for reproducible output.

For several independent calls, `registry.ExecuteCalls(ctx, calls)` processes the input slice in order and returns a result per call. Match by `ToolCallID` and inspect each `Error`. If you need bounded parallelism and dependencies between calls, use a [tool hub batch](/docs/ai-workflows-mcp/tool-hub).

## Test the boundary that failed

An unexpected `failed to parse input` indicates that the handler never received a usable value. An application error such as the range check above comes from inside the handler. An output error can occur after the handler has run. Avoid automatically repeating a state-changing operation on a serialization failure.

Run the [registry tests](https://github.com/nuulabhq/goforest/blob/v0.7.0/tools/tools_advanced_test.go) from the Forest checkout.

```bash
go test -count=1 -v ./tools -run '^Test(NewTool|Registry_ConcurrentExecute|Registry_ExecuteCallsPartialFailure)$'
```

Next, add this registry to [an agent](/docs/ai-workflows-mcp/agents), require [approval for writes](/docs/ai-workflows-mcp/approvals), or expose an operation through [MCP](/docs/ai-workflows-mcp/mcp-server).
