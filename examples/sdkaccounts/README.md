# SQLite accounts for Forest SDK services

Run `go test -race ./sdkaccounts` from the `examples` module. The test starts a Forest HTTP handler with a temporary SQLite database and a private in-memory mailbox. It exercises verification, password and magic-link sign-in, refresh, tenant checks and password reset. It sends no email and prints no credentials.

## Connect a generated application

Generate the SDK with `forest build --all`, copy `accounts.go` to your application's `internal/sdkaccounts` package, and add the following to `internal/foresthooks/services.go`. Replace the module path and supply `enqueueAccountMail` from your private mail queue. Import `modernc.org/sqlite` as shown if the application hasn't registered the SQLite driver yet.

```go
package foresthooks

import (
    "context"
    "database/sql"
    "errors"
    "os"

    "github.com/nuulabhq/goforest/blueprint/services"
    "example.org/shop/internal/sdkaccounts"
    _ "modernc.org/sqlite"
)

func ConfigureServices(opts *services.Options) error {
    path := os.Getenv("ACCOUNT_DB")
    if path == "" {
        return errors.New("set ACCOUNT_DB to a private SQLite file")
    }
    db, err := sql.Open("sqlite", path)
    if err != nil {
        return err
    }
    db.SetMaxOpenConns(1)
    directory, err := sdkaccounts.New(context.Background(), db, enqueueAccountMail)
    if err == nil {
        err = directory.ConfigureServices(opts)
    }
    if err != nil {
        db.Close()
    }
    return err
}
```

Set `FOREST_SDK_SERVICES=1` and unset `FOREST_SDK_EMAIL` and `FOREST_SDK_PASSWORD_HASH`. Keep `ACCOUNT_DB` in a private directory outside static files and the generated application schema. The hook above keeps one database handle for the process lifetime. If your application owns shutdown, open the handle at startup and close it after the service stops.

## Deliver one-use codes privately

Implement `enqueueAccountMail(ctx context.Context, email string, purpose sdkaccounts.Purpose, token string) error`. Enqueue quickly, return an error if delivery cannot be scheduled, and avoid logging the message. Tell the recipient to enter the code in the browser where they initiated the request. Send the code in a JSON POST body over HTTPS.

| Purpose | Endpoint | JSON fields |
| --- | --- | --- |
| `sdkaccounts.Verify` | `/auth/verify-email` | `token` |
| `sdkaccounts.Magic` | `/auth/verify` | `token`, plus `factor` if required |
| `sdkaccounts.Reset` | `/auth/reset-password` | `token` and a new `password` |

## Scope and limits

- Signup grants no role or organization. Only trusted application code can assign `role` and `tenant_id` after verification. This example supports one of each. It preserves email local-part case and lowercases the domain.
- A repeat signup replaces a pending registration and invalidates its earlier code. A failed delivery can be retried by starting the request again. Verified and disabled records cannot be replaced this way.
- Accounts persist in SQLite. This test uses in-memory sessions and challenges, which disappear on restart. Generated apps can [share sessions with Redis or SQL](../../docs/content/sdks/06-shared-sessions.md) and [enable SQL accounts and queued email](../../docs/content/sdks/07-account-mail.md) without copying this example. Codes expire after five minutes. A successful reset revokes the account's current sessions and outstanding recovery links.
- Changes to roles or account status take effect on the next lookup or refresh. Enforce immediate revocation in a request-time authorization hook when needed. Add per-mailbox throttling, a breached-password check through `ValidatePassword`, and monitoring for mail failures. The example makes no constant-time guarantee for database and queue operations.
