# Migrate AI services and MCP registrations

Update a custom tool option, adapt a stored registration method and verify that a service still calls the intended model after upgrading from v0.1.0.

## Locate the compatibility boundary

Compare [ToolOption in v0.1.0](/versions/v0.1.0/reference/mcp#ToolOption) with [the v0.2.0 declaration](/versions/v0.2.0/reference/mcp#ToolOption). An application using only the supplied option functions may compile unchanged. A local helper returning `func(*mcp.Tool)` can break because the option now receives an internal configuration type. Replace a custom title setter with `mcp.Title("Trail status")`. Look for other option functions alongside it and preserve their behavior in a discovery test.

A second difference appears in interfaces and method values. A direct call to `server.AddForestTool(tool)` still works, but a callback typed as `func(*tools.Tool) error` has a different signature from the new variadic method. Keep a narrow wrapper when you cannot change the consuming interface.

## Keep the existing callback contract

If your old bootstrap code stored `register := server.AddForestTool` and then passed it to a one-argument consumer, the compiler reports a function type mismatch. The new method can accept additional options. Capture the server in a closure and apply those options inside the adapter.

```go
package example

import (
	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/tools"
)

type Register func(*tools.Tool) error

func RegisterLookup(server *mcp.Server) Register {
	return func(tool *tools.Tool) error {
		return server.AddForestTool(tool, mcp.Title("Trail status"), mcp.ReadOnly())
	}
}
```

Use this wrapper for the lookup tool that actually reads trail status. A generic adapter shared by write tools must leave off the read-only annotation. If you own both ends of the call, a direct registration may be simpler.

```go
register := RegisterLookup(server)
if err := register(statusTool); err != nil {
	return err
}
```

A successful compilation only checks the Go types. The next check discovers the tool through the client, which also catches a missing registration.

## Exercise the adapter from a client

Save `migration_test.go` and run `go test -v migration_test.go` against the target Forest module. The test uses the newer API and keeps a one-argument registration function for a legacy caller.

```go
package example_test

import (
    "context"
    "testing"

    "github.com/nuulabhq/goforest/ai"
    "github.com/nuulabhq/goforest/mcp"
    "github.com/nuulabhq/goforest/tools"
)

func TestMigratedTool(t *testing.T) {
    server := mcp.NewServer("directory", "1.0.0", nil)
    var register func(*tools.Tool) error = func(tool *tools.Tool) error {
        return server.AddForestTool(tool, mcp.Title("Trail status"), mcp.ReadOnly())
    }
    tool := tools.Build("status").
        Param("trail", "string", "Trail ID").
        Handler(func(_ context.Context, trail string) (string, error) {
            return trail + " is open", nil
        }).Create()
    if err := register(tool); err != nil { t.Fatal(err) }
    client, err := mcp.NewTestClient(t.Context(), server)
    if err != nil { t.Fatal(err) }
    defer client.Close()
    list, err := client.ListTools(t.Context())
    if err != nil || len(list) != 1 || list[0].Name != "status" {
        t.Fatal(list, err)
    }
    model := ai.NewFakeModel().RespondText("Cedar is open.")
    service := ai.NewService(model)
    reply, err := service.GenerateText(t.Context(), ai.ServiceGenerateRequest{
        GenerateTextRequest: ai.GenerateTextRequest{Prompt: "Summarize the trail status."},
    })
    if err != nil || reply.Text != "Cedar is open." || model.CallCount() != 1 {
        t.Fatal(reply, err)
    }
}
```

The client discovers a tool named `status`. Its display title can change without changing the identifier callers use. The model test independently verifies service initialization and dispatch. The fake supplies a fixed answer, so this assertion does not prove the model selected a tool. Use [a scripted tool turn](/docs/ai-workflows-mcp/generate-text) for that part of the integration.

## Migrate service construction

Replace positional `ai.Service` literals with [NewService](/reference/ai#NewService) for a single model. The constructor initializes the model registry. When the application already uses named models, compare the configured default with the name used by callers. Give each fake a distinguishable reply and assert its call count. A test that checks only for a nonempty response can accidentally pass with the wrong model.

## Verify the failure cases

Run the same invocation with a missing scope, invalid tool input and a deliberately low budget. Check which layer rejects it and whether the underlying handler ran. [Permissions](/docs/ai-workflows-mcp/mcp-permissions) and [budget handling](/docs/ai-workflows-mcp/budgets-guardrails) include focused tests. Keep the old client fixture through the upgrade window so any schema change is visible before a consumer encounters it.
