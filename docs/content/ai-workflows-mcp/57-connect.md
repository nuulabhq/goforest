# Connect third-party services

Connect a visitor’s calendar to a project and retrieve the correct installation credential when an import runs.

## Resolve a credential at execution time

A calendar import should run as the visitor who connected their calendar. Save a connector reference and the authorized subject with the import request. At execution time, use the service’s project and environment to obtain a token for the exact installation. This keeps credentials out of job payloads, model prompts and workflow snapshots.

```go
package example

import (
	"context"
	"errors"

	"github.com/nuulabhq/goforest/connect"
)

type CalendarImporter struct {
	Manager                         *connect.Manager
	Connector, Project, Environment string
	Fetch                           func(context.Context, string, string) error
}

func (c CalendarImporter) Import(ctx context.Context, userID string) error {
	if userID == "" || c.Project == "" || c.Environment == "" || c.Connector == "" {
		return errors.New("calendar import requires an installation and project context")
	}
	token, err := c.Manager.GetToken(ctx, c.Connector, connect.TokenRequest{
		Subject:   connect.Subject{Type: "user", ID: userID},
		ProjectID: c.Project, Environment: c.Environment, Scopes: []string{"events.read"},
	})
	if err != nil {
		return err
	}
	return c.Fetch(ctx, token.TokenType, token.Token)
}

func InstallCalendar(m *connect.Manager, ref, userID string, grant connect.Installation) error {
	if userID == "" || grant.AccessToken == "" {
		return errors.New("incomplete calendar grant")
	}
	grant.Subject = connect.Subject{Type: "user", ID: userID}
	return m.Install(ref, grant)
}
```

`Fetch` is your calendar client. It performs the provider request and persists the authorized events. Configure a trusted API base URL in that client. The credential should remain on the server and never become the result of an agent tool.

## Provision a connector and installation separately

Create a named connector once and link it to the project that may use it. This step describes the integration. A provider-specific consent flow supplies the installation’s credentials later.

```go
calendar, err := manager.CreateConnector("calendar", "staff", connect.AuthOAuth2, "events.read")
if err != nil { return err }
if err := manager.Attach(calendar.Ref(), "north-park", "production"); err != nil {
    return err
}
```

After your OAuth callback verifies the grant and determines the signed-in user, pass the actual granted scopes and expiration to `InstallCalendar`. Configure the refresh callback before starting workers.

```go
manager.SetTokenRefresher(calendarClient.RefreshInstallation)
err := InstallCalendar(manager, calendar.Ref(), session.UserID, connect.Installation{
    AccessToken: grant.AccessToken, RefreshToken: grant.RefreshToken,
    ExpiresAt: grant.Expiry, Scopes: grant.Scopes,
})
```

With a matching installation and project link, the worker gets a credential and calls `Fetch`. When the project, environment or allowed scopes do not match, return the error and ask the integration owner to correct the installation. Refresh only through the trusted provider client.

## Model the installation

Suppose two teams use the same calendar provider. One imports training sessions and the other publishes event listings. They need separate installations, different permissions and independent ways to disconnect.

| Concept | Example | Purpose |
| --- | --- | --- |
| Connector | `calendar/training` | Stable provider and integration name, authentication type and default scopes |
| Subject | `user` with ID `ranger-7` | Selects the installation to use |
| Project link | `north-park` in `preview` | Specifies a project and environment allowed to request the credential |
| Trigger | `event.changed` | Connects an incoming provider event to application code |

Use the canonical `provider/name` from `Connector.Ref()` when storing a reference in a workflow. A bare name can match connectors from several providers and return `ErrAmbiguousRef`. The team label supports filtering and organization. Enforce your application's membership rules when choosing the connector, project and subject.

## Exercise the token boundary

Save this as `connector_test.go` and run `go test -v connector_test.go`. The local refresher stands in for a provider's OAuth client. It lets the test cover expiration without network calls, real credentials or waiting for time to pass.

```go
package example_test

import (
	"context"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/connect"
)

func TestPreviewConnector(t *testing.T) {
	ctx := t.Context()
	manager := connect.NewManager()
	c, err := manager.CreateConnector("calendar", "training", connect.AuthOAuth2, "events.read")
	if err != nil {
		t.Fatal(err)
	}
	subject := connect.Subject{Type: "user", ID: "ranger-7"}
	err = manager.Install(c.Ref(), connect.Installation{
		Subject: subject, AccessToken: "expired-fixture",
		ExpiresAt: time.Now().Add(-time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	refreshes := 0
	manager.SetTokenRefresher(func(ctx context.Context, c *connect.Connector,
		inst *connect.Installation) (*connect.Installation, error) {
		refreshes++
		inst.AccessToken = "renewed-fixture"
		inst.ExpiresAt = time.Now().Add(time.Hour)
		return inst, nil
	})
	req := connect.TokenRequest{
		Subject: subject, ProjectID: "north-park",
		Environment: "preview", Scopes: []string{"events.read"},
	}
	if _, err := manager.GetToken(ctx, c.Ref(), req); err == nil || refreshes != 0 {
		t.Fatal("unlinked project reached the refresher")
	}
	if err := manager.Attach(c.Ref(), "north-park", "preview"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		token, err := manager.GetToken(ctx, c.Ref(), req)
		if err != nil || token.Token != "renewed-fixture" {
			t.Fatal("expected the renewed installation")
		}
	}
	if refreshes != 1 {
		t.Fatalf("refresh calls=%d", refreshes)
	}
	req.Scopes = []string{"events.write"}
	if _, err := manager.GetToken(ctx, c.Ref(), req); err == nil {
		t.Fatal("unexpected write permission")
	}
}
```

The first request fails before refresh. Once linked, the two successful requests use the same renewed value. A request for `events.write` fails because it is outside the configured grants. In production, implement the provider exchange in the callback and propagate its errors.

## Understand the defaults

[Manager.GetToken](/reference/connect#Manager.GetToken) applies the project link check when a project ID is supplied. A missing environment then defaults to `production`. An empty subject type can fall back to an existing installation. Always construct this request from verified application context. A caller should never choose someone else's installation by editing a request body.

The manager uses installation scopes and falls back to the connector's default scopes. If both are empty, there is no explicit grant list to check requested scopes against. Declare grants. The returned token is the installation access token. Selecting a smaller set of scopes in the request does not issue a different provider credential.

A zero installation expiry means the manager considers the installation non-expiring. The response then reports a 15-minute future expiry. An expired installation needs a configured refresher. Use [TokenSource](/reference/connect#Manager.TokenSource) for clients that accept a callback to obtain credentials as needed.

## Store and operate the integration

`NewManager()` stores everything in memory. Passing a path enables a JSON file. Check `LoadError()` before serving requests. For persisted credentials, [OpenEncrypted](/reference/connect#OpenEncrypted) accepts a file path or PostgreSQL store plus a separate 32-byte key. Existing JSON data migrates on a successful mutation. Keep deployment keys outside the stored records.

For an [agent workspace](/docs/ai-workflows-mcp/workspace), a narrow application tool can perform the calendar operation internally and return only the event data. Inspect logs and stored tool results to make sure credentials stay out of conversation history.

Use `ListInstallations` and `ListTriggersRedacted` for administrative summaries. For inbound webhooks, preserve the raw request bytes and call `VerifyAndDispatchTrigger` with the provider event and signature. Handle verification errors before acknowledging delivery. Make event processing idempotent so redelivery cannot create a second import.

Run `go test -race ./connect` for persisted updates, environment filtering and credential refresh behavior.
