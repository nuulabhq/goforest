# MCP resources, prompts and progress

Give clients a readable trail record, a reusable briefing prompt and a way to follow a long-running survey.

## Offer the same trail as a record and a briefing

Start with a published record in your repository. An application that displays distance can request a resource by URI and read the structured fields directly. An assistant can request a prompt that puts the same verified data into a visitor-friendly task.

```go
package example

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/nuulabhq/goforest/mcp"
)

type TrailRecord struct {
	Name       string `json:"name"`
	DistanceKM int    `json:"km"`
}
type TrailReader func(context.Context, string) (TrailRecord, error)

func RegisterBriefings(server *mcp.Server, read TrailReader) {
	server.AddResourceTemplate("park://trails/{slug}", "trail",
		func(ctx context.Context, _ *mcp.ExecutionContext, args map[string]string) (mcp.ResourceContent, error) {
			slug := args["slug"]
			if slug == "" {
				return mcp.ResourceContent{}, errors.New("missing trail")
			}
			trail, err := read(ctx, slug)
			if err != nil {
				return mcp.ResourceContent{}, err
			}
			return mcp.ResourceJSON("park://trails/"+url.PathEscape(slug), trail)
		}, mcp.ResourceMIMEType("application/json"))
	server.AddPrompt("brief", "Prepare a visitor briefing",
		func(ctx context.Context, _ *mcp.ExecutionContext, args map[string]string) ([]mcp.PromptMessageSpec, error) {
			if args["slug"] == "" {
				return nil, errors.New("missing trail")
			}
			trail, err := read(ctx, args["slug"])
			if err != nil {
				return nil, err
			}
			task := fmt.Sprintf("Introduce %s, a %d km walk. Keep the distance exact.", trail.Name, trail.DistanceKM)
			return []mcp.PromptMessageSpec{mcp.UserPrompt(task)}, nil
		}, mcp.PromptArg("slug", "Published trail slug", true))
}
```

For Cedar Loop, a client asks for the resource or prompt explicitly. The resource includes the concrete URI. The prompt returns messages that the caller can inspect, edit or send to a model.

```go
report, err := client.ReadResource(ctx, "park://trails/cedar")
if err != nil { return err }
briefing, err := client.GetPrompt(ctx, "brief", map[string]string{"slug": "cedar"})
```

This example reads only public records. When a report is restricted, apply the same permission checks in the prompt path. Otherwise a caller could obtain report fields through the briefing.

## Report progress during a survey

Use a tool with an [ExecutionContext](/reference/mcp#ExecutionContext) when an operation visits multiple markers. In the handler, send the completed count after each successful check. A client can request notifications using a progress token.

```go
for i, marker := range markers {
    if err := survey.Check(ctx, marker); err != nil { return Report{}, err }
    if err := ec.ReportProgress(ctx, float64(i+1), float64(len(markers)), "checked"); err != nil {
        return Report{}, err
    }
}
return Report{Checked: len(markers)}, nil
```

Without a session or token, `ReportProgress` returns nil. Always include the authoritative final count in the result. Decide whether a failed progress notification should abort your operation. The fragment above stops at the first reporting error.

## Choose the right capability

A client that wants a handbook entry already knows which document to read. A client requesting a briefing wants a repeatable set of instructions. A survey, by contrast, starts work and can report how much has finished. Model these separately so callers can discover each one and select just what they need.

| Capability | Registration | How a client uses it |
| --- | --- | --- |
| Static resource | [AddResource](/reference/mcp#Server.AddResource) | Read a stable URI such as `park://handbook`. |
| Resource template | [AddResourceTemplate](/reference/mcp#Server.AddResourceTemplate) | Fill a variable in `park://trails/{slug}`, then read the resulting URI. |
| Prompt | [AddPrompt](/reference/mcp#Server.AddPrompt) | Supply named arguments and receive messages for a model. |
| Tool with progress | [AddToolWithContext](/reference/mcp#AddToolWithContext) | Start an operation with a progress token and consume updates. |

A prompt returns messages. The calling application decides whether to send them to a model. Fetching a prompt alone does not read the resource or execute a tool.

## Exercise all three interactions offline

Save `briefing_test.go` and run `go test -v briefing_test.go`. The in-memory client sends a resource request and a prompt request, then invokes a two-step survey. The progress callback uses a buffered channel because notifications may arrive separately from the final result.

```go
package example_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/mcp"
)

func TestTrailBriefing(t *testing.T) {
	server := mcp.NewServer("briefing", "1.0.0", nil)
	server.AddResourceTemplate("park://trails/{slug}", "trail",
		func(_ context.Context, _ *mcp.ExecutionContext, params map[string]string) (mcp.ResourceContent, error) {
			if params["slug"] != "cedar" {
				return mcp.ResourceContent{}, fmt.Errorf("unknown trail")
			}
			return mcp.ResourceJSON("park://trails/cedar", map[string]int{"km": 4})
		}, mcp.ResourceMIMEType("application/json"))
	server.AddPrompt("brief", "Prepare a visitor briefing",
		func(_ context.Context, _ *mcp.ExecutionContext, args map[string]string) ([]mcp.PromptMessageSpec, error) {
			return []mcp.PromptMessageSpec{mcp.UserPrompt("Summarize trail " + args["slug"])}, nil
		}, mcp.PromptArg("slug", "Trail identifier", true))

	type result struct {
		Checked int `json:"checked"`
	}
	mcp.AddToolWithContext(server, "survey", "Check two trail markers",
		func(ctx context.Context, ec *mcp.ExecutionContext, _ struct{}) (result, error) {
			for i := 1; i <= 2; i++ {
				if err := ec.ReportProgress(ctx, float64(i), 2, "checked"); err != nil {
					return result{}, err
				}
			}
			return result{Checked: 2}, nil
		})

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	updates := make(chan mcp.ProgressEvent, 2)
	client, err := mcp.NewTestClient(ctx, server, mcp.OnProgress(func(e mcp.ProgressEvent) {
		updates <- e
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	resource, err := client.ReadResource(ctx, "park://trails/cedar")
	if err != nil || len(resource.Contents) != 1 || !strings.Contains(resource.Contents[0].Text, "km") {
		t.Fatalf("unexpected resource %+v, error %v", resource, err)
	}
	prompt, err := client.GetPrompt(ctx, "brief", map[string]string{"slug": "cedar"})
	if err != nil || len(prompt.Messages) != 1 {
		t.Fatalf("unexpected prompt %+v, error %v", prompt, err)
	}
	if _, err := client.GetPrompt(ctx, "brief", map[string]string{}); err == nil {
		t.Fatal("missing slug should fail")
	}
	reply, err := client.CallToolWithProgress(ctx, "survey", struct{}{}, "run-7")
	if err != nil || reply.IsError {
		t.Fatalf("survey failed %+v, error %v", reply, err)
	}
	for i := 0; i < 2; i++ {
		select {
		case e := <-updates:
			if e.Token != "run-7" || e.Total != 2 {
				t.Fatalf("wrong progress notification %+v", e)
			}
			t.Log(e.Progress, e.Total, e.Message)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
```

Expect one JSON resource, one prompt message and progress notifications for one and two completed markers. The missing argument must fail. A timeout provides a clear failure if the client never sees a progress notification.

## Give resources and prompts independent policies

The template handler receives a map of captured parameters. Validate the requested slug and restrict reads to the caller's permitted data. A matching URI pattern only identifies a handler. It cannot determine whether a particular trail record should be visible.

Use `ResourceScopes` on resource registrations and `PromptScopes` on prompt registrations to require permissions. A general briefing prompt might be visible to every employee while a restricted survey record requires a ranger role. Test each operation with the appropriate identity. See [MCP permissions](/docs/ai-workflows-mcp/mcp-permissions).

## Diagnose missing notifications

[ReportProgress](/reference/mcp#ExecutionContext.ReportProgress) returns nil without sending anything when there is no active session or progress token. A client using the ordinary tool call path may therefore receive a valid result and no progress. Check the request token and the response transport before adding retries.

Correlate updates using the token when several jobs run at once. Treat the final tool response as the operation's outcome. Progress only describes work observed so far. Keep callback processing short and close the client after handling pending updates.

Run the [combined regression test](https://github.com/nuulabhq/goforest/blob/v0.6.1/mcp/gaps_test.go) from the checkout.

```bash
go test -count=1 -v ./mcp -run '^TestMCPInMemoryClientScopesGuardsProgressResourcesPrompts$'
```
