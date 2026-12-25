# Protect routes with a JWT guard

Use auth.JWTGuard to require a bearer token for a trail editor. Read the authenticated subject in the handler and restrict writes by scope.

## Attach a verifier to a route group

Use [auth.JWTGuard](/reference/auth#JWTGuard) for tokens issued with Forest's `*auth.JWT`. The function is in the `auth` subpackage. It returns a standard `forest.Guard`, so you can attach it to individual handlers, a route group or controllers in a module.

Here a service has two endpoints. Every signed-in visitor can read their account identity. Only a visitor with the `trails:write` scope can change a title. The storage function receives the verified subject so it can check ownership of the selected trail.

```go
package example

import (
	"context"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
)

type Rename struct {
	ID    string `path:"id" json:"-" validate:"required"`
	Title string `json:"title" validate:"required,min=2"`
}
type Update func(ctx context.Context, subject, trailID, title string) error

func NewEditor(secret string, update Update) (*forest.App, error) {
	tokens, err := auth.NewJWT(auth.JWTConfig{
		Secret: secret, Issuer: "trail-service", TTL: 15 * time.Minute,
	})
	if err != nil {
		return nil, err
	}
	app := forest.New(nil)
	accounts := app.Router().Group("/account").Guards(auth.JWTGuard(tokens))
	accounts.GET("/me", func(c *forest.Ctx) error {
		p, ok := auth.PrincipalFromCtx(c)
		if !ok || p.Subject == "" {
			return forest.Unauthorized("missing account")
		}
		return c.OK(map[string]string{"id": p.Subject})
	})
	accounts.PUT("/trails/:id", forest.HandleVoid(func(c *forest.Ctx, input Rename) error {
		p, ok := auth.PrincipalFromCtx(c)
		if !ok || p.Subject == "" {
			return forest.Unauthorized("missing account")
		}
		return update(c.Context(), p.Subject, input.ID, input.Title)
	})).Guards(auth.ScopesGuard("trails:write"))
	return app, nil
}
```

Pass the configured signing material to `NewEditor` during application startup and handle the returned error before listening. Both routes inherit the same group guard. The additional scope check runs after authentication and before the route handler. The server supplies the acting account ID from the principal, regardless of the JSON body.

Follow the write endpoint through both guards. A rejected credential ends the request before the scope check. An authenticated account with the right scope still needs the storage operation to accept the edit.

```mermaid
flowchart TD
    A[JWT guard] -->|Reject| U[401]
    A -->|Pass| S[Scope guard]
    S -->|Pass| H[Check owner]
    S -->|Reject| F[403]
```

## Issue claims after sign-in

The sign-in service should obtain the subject, roles and scopes from the authenticated account. With the same configured signer, issue an access token using those account attributes.

```go
token, err := tokens.Sign(auth.Claims{
	Subject: account.ID,
	Roles: account.Roles,
	Scopes: account.Scopes,
})
if err != nil {
	return err
}
return c.OK(map[string]string{"access_token":token})
```

[NewJWT](/reference/auth#NewJWT) rejects a secret shorter than 16 bytes. This is a constructor check. A nonpositive `TTL` selects 24 hours. `Sign` fills a missing issued-at value, expiry and issuer from the current time and configuration. `Verify` checks a configured issuer and a supplied positive expiry. The `Audience` field is part of `Claims`. If the application needs an audience requirement, supply a verifier that enforces that contract.

Send the resulting credential in the Authorization header.

```bash
curl -i -H "Authorization: Bearer $ACCESS_TOKEN" \
  http://127.0.0.1:8080/account/me
curl -i -X PUT -H "Authorization: Bearer $ACCESS_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"title":"North Loop"}' \
  http://127.0.0.1:8080/account/trails/cedar
```

Expect `200` with an ID on the first request. The second returns `204` if the principal has the scope and storage accepts the edit. A token without the required scope yields `403`. A rejected token yields `401` before the edit runs.

## Pick the correct identity accessor

The direct guard stores an [auth.Principal](/reference/auth#Principal) with subject, issuer, roles, scopes and metadata. Read that identity with `auth.PrincipalFromCtx`. [Passport](/docs/security-auth/passport) additionally supports a hydrated application account retrievable with `auth.User[T]`.

Use `auth.VerifierGuard` for a verifier implementing `auth.TokenVerifier`, including the Ed25519 verifier. `auth.OptionalJWTGuard` permits anonymous requests if authentication fails. Reserve it for routes that can deliberately produce a public response. For renewal and device logout, see [refresh tokens](/docs/security-auth/refresh-tokens).

## Verify the status codes

Save this as `bearer_test.go` and run `go test -v bearer_test.go`. It uses a fresh key for each test and creates the two tokens locally. Nothing contacts a provider.

```go
package example_test

import (
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/e2e"
)

func TestBearerScopes(t *testing.T) {
	secret, err := auth.GenerateToken(32)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := auth.NewJWT(auth.JWTConfig{Secret: secret, Issuer: "tests"})
	if err != nil {
		t.Fatal(err)
	}
	app := forest.New(nil)
	accounts := app.Router().Group("/account").Guards(auth.JWTGuard(tokens))
	accounts.GET("/me", func(c *forest.Ctx) error {
		p, ok := auth.PrincipalFromCtx(c)
		if !ok {
			return forest.Unauthorized("no principal")
		}
		return c.OK(map[string]string{"id": p.Subject})
	}).Guards(auth.ScopesGuard("account:read"))

	api := e2e.Start(t, app)
	api.Get("/account/me").Do().ExpectStatus(401)
	api.AsJWT(tokens, auth.Claims{Subject: "lee"}).
		Get("/account/me").Do().ExpectStatus(403)
	api.AsJWT(tokens, auth.Claims{Subject: "lee", Scopes: []string{"account:read"}}).
		Get("/account/me").Do().ExpectOK().ExpectJSONPath("$.id", "lee")
}
```

If every token fails, check which issuer and verifier the application constructed. If the principal exists but the route returns `403`, inspect the required scope and the account's assigned scopes. Keep credentials out of diagnostics.
