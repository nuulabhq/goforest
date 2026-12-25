# MCP transports and lifecycle

Choose between standard streams and HTTP, mount a Forest endpoint and test the address clients will use for discovery.

## Mount a directory on an existing Forest application

Use Streamable HTTP when several clients need the same directory. Construct the [server](/docs/ai-workflows-mcp/mcp-server) once, add its tools and register a module at the path the clients will use. This service needs short request and response calls. It serves JSON responses without retaining MCP session state.

```go
package example

import (
	"errors"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mcp"
)

func DirectoryModule(server *mcp.Server, apiHost, webOrigin string, auth *mcp.OAuthConfig) (*forest.Module, error) {
	if server == nil || auth == nil || auth.Verifier == nil {
		return nil, errors.New("directory server and verifier required")
	}
	if apiHost == "" || webOrigin == "" {
		return nil, errors.New("configure host and origin")
	}
	return mcp.ModuleWithOptions(mcp.ModuleOptions{
		Server: server, Path: "/visitors/mcp",
		HTTP: &mcp.HTTPOptions{
			OAuth: auth, AllowedHosts: []string{apiHost}, AllowedOrigins: []string{webOrigin},
			Stateless: true, JSONResponse: true,
		},
	}), nil
}
```

Use the bare HTTP host for `apiHost` and the browser’s complete origin for `webOrigin`. Set the OAuth resource to the externally visible endpoint, including its path. [Configure the verifier](/docs/ai-workflows-mcp/mcp-permissions) before adding the module.

```go
directory, err := DirectoryModule(server, "api.example.org", "https://desk.example.org", auth)
if err != nil { return err }
app := forest.New([]*forest.Module{accounts, directory})
return app.Listen(":8080")
```

A client can connect at `https://api.example.org/visitors/mcp` once the application is running behind that host. The module mounts the discovery handler alongside the endpoint. If you need server notifications or long-running progress, evaluate a session-aware configuration with streamed responses and verify the proxy’s buffering behavior.

## Package a command-line companion

A local editor can launch the same registered server as a child process. Let cancellation reach the transport. The MCP logger writes to stderr so diagnostic messages stay out of the protocol.

```go
ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
defer cancel()
logger := mcp.NewStdioLogger()
logger.Info("starting park directory")
return server.ServeStdio(ctx)
```

Use either transport from an entry point selected by deployment configuration. Avoid starting the web server in a command that must exchange messages exclusively over stdio.

## Match the transport to the process owner

A local client can launch an MCP server as a child process and exchange messages through standard input and output. A web service can instead mount MCP on its existing HTTP application. Both can register the [same typed tools](/docs/ai-workflows-mcp/mcp-server).

```mermaid
flowchart TD
    C{Who starts it?}
    C -->|Client| L[Local process]
    L --> S[ServeStdio]
    S --> P[Standard streams]
    C -->|Service| A[Forest app]
    A --> M[Mount MCP route]
    M --> H[HTTP requests]
```

| Deployment | Server entry point | Client setting | Lifecycle |
| --- | --- | --- | --- |
| Local process | `server.ServeStdio(ctx)` | `ServerConfig.Command` with optional arguments | The launching client owns the subprocess. |
| Existing Forest application | `mcp.Module(server)` or `mcp.ModuleWithOptions(opts)` | `ServerConfig.URL` with the mounted path | The Forest application owns the HTTP listener. |
| Existing Go HTTP mux | `server.Handler(opts)` | Full URL selected by the mux | Your application starts and closes the HTTP server. |
| Protocol unit test | `mcp.NewTestClient(ctx, server)` | No endpoint | Close the client at the end of the test. |

The Forest module defaults to `/mcp`. It registers GET, POST and DELETE on the same endpoint. If you place a proxy in front of it, forward the methods used for session management as well as calls.

## Verify the HTTP mount without opening a socket

Save `transport_test.go` and run `go test -v transport_test.go`. This test uses a custom path, a local request recorder and a verifier with an empty token table. It verifies the published resource URL and unauthenticated challenge. No credential or identity provider is needed.

```go
package example_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mcp"
)

func TestMCPMount(t *testing.T) {
	ctx := t.Context()
	const path = "/visitors/mcp"
	const resource = "https://park.example/visitors/mcp"
	server := mcp.NewServer("directory", "1.0.0", nil)
	app := forest.New([]*forest.Module{
		mcp.ModuleWithOptions(mcp.ModuleOptions{
			Server: server, Path: path,
			HTTP: &mcp.HTTPOptions{
				Stateless: true, JSONResponse: true,
				OAuth: &mcp.OAuthConfig{
					Resource:             resource,
					AuthorizationServers: []string{"https://issuer.example"},
					Verifier:             mcp.StaticTokensVerifier(map[string]mcp.TokenInfo{}),
				},
			},
		}),
	})
	if err := app.Init(ctx); err != nil {
		t.Fatal(err)
	}
	defer app.Close(ctx)

	discovery := mcp.MetadataPath(path)
	response := httptest.NewRecorder()
	app.ServeHTTP(response, httptest.NewRequest(http.MethodGet, discovery, nil))
	var body struct {
		Resource string `json:"resource"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || body.Resource != resource {
		t.Fatalf("metadata status %d, resource %q", response.Code, body.Resource)
	}
	call := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
	call.Header.Set("Content-Type", "application/json")
	denied := httptest.NewRecorder()
	app.ServeHTTP(denied, call)
	challenge := denied.Header().Get("WWW-Authenticate")
	if denied.Code != http.StatusUnauthorized || !strings.Contains(challenge, discovery) {
		t.Fatalf("unexpected response %d, challenge %q", denied.Code, challenge)
	}
}
```

Expect a 200 response at `/.well-known/oauth-protected-resource/visitors/mcp` and a 401 response to the uncredentialed POST. A client can use the challenge to find the resource metadata. These assertions test the HTTP wiring. Use separate [permission tests](/docs/ai-workflows-mcp/mcp-permissions) for users who hold valid tokens.

## Choose session and response settings

[HTTPOptions](/reference/mcp#HTTPOptions) exposes two independent switches. `Stateless` serves requests without maintaining a session. `JSONResponse` asks for a JSON response in place of a response stream. Both start false. The test above enables both for a simple request and response path.

If your client relies on progress, notifications or multiple requests in one session, exercise that sequence using the HTTP settings and proxy you intend to deploy. A successful metadata request cannot demonstrate that a long-lived stream will survive an idle timeout.

When mounting `Handler` directly, register its path on the mux yourself. `HTTPOptions.Endpoint` helps derive discovery URLs. It does not register a route. The Forest module also mounts the protected-resource metadata handler when OAuth is configured. A custom mux should register [ProtectedResourceMetadataHandler](/reference/mcp#ProtectedResourceMetadataHandler) explicitly.

## Keep standard output available to MCP

For a command-based server, finish registering tools before calling [ServeStdio](/reference/mcp#Server.ServeStdio). It runs the protocol over standard streams. A startup banner written to standard output can corrupt a protocol message. Use `mcp.NewStdioLogger()` for diagnostics on standard error. Pass a context that is cancelled when the process should stop.

The client config accepts an executable and separate arguments. A child process receives a filtered environment plus explicit `Env` entries. If a command works in your terminal but fails under a client, compare the working directory, argument boundaries and required environment names before debugging your tools.

## Check the shutdown path

Close the client session while its transport is still available. For HTTP, let the owner of the listener perform graceful shutdown and propagate the request context into lengthy operations. For a local process, handle cancellation in the tool itself as well as the protocol loop.

Run the [transport and metadata tests](https://github.com/nuulabhq/goforest/blob/v0.6.0/mcp/gaps_test.go) from the repository root.

```bash
go test -count=1 -v ./mcp -run '^Test(MCPOAuthMetadataAndOriginChecks|MCPStdioLoggerAndTracing)$'
```
