# Connect an MCP client

Configure a local or HTTP server, discover its tools and decode results without confusing a failed operation with a broken connection.

## Open a reusable directory connection

Connect once per application or credential scope. Confirm the required capability during startup so a missing deployment fails before a visitor searches for a trail. Keep the server’s namespace separate from the actual tool name passed to the remote client.

```go
package example

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/mcp"
)

func OpenDirectory(ctx context.Context, url, token string) (*mcp.Client, error) {
	if url == "" || token == "" {
		return nil, errors.New("directory URL and token required")
	}
	cfg := mcp.ServerConfig{Name: "park", URL: url, Timeout: 12 * time.Second,
		Headers: map[string]string{"Authorization": "Bearer " + token}}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	client, err := mcp.Connect(ctx, cfg)
	if err != nil {
		return nil, err
	}
	list, err := client.ListTools(ctx, false)
	if err != nil {
		client.Close()
		return nil, err
	}
	for _, tool := range list {
		if tool.Name == "lookup_trail" {
			return client, nil
		}
	}
	client.Close()
	return nil, errors.New("directory does not offer lookup_trail")
}

func Distance(ctx context.Context, client *mcp.Client, slug string) (int, error) {
	res, err := client.CallTool(ctx, "lookup_trail", map[string]string{"slug": slug})
	if err != nil {
		return 0, err
	}
	if res.IsError {
		return 0, errors.New("directory rejected lookup")
	}
	var out struct {
		KM *int `json:"km"`
	}
	if err := json.Unmarshal(res.JSON(), &out); err != nil {
		return 0, err
	}
	if out.KM == nil {
		return 0, errors.New("directory omitted km")
	}
	return *out.KM, nil
}
```

Load the URL from approved service configuration. Reuse the client only for calls covered by its credentials. If you connect on behalf of different customers, isolate connections and close them as their sessions end.

```go
client, err := OpenDirectory(ctx, cfg.ParkURL, credentials.AccessToken)
if err != nil { return err }
defer client.Close()
km, err := Distance(ctx, client, "cedar")
```

For the [directory server](/docs/ai-workflows-mcp/mcp-server), `Distance` returns the integer 4 for a four-kilometre trail. A pointer distinguishes a valid zero-distance result from an omitted field. A tool error is separate from a failure to connect or exchange messages.

## Start a local server instead

```go
local := mcp.ServerConfig{
    Name: "park", Command: cfg.DirectoryBinary,
    Args: []string{"serve", "--stdio"}, Timeout: 12*time.Second,
}
client, err := mcp.Connect(ctx, local)
```

Supply the actual flags supported by your executable. Use `Distance` with the connected client just as you would over HTTP. Keep operational output off the server’s stdout.

## Give the connection a local name

A Forest client represents one connection to one MCP server. The server identifies itself during initialization. Your [ServerConfig](/reference/mcp#ServerConfig) also has a `Name`. This is the local namespace the client uses when joining a tool hub. A connection named `park` can expose a remote `lookup_trail` tool as `park.lookup_trail`.

Choose exactly one transport.

| Configuration | What happens on connect | What to configure explicitly |
| --- | --- | --- |
| `URL` | Forest connects to a Streamable HTTP endpoint. | Set the complete endpoint including the mounted path, plus any required headers. |
| `Command` | Forest starts the server process and uses its standard streams. | Pass discrete `Args`, an optional directory and only the environment values the server needs. |

`Validate` checks the name and transport selection. It cannot confirm that a remote endpoint exists or a binary can be executed. Test configuration before starting a connection.

## Test configuration and decoding offline

Save `client_test.go` and run `go test -v client_test.go`. This example uses a reserved example address and never opens a connection. It verifies the duration format, namespace rule, transport selection and result handling.

```go
package example_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/mcp"
)

func TestClientContract(t *testing.T) {
	var cfg mcp.ServerConfig
	raw := `{"name":"park","url":"https://park.example/mcp","timeout":"4s"}`
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil || cfg.Timeout != 4*time.Second {
		t.Fatalf("bad config, error %v, timeout %s", err, cfg.Timeout)
	}
	both := cfg
	both.Command = "local-directory"
	if err := both.Validate(); err == nil {
		t.Fatal("two transports should be rejected")
	}
	nested := cfg
	nested.Name = "park.local"
	if err := nested.Validate(); err == nil {
		t.Fatal("a namespace cannot contain a dot")
	}

	result := &mcp.Result{
		Structured: map[string]any{"km": 4},
		Text:       "Four kilometres",
	}
	var out struct {
		KM int `json:"km"`
	}
	if err := json.Unmarshal(result.JSON(), &out); err != nil || out.KM != 4 {
		t.Fatalf("decoded %+v, error %v", out, err)
	}
	result.Structured = nil
	if string(result.JSON()) != `"Four kilometres"` {
		t.Fatalf("unexpected fallback %s", result.JSON())
	}
}
```

Expect `PASS: TestClientContract`. The client prefers structured data. If the server supplies only ordinary text, `JSON()` encodes that text as a JSON string. A text payload already containing valid JSON can be returned as JSON. Choose your decoder based on the server's contract.

## Connect and invoke the remote operation

The following function belongs in your application. It takes a configured server and a request context, connects once for a single operation, verifies that tool discovery succeeds and decodes the result. It uses `context`, `encoding/json`, `fmt` and the Forest `mcp` package.

```go
func trailDistance(ctx context.Context, cfg mcp.ServerConfig, slug string) (int, error) {
	client, err := mcp.Connect(ctx, cfg)
	if err != nil {
		return 0, err
	}
	defer client.Close()
	if _, err := client.ListTools(ctx, false); err != nil {
		return 0, err
	}
	result, err := client.CallTool(ctx, "lookup_trail", map[string]string{"slug": slug})
	if err != nil {
		return 0, err
	}
	if result.IsError {
		return 0, fmt.Errorf("trail lookup failed")
	}
	var out struct {
		KM *int `json:"km"`
	}
	if err := json.Unmarshal(result.JSON(), &out); err != nil {
		return 0, err
	}
	if out.KM == nil {
		return 0, fmt.Errorf("trail lookup omitted km")
	}
	return *out.KM, nil
}
```

Against the [trail server](/docs/ai-workflows-mcp/mcp-server), a call for `cedar` returns 4. The pointer distinguishes an omitted distance from a legitimate zero. A service making repeated calls should reuse a client with the same identity and configuration, then close it during shutdown.

## Refresh discovery deliberately

[ListTools](/reference/mcp#Client.ListTools) follows pages, sorts names and caches the result. Passing `true` forces another listing. A tool-list change notification invalidates the cached list. A registry populated earlier by `client.RegisterTools(ctx, registry, "park_")` still contains those earlier registrations. Rebuild it when the remote capabilities change.

To connect multiple sources, use `hub.Add(client.Provider())`. The [hub](/docs/ai-workflows-mcp/tool-hub) qualifies names with the configured namespace. The standalone client still calls the original tool name.

## Diagnose timeouts and handshake errors

A nonpositive timeout becomes 60 seconds during [Connect](/reference/mcp#Connect). A caller's shorter context deadline can end an operation sooner. Prefer JSON duration strings such as `"4s"`. A bare number is interpreted as nanoseconds.

For a connection failure, check the URL path, process directory and transport first. For an authenticated HTTP endpoint, inspect the server's challenge and [required scopes](/docs/ai-workflows-mcp/mcp-permissions). `cfg.Redacted()` masks environment and header values. Keep sensitive data out of URLs and arguments, which remain visible in that copy.

Run the framework's configuration and round-trip checks from the repository root.

```bash
go test -count=1 -v ./mcp -run '^Test(ServerConfigValidationAndRedaction|ServerConfigTimeoutJSON|TypedServerAndClientRoundTrip)$'
```
