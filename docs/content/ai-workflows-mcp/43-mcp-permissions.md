# MCP authentication and permissions

Give a reader access to published notices while reserving the publication operation for a ranger with the correct scope.

## Enforce access at the endpoint and on the operation

A visitor application reads current notices. Only staff can publish one. Configure an HTTP verifier that validates tokens from the trusted issuer for this API, then require the publishing grant on the write operation. Resolve the park assignment in your repository with the verified user ID.

```go
package example

import (
	"context"
	"errors"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mcp"
)

type PublishInput struct {
	Trail    string `json:"trail"`
	Revision int    `json:"revision"`
}
type Receipt struct {
	NoticeID string `json:"notice_id"`
}
type Publisher func(context.Context, string, PublishInput) (Receipt, error)

func NoticeModule(resource, issuer string, verify mcp.TokenVerifier, publish Publisher) (*forest.Module, error) {
	if verify == nil || resource == "" || issuer == "" {
		return nil, errors.New("incomplete notice authentication")
	}
	server := mcp.NewServer("notices", "1.0.0", nil)
	server.UseGuards(mcp.RequireAuthenticated())
	mcp.AddToolWithContext(server, "publish", "Publish a verified notice revision",
		func(ctx context.Context, ec *mcp.ExecutionContext, in PublishInput) (Receipt, error) {
			if ec.UserID() == "" || in.Trail == "" || in.Revision < 1 {
				return Receipt{}, errors.New("incomplete publication request")
			}
			return publish(ctx, ec.UserID(), in)
		}, mcp.Scopes("notices:publish"))
	auth := &mcp.OAuthConfig{
		Resource: resource, AuthorizationServers: []string{issuer}, Verifier: verify,
		ScopesSupported: []string{"notices:read", "notices:publish"},
	}
	return mcp.ModuleWithOptions(mcp.ModuleOptions{
		Server: server, Path: "/notices/mcp", HTTP: &mcp.HTTPOptions{OAuth: auth},
	}), nil
}
```

Pass an actual token verifier from your authentication layer. Advertising an authorization server in the discovery document does not implement token validation. The verified identity and scopes are what the operation guard receives. Derive those values from trusted claims, and keep resource ownership and revision checks in `publish`.

```go
mod, err := NoticeModule("https://api.example.org/notices/mcp",
    cfg.Issuer, auth.VerifyMCPToken, notices.PublishForUser)
if err != nil { return err }
app := forest.New([]*forest.Module{mod})
```

For an authenticated reader with only `notices:read`, the publish function should never be reached. A publisher with the correct scope still needs access to the named trail. A stored revision can change between inspection and publication, so reject a stale revision atomically inside the write.

## Apply a baseline to every operation

```go
auth.RequiredScopes = []string{"notices:read"}
```

Set this on the OAuth configuration before constructing the module only when every client, including publishers, must also hold the read scope. Requiring the publish scope here would exclude read-only clients from the entire endpoint.

## Separate the endpoint from the operation

An HTTP connection can carry an authenticated user who still cannot publish notices. Forest checks different policy decisions at different stages of a request. Select the narrowest stage that has the information needed for each check.

| Decision | Where to configure it | Example |
| --- | --- | --- |
| Which incoming hosts and browser origins are expected? | `HTTPOptions.AllowedHosts` and `AllowedOrigins` | The park's API host and its own browser application |
| Which token identifies the caller? | `OAuthConfig.Verifier` | Return verified token information with an identity, scopes and expiration. |
| Which permission must every HTTP request carry? | `OAuthConfig.RequiredScopes` | Require access to the directory. |
| Which permission applies to this action? | `mcp.Scopes`, `ResourceScopes` or `PromptScopes` | Restrict publication to `notices:publish`. |
| Can this caller act on this particular trail? | A guard or the service handling the request | Check the assigned district against the trail's actual district. |

A tool's `ReadOnly` annotation describes behavior. It cannot establish who the caller is. Likewise, a list of supported scopes in discovery metadata describes what is available. It does not implement the verifier.

## Demonstrate a denial and a success

Save `permissions_test.go` and run `go test -v permissions_test.go`. The test uses synthetic in-memory identities and an invocation counter. Both clients can ask for a publication. Only one should reach the handler.

```go
package example_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
)

func TestNoticePermissions(t *testing.T) {
	ctx := t.Context()
	var calls atomic.Int32
	server := mcp.NewServer("notices", "1.0.0", nil)
	server.UseGuards(mcp.RequireAuthenticated())
	type input struct {
		Trail string `json:"trail"`
	}
	type output struct {
		By string `json:"by"`
	}
	mcp.AddToolWithContext(server, "publish", "Publish a checked trail notice",
		func(_ context.Context, ec *mcp.ExecutionContext, _ input) (output, error) {
			calls.Add(1)
			return output{By: ec.UserID()}, nil
		}, mcp.Scopes("notices:publish"))

	call := func(user, scope string) (output, error) {
		client, err := mcp.NewTestClient(ctx, server,
			mcp.WithTestUser(user), mcp.WithTestScopes(scope))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		var out output
		err = client.CallToolJSON(ctx, "publish", input{"cedar"}, &out)
		return out, err
	}

	if _, err := call("reader", "notices:read"); err == nil || calls.Load() != 0 {
		t.Fatalf("reader reached the operation, error %v", err)
	}
	got, err := call("ranger", "notices:publish")
	if err != nil || got.By != "ranger" || calls.Load() != 1 {
		t.Fatalf("publisher %+v, calls %d, error %v", got, calls.Load(), err)
	}
}
```

Expect `PASS: TestNoticePermissions`. The failed call leaves the counter at zero. The successful call returns the user identity from the execution context. The input has no field that can change who published the notice.

[NewTestClient](/reference/mcp#NewTestClient) installs a test context hook on the server and restores the previous hook on close. Use a separate server per concurrent identity test or close one test client before opening another, as above.

## Configure the HTTP entry point

Use [ModuleWithOptions](/reference/mcp#ModuleWithOptions) to provide a server, mounted path and HTTP options. Set `OAuthConfig.Resource` to the externally visible endpoint and `AuthorizationServers` to the issuers advertised by your deployment. Configure the actual verifier separately. The [transport example](/docs/ai-workflows-mcp/mcp-transport) checks that a missing token triggers the expected discovery challenge.

Forest installs OAuth middleware when both the OAuth configuration and its verifier are present. Otherwise a configured `BearerToken` selects the simple shared-token check. With neither verifier nor shared token, that handler adds no bearer check. Reject incomplete configuration at startup if your application requires authenticated HTTP.

The simple bearer comparison checks the incoming header. It does not build a per-user scope set. For user-specific rules, supply verified token information or a suitable application guard. Apply [RequireScopes](/reference/mcp#RequireScopes) to require all specified permissions and `FromForestGuard` when adapting an existing Forest guard.

## Diagnose the layer that rejected the call

- **401 with a challenge.** Check the advertised resource, expected token and expiration. Confirm the issuer your client uses agrees with the deployed verifier.
- **403 with forbidden host or origin.** Compare the actual Host and Origin headers, including the browser origin's scheme and port. Clients without an Origin header still need authentication.
- **The handshake succeeds but the tool fails.** Inspect operation scopes and guard results. A tool error may appear as `IsError` on the raw call result. `CallToolJSON` converts it to a Go error.
- **A valid publication needs a second person's decision.** The scope grants permission to call the operation. Add a separate [approval workflow](/docs/ai-workflows-mcp/approvals) for review requirements.

Run both the HTTP and in-memory checks from the Forest checkout.

```bash
go test -count=1 -v ./mcp -run '^TestMCP(OAuthMetadataAndOriginChecks|InMemoryClientScopesGuardsProgressResourcesPrompts)$'
```

See [the authentication tests](https://github.com/nuulabhq/goforest/blob/v0.6.0/mcp/gaps_test.go) for the HTTP headers and [resources and prompts](/docs/ai-workflows-mcp/mcp-resources) for other policy surfaces.
