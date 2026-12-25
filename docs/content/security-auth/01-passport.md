# Authenticate requests with Passport

Authenticate a background indexer by API key, pass its account to the publishing handler and allow an anonymous view on a separate route.

## Choose the identity your handlers receive

A catalog service needs to recognize a background indexer. Its controllers need the indexer's account ID and permissions. They have no reason to know how a credential was validated. Passport separates the credential check from the identity the controller reads.

A [Strategy](/reference/auth#Strategy) has a name and an authentication method. Successful authentication stores the returned user and the selected strategy on the request context. For the built-in role and scope guards, return an `auth.Principal`, a pointer to one, or a domain type implementing [PrincipalProvider](/reference/auth#PrincipalProvider).

## Protect a publishing route

Have the application supply an account lookup. It should return an active account and its assigned role, report a rejected credential with `ok == false`, and return a separate error for storage failures. Capture the lookup once when constructing the strategy.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
)

type Account struct{ ID, Role string }

func (a Account) ToPrincipal() *auth.Principal {
	return &auth.Principal{Subject: a.ID, Roles: []string{a.Role}}
}

type Lookup func(context.Context, string) (Account, bool, error)

func Publisher(lookup Lookup, publish func(context.Context, string) error) *forest.App {
	apiKey := auth.NewAPIKeyStrategy(auth.APIKeyStrategyConfig{
		HeaderName: "X-API-Key",
		Validate: func(c *forest.Ctx, key string) (any, error) {
			account, ok, err := lookup(c.Context(), key)
			if err != nil {
				return nil, forest.ServiceUnavailable("identity service unavailable")
			}
			if !ok || account.ID == "" {
				return nil, forest.Unauthorized("invalid credential")
			}
			return account, nil
		},
	})
	app := forest.New([]*forest.Module{auth.PassportModule(apiKey)})
	app.Router().POST("/publish", func(c *forest.Ctx) error {
		account, ok := auth.User[Account](c)
		if !ok {
			return forest.Unauthorized("missing account")
		}
		if err := publish(c.Context(), account.ID); err != nil {
			return err
		}
		return c.NoContent()
	}).Guards(auth.AuthGuard("api-key"), auth.RolesGuard("publisher"))
	return app
}
```

The controller can now use a typed account without repeating credential extraction. The operation receives the account ID established by Passport. An active publisher gets `204` once the write succeeds. A reader gets `403` and a missing key produces `401`.

```bash
curl -i -X POST http://127.0.0.1:8080/publish \
  -H "X-API-Key: $CATALOG_KEY"
```

For a public list, register `auth.OptionalAuthGuard("api-key")` on just that endpoint. Handle the anonymous branch explicitly. To accept a locally issued bearer token with no strategy selection, use the [direct JWT guard](/docs/security-auth/jwt-guard).

## Configure extraction and fallback

[NewAPIKeyStrategy](/reference/auth#NewAPIKeyStrategy) defaults to the name `api-key` and header `X-API-Key`. `HeaderName` changes the header. A configured `QueryParam` is consulted only when the trimmed header is empty. This example leaves it unset.

Register additional strategies in [PassportModule](/reference/auth#PassportModule) and name the accepted ones explicitly on each route. `AuthGuard("jwt", "api-key")` tries them in order and stops at the first successful non-nil user. Even an unsuccessful JWT validation can lead to a successful API key check. When a route accepts one credential type exclusively, register just that name on the guard.

Without a name, Passport uses its default strategy. The first registered strategy becomes the initial default. A Passport instance's `Default` method changes it. An entirely unknown list of required strategies produces an internal configuration error.

## Resolve a validation repository through DI

Use [PassportModuleFactory](/reference/auth#PassportModuleFactory) when credential validation needs a Forest dependency. Its builder receives the container and returns a slice of strategies plus an error. Resolve the account repository once in that builder. Capture the repository in `Validate` and pass `c.Context()` to each lookup so cancellation reaches the database.

Keep the returned actor specific to one request. The registered strategy can serve concurrent requests, so storing a current user on the strategy itself could mix two callers' identities. Test the transition from allowed to revoked with two requests using the same fixture key. After removing the account from the test repository, the required route should return 401 and the optional route should return only the guest view.

## Troubleshoot a missing identity

- `auth.User[T]` requires the same concrete type the strategy returned. Returning a pointer and asking for a value yields a failed type assertion.
- A plain domain struct can populate `User` while leaving `PrincipalFromCtx` empty. Check the receiver type of `ToPrincipal`.
- `OptionalAuthGuard` allows the handler to run even when authentication fails. Test the guest response with both missing and invalid credentials. Avoid returning private data from that branch.

```bash
go test ./auth -run TestPassportLocalJWTAPIKeySessionAndMultiStrategyFallback -v
```

Continue to [resource authorization](/docs/security-auth/authorization) or inspect the [social OAuth example](/examples/19_social_oauth_hub) for another identity flow.

**Keep the password reset demo local.** The example sends an email and exposes the same signed URL in its JSON response. Expiry limits how long a signature is valid. It cannot tell you whether the link has already been used. A production reset flow should send the link only to the account owner, respond uniformly for known and unknown accounts and consume a one-use token when the password changes.

## Test required and optional identity

The test below replaces the account lookup with a map of synthetic credential labels. Each strategy still returns a typed actor and the same role checks apply.

Save `passport_test.go` and run `go test -v /path/to/passport_test.go` from the Forest checkout.

```go
package example_test

import (
	"testing"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	foresttest "github.com/nuulabhq/goforest/testing"
)

type catalogActor struct {
	ID   string
	Role string
}

func (a catalogActor) ToPrincipal() *auth.Principal {
	return &auth.Principal{Subject: a.ID, Roles: []string{a.Role}}
}

func TestCatalogPassport(t *testing.T) {
	identities := map[string]catalogActor{
		"writer-fixture": {ID: "indexer", Role: "publisher"},
		"reader-fixture": {ID: "search", Role: "reader"},
	}
	strategy := auth.NewAPIKeyStrategy(auth.APIKeyStrategyConfig{
		Validate: func(_ *forest.Ctx, key string) (any, error) {
			actor, found := identities[key]
			if !found {
				return nil, forest.Unauthorized("credential rejected")
			}
			return actor, nil
		},
	})
	routes := forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/catalog", func(c *forest.Ctx) error {
			actor, found := auth.User[catalogActor](c)
			if !found {
				return c.OK(map[string]string{"viewer": "guest"})
			}
			return c.OK(map[string]string{"viewer": actor.ID})
		}).Guards(auth.OptionalAuthGuard("api-key"))

		r.POST("/publish", func(c *forest.Ctx) error {
			actor, ok := auth.User[catalogActor](c)
			if !ok {
				return forest.Unauthorized("missing publisher")
			}
			return c.OK(map[string]string{"publisher": actor.ID, "via": auth.AuthStrategyName(c)})
		}).Guards(auth.AuthGuard("api-key"), auth.RolesGuard("publisher"))
	})
	app := foresttest.New(t, []*forest.Module{
		auth.PassportModule(strategy),
		forest.NewModule("catalog").Controllers(routes),
	})
	app.Get("/catalog").Do().ExpectStatus(200).ExpectBodyContains("guest")
	app.Get("/catalog").Header("X-API-Key", "unrecognized").Do().
		ExpectStatus(200).ExpectBodyContains("guest")
	app.Get("/catalog").Header("X-API-Key", "reader-fixture").Do().
		ExpectStatus(200).ExpectBodyContains("search")
	app.Post("/publish").Do().ExpectStatus(401)
	app.Post("/publish").Header("X-API-Key", "unrecognized").Do().ExpectStatus(401)
	app.Post("/publish").Header("X-API-Key", "reader-fixture").Do().ExpectStatus(403)
	app.Post("/publish").Header("X-API-Key", "writer-fixture").Do().
		ExpectStatus(200).ExpectBodyContains("indexer").ExpectBodyContains("api-key")
}
```

The reader has a valid identity but lacks permission to publish. That request reaches the role check and returns 403. A missing credential fails earlier with 401. The writer succeeds because its domain type provides a principal with the correct role.
