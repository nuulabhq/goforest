# Share a guarded tool with MCP

Use one trail inspection operation from both a local agent and a remote MCP client while enforcing the same access policy.

## Publish the same operation to two callers

A park’s support assistant and an external MCP client both need inspection records. Keep the lookup in a repository function that receives the authenticated caller and checks access to that specific trail. Add scope checks at the shared tool and the MCP entry point. The model only chooses the trail identifier.

```go
package example

import (
	"context"
	"errors"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/tools"
)

type InspectionInput struct {
	Trail string `json:"trail"`
}

func (in InspectionInput) Validate() error {
	if in.Trail == "" {
		return errors.New("missing trail")
	}
	return nil
}

type InspectionReport struct {
	Summary string `json:"summary"`
}

type ReadInspection func(ctx context.Context, userID, trail string) (InspectionReport, error)

func RegisterInspection(registry *tools.Registry, server *mcp.Server, read ReadInspection) error {
	const scope = "trails:inspect"
	inspect := ai.AgentFunction("inspect", "Read the latest trail inspection",
		func(ctx context.Context, in InspectionInput) (InspectionReport, error) {
			user, ok := ai.UserFrom(ctx).(string)
			if !ok || user == "" {
				return InspectionReport{}, ai.ErrToolForbidden
			}
			return read(ctx, user, in.Trail)
		}, ai.WithToolScopes(scope), ai.ToolReadOnly())
	if err := registry.Register(inspect.AsTool()); err != nil {
		return err
	}
	bridge := func(ctx context.Context, ec *mcp.ExecutionContext, next func(context.Context) (any, error)) (any, error) {
		if !ec.HasAllScopes(scope) || ec.UserID() == "" {
			return nil, ai.ErrToolForbidden
		}
		ctx = ai.WithUser(ctx, ec.UserID())
		return next(ai.WithScopes(ctx, scope))
	}
	return server.AddForestTool(inspect.AsTool(), mcp.ReadOnly(), mcp.Scopes(scope), mcp.WithInterceptors(bridge))
}
```

Register the operation once during startup. If either registration fails, stop startup and discard the partially built pair. On the local path, copy the caller’s verified identity and actual grants from the application’s authentication layer.

```go
ctx = ai.WithUser(ctx, session.UserID)
ctx = ai.WithScopes(ctx, session.Scopes...)
report, err := registry.Execute(ctx, "inspect", `{"trail":"cedar"}`)
```

For an authenticated inspector with access to Cedar, the local result contains an object such as `{"summary":"Cedar bridge checked"}`. Both a local JSON decoder and an MCP client can read the same `summary` field. A bare string from `ai.AgentFunction` passes through as plain text, which can fail a client’s JSON decoding step. A valid identity without the scope receives `ai.ErrToolForbidden`. On the MCP path, configure [client identity and scopes](/docs/ai-workflows-mcp/mcp-permissions) before mounting the server. The bridge copies only the scope that the MCP runtime has verified.

## Reuse a Forest guard

If your application checks an existing Forest guard, pass it to `ai.WithToolGuards` alongside the scope rule. An HTTP handler can provide the active Forest context to the tool.

```go
ctx := ai.WithForestContext(c.Context(), c)
ctx = ai.WithScopes(ctx, verifiedScopes...)
value, err := registry.Execute(ctx, "inspect", args)
```

A guard that depends on headers or route parameters needs a compatible context on every entry point. Prefer an identity-based rule for calls that may originate outside HTTP.

## Identify where each identity comes from

The local agent invokes a Go function with a context the application prepares. A remote MCP call arrives with a protocol-specific [execution context](/reference/mcp#ExecutionContext). Each can identify a caller and describe scopes. The two packages read different context values. Passing a tool through [AsTool](/reference/ai#AgentTool.AsTool) retains its handler. It does not automatically translate an MCP identity into the AI package's context.

The operation below requires an inspector with `trails:inspect`. The caller can supply a trail name. The caller's identity and scope are absent from the input schema. In this exercise they come from a test identity. A deployed application should derive them from its authenticated principal and authorization policy.

## Call both paths and count side effects

Save `inspect_test.go` and run `go test -race -v inspect_test.go`. The application reads a fixed inspection record. The counter reveals whether a forbidden call reached the underlying function.

```go
package example_test

import (
    "context"
    "errors"
    "sync/atomic"
    "testing"

    "github.com/nuulabhq/goforest"
    "github.com/nuulabhq/goforest/ai"
    "github.com/nuulabhq/goforest/mcp"
    "github.com/nuulabhq/goforest/tools"
)

type input struct { Trail string `json:"trail"` }
func (in input) Validate() error {
    if in.Trail == "" { return errors.New("missing trail") }
    return nil
}
type inspector struct{}
func (inspector) CanActivate(c *forest.Ctx) (bool, error) {
    user, ok := c.Get("user")
    return ok && user == "inspector", nil
}

func TestSharedInspection(t *testing.T) {
    const scope = "trails:inspect"
    var calls atomic.Int32
    tool := ai.AgentFunction("inspect", "Look up a trail inspection",
        func(_ context.Context, in input) (map[string]string, error) {
            calls.Add(1)
            return map[string]string{"trail": in.Trail}, nil
        }, ai.WithToolGuards(inspector{}), ai.WithToolScopes(scope), ai.ToolReadOnly())
    registry := tools.NewRegistry()
    if err := registry.Register(tool.AsTool()); err != nil { t.Fatal(err) }
    ctx := ai.WithUser(t.Context(), "inspector")
    const request = `{"trail":"cedar"}`
    if _, err := registry.Execute(ctx, "inspect", request); !errors.Is(err, ai.ErrToolForbidden) {
        t.Fatal("missing scope was accepted", err)
    }
    if _, err := registry.Execute(ai.WithScopes(ctx, scope), "inspect", request); err != nil {
        t.Fatal(err)
    }

    server := mcp.NewServer("inspections", "1.0.0", nil)
    bridge := func(c context.Context, ec *mcp.ExecutionContext,
        next func(context.Context) (any, error)) (any, error) {
        if !ec.HasAllScopes(scope) { return nil, ai.ErrToolForbidden }
        return next(ai.WithScopes(ai.WithUser(c, ec.UserID()), scope))
    }
    if err := server.AddForestTool(tool.AsTool(), mcp.ReadOnly(),
        mcp.Scopes(scope), mcp.WithInterceptors(bridge)); err != nil {
        t.Fatal(err)
    }
    invoke := func(user, grant string) error {
        client, err := mcp.NewTestClient(t.Context(), server,
            mcp.WithTestUser(user), mcp.WithTestScopes(grant))
        if err != nil { t.Fatal(err) }
        defer client.Close()
        var out map[string]string
        err = client.CallToolJSON(t.Context(), "inspect", input{"cedar"}, &out)
        if err == nil && out["trail"] != "cedar" { t.Fatal(out) }
        return err
    }
    if invoke("visitor", scope) == nil || invoke("inspector", "trails:list") == nil {
        t.Fatal("unauthorized request succeeded")
    }
    if err := invoke("inspector", scope); err != nil { t.Fatal(err) }
    if calls.Load() != 2 { t.Fatal("unexpected handler count", calls.Load()) }
}
```

Exactly two calls reach the function. The inspector without a grant fails the local scope check. The remote visitor has a matching scope but fails the Forest guard. The inspector with the wrong remote scope is rejected before the AI handler runs. The final successful call also proves the MCP result can be decoded.

## Understand the order of checks

The per-tool MCP interceptor receives the protocol execution context. It checks the grant before adding that scope to the Go context. The MCP scope guard still applies when the interceptor calls `next`. The [AI function](/reference/ai#AgentFunction) checks required scopes, runs its Forest guards, decodes JSON, calls `Validate` and then invokes its tool interceptors and handler.

An AI tool interceptor observes calls that reached that stage. If you need a count of denied attempts as well, record it at the boundary that rejects them. Avoid recording raw arguments by default. An MCP read-only annotation describes intended behavior. Access decisions belong in the checks your application enforces.

## Verify the next failure

Send `{"trail":""}` through the authorized registry path and assert that the validation error leaves the counter unchanged. For a mutating operation add [human approval](/docs/ai-workflows-mcp/approvals) and a durable operation ID. For real HTTP authentication follow [MCP permissions](/docs/ai-workflows-mcp/mcp-permissions) and keep the in-memory test as the fast check for your application policy.
