# Build an MCP server

Expose a typed trail directory through the Model Context Protocol so other applications can discover and call it.

If the agent needs to generate, test or deploy Forest projects, [connect the CLI with `forest mcp serve`](/docs/cli-deployment/agent-cli). The example here builds a custom server for trail records.

## Register an application service as a tool

Build a directory with one public record, then call it from a second Go process. Neither program needs an AI provider or an API key.

```bash
mkdir park-directory
cd park-directory
go mod init example.org/park-directory
go get github.com/nuulabhq/goforest@v0.7.0
mkdir lookup
```

Save the following as `main.go` in `park-directory`. The server owns the stable tool name and input schema. The repository owns data access. Keep those responsibilities separate so the same lookup works in a Forest controller and an MCP handler.

```go
package main

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mcp"
)

type TrailRequest struct {
	Slug string `json:"slug" jsonschema:"Published trail identifier, for example cedar"`
}
type Trail struct {
	Name string `json:"name"`
	KM   int    `json:"km"`
}
type Directory interface {
	PublishedTrail(context.Context, string) (Trail, error)
}

func TrailServer(records Directory) *mcp.Server {
	server := mcp.NewServer("park-directory", "1.0.0", &mcp.ServerOptions{
		Instructions: "Use lookup_trail for official distances in kilometres.",
	})
	mcp.AddTool(server, "lookup_trail", "Return a published trail and its distance",
		func(ctx context.Context, in TrailRequest) (Trail, error) {
			slug := strings.TrimSpace(in.Slug)
			if slug == "" {
				return Trail{}, errors.New("trail slug required")
			}
			return records.PublishedTrail(ctx, slug)
		}, mcp.Title("Trail lookup"), mcp.ReadOnly())
	return server
}

type Catalog map[string]Trail

func (records Catalog) PublishedTrail(_ context.Context, slug string) (Trail, error) {
	trail, ok := records[slug]
	if !ok {
		return Trail{}, errors.New("unknown trail")
	}
	return trail, nil
}

func main() {
	directory := TrailServer(Catalog{"cedar": {Name: "Cedar Loop", KM: 4}})
	app := forest.New([]*forest.Module{
		mcp.Module(directory, "/visitors/mcp"),
	})
	if err := app.Listen("127.0.0.1:8080"); err != nil {
		log.Fatal(err)
	}
}
```

Run `go mod tidy` and `go run .`. Leave this local process running. The server serves only public sample records on the loopback interface. For private operations, add [authentication and scopes](/docs/ai-workflows-mcp/mcp-permissions) before exposing the endpoint.

## Discover and call the tool over HTTP

```mermaid
sequenceDiagram
    participant C as Client
    participant S as Forest
    C->>S: Initialize
    S-->>C: Capabilities
    C->>S: List tools
    S-->>C: lookup_trail schema
    C->>S: Call with slug cedar
    S->>S: Read catalog
    S-->>C: Cedar Loop, 4 km
```

Save this second program as `lookup/main.go`. The two `main` functions live in separate directories so Go can build the programs independently. Opening an MCP endpoint in a browser skips the initialization and discovery steps a protocol client performs.

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/nuulabhq/goforest/mcp"
)

func lookup(slug string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := mcp.Connect(ctx, mcp.ServerConfig{
		Name: "park", URL: "http://127.0.0.1:8080/visitors/mcp",
	})
	if err != nil {
		return err
	}
	defer client.Close()
	tools, err := client.ListTools(ctx, false)
	if err != nil {
		return err
	}
	for _, tool := range tools {
		if tool.Name != "lookup_trail" {
			continue
		}
		fmt.Println("Found", tool.Name)
		result, err := client.CallTool(ctx, tool.Name, map[string]string{"slug": slug})
		if err != nil {
			return err
		}
		if result.IsError {
			return fmt.Errorf("lookup failed: %s", result.Text)
		}
		fmt.Println(string(result.JSON()))
		return nil
	}
	return fmt.Errorf("server did not advertise lookup_trail")
}

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: go run ./lookup TRAIL")
	}
	if err := lookup(os.Args[1]); err != nil {
		log.Fatal(err)
	}
}
```

Open a second terminal in `park-directory`. Run the successful lookup first.

```bash
go run ./lookup cedar
```

Expect `Found lookup_trail` followed by the following JSON object. Field order can vary.

```json
{"name":"Cedar Loop","km":4}
```

Now run `go run ./lookup missing`. Discovery still succeeds, then the application reports `unknown trail` and exits with an error. Stop the server with **Ctrl+C** and repeat the Cedar lookup. This time the connection fails before discovery. These failures call for different fixes.

| Last successful action | Inspect next |
| --- | --- |
| No connection | Check the listening address, port and endpoint path in both files. |
| Connected, tool absent | Compare the published tool name and the permissions for this caller. |
| Tool found, reply reports a failure | Look at the input, lookup result and application error. |
| Lookup succeeds, client cannot decode the result | Compare the advertised output shape with the client's Go type. |

To connect a real store, implement `PublishedTrail` on a repository and pass that repository to `TrailServer`. Use the context in your database call. The public tool name and client program can stay the same.

Use a new tool or a deliberate compatibility plan before changing the unit or renaming a required argument. Clients may cache their discovery results. When a client needs a stable URI to read repeatedly, add a [resource template](/docs/ai-workflows-mcp/mcp-resources) alongside the operation.

## Run the same directory as a local process

```go
server := TrailServer(repository)
return server.ServeStdio(ctx)
```

The parent application starts that process and exchanges protocol messages through its standard streams. Write operational logs to stderr. [Transport and lifecycle](/docs/ai-workflows-mcp/mcp-transport) covers when to use each deployment.

## Decide what the client can do

An MCP server describes capabilities that a client can discover and invoke. For a trail directory, “look up the distance for this trail” is a tool. The published handbook at a stable URI is a resource. “Draft a short visitor briefing” is a reusable prompt. Use a tool when the caller supplies arguments for an operation.

An MCP tool has a public name, a description, input and output shapes, and a function to execute. The client may be an editor, an assistant or your own Go service. The server itself can answer a lookup without running any model. Forest's [NewServer](/reference/mcp#NewServer) builds the server, and [AddTool](/reference/mcp#AddTool) infers the argument and result schemas from the Go function signature.

## Register and call one tool

Save `server_test.go` in a module that depends on Forest. Run `go test -v server_test.go`. The test connects two in-memory transports, discovers the public name and calls it with both valid and invalid arguments.

```go
package example_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
)

func TestTrailServer(t *testing.T) {
	type input struct {
		Slug string `json:"slug" jsonschema:"Trail slug, such as cedar"`
	}
	type trail struct {
		Name string `json:"name"`
		KM   int    `json:"km"`
	}
	server := mcp.NewServer("park-directory", "1.0.0", &mcp.ServerOptions{
		Instructions: "Use the directory for official trail distances.",
	})
	mcp.AddTool(server, "lookup_trail", "Return a trail name and distance in km.",
		func(_ context.Context, in input) (trail, error) {
			if in.Slug != "cedar" {
				return trail{}, fmt.Errorf("unknown trail %q", in.Slug)
			}
			return trail{Name: "Cedar Loop", KM: 4}, nil
		}, mcp.Title("Trail lookup"), mcp.ReadOnly())

	ctx := t.Context()
	client, err := mcp.NewTestClient(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	list, err := client.ListTools(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "lookup_trail" {
		t.Fatalf("tools %+v, error %v", list, err)
	}
	var got trail
	if err := client.CallToolJSON(ctx, list[0].Name, input{"cedar"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Name != "Cedar Loop" || got.KM != 4 {
		t.Fatalf("wrong result %+v", got)
	}
	if err := client.CallToolJSON(ctx, list[0].Name, input{"missing"}, &got); err == nil {
		t.Fatal("expected unknown trail")
	}
	if err := client.CallToolJSON(ctx, list[0].Name, map[string]int{"slug": 4}, &got); err == nil {
		t.Fatal("expected schema rejection")
	}
}
```

Expect `PASS: TestTrailServer`. The success case returns `{"name":"Cedar Loop","km":4}`. The next two calls have different failure causes. The unknown slug reaches the function, while the number supplied in place of a string violates the advertised input schema. Test both boundaries whenever you add a tool.

## Make discovery useful

Pick a durable machine name such as `lookup_trail`. Use `Title` for presentation and the function description for selection. Include units in the field names or descriptions, and make identifiers unambiguous. A user-facing trail name can change while the slug stays stable.

The version passed to `NewServer` identifies your application. Keep it independent of the Forest dependency version. If an older client expects `km`, changing that field to a formatted string breaks its decoder. Consider adding a separate display field or publishing a distinct operation during migration.

Annotations such as `ReadOnly()`, `Destructive()`, `Idempotent()` and `OpenWorld(false)` communicate expected behavior. They do not enforce authorization or prevent side effects. A tool that writes a record should enforce its own invariants and check [the caller's permissions](/docs/ai-workflows-mcp/mcp-permissions).

## Reuse existing Forest functions

A service that already has a [tool registry](/docs/ai-workflows-mcp/tools) can call `server.AddRegistry(registry)` to expose its current entries. Review that list first. An internal registry can contain functions that should stay unavailable to remote callers. Use [AddForestTool](/reference/mcp#Server.AddForestTool) for individual entries and attach the appropriate scope requirements per tool.

Use `AddToolWithContext` when an operation needs the authenticated user or a progress token. For many upstream sources, [the tool hub](/docs/ai-workflows-mcp/tool-hub) can provide a compact discovery interface.

## Diagnose a failed call

`CallToolJSON` reports both protocol errors and tool failures as Go errors. It prefers structured content and falls back to parsing the returned text. When a decoder fails, inspect the underlying result using `CallTool` and check `IsError` before trying to decode again.

Run the [protocol regression tests](https://github.com/nuulabhq/goforest/blob/v0.7.0/mcp/mcp_test.go) from the Forest checkout. These use local test servers.

```bash
go test -count=1 -v ./mcp -run '^Test(TypedServerAndClientRoundTrip|RegistryExportAndImport)$'
```

Continue with [MCP transports](/docs/ai-workflows-mcp/mcp-transport) to mount the server in Forest, or [connect a Go client](/docs/ai-workflows-mcp/mcp-client).
