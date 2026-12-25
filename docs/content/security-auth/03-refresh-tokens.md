# Rotate refresh tokens

Create a refresh session for each device, rotate its credential during renewal, and distinguish signing out of one device from signing out everywhere.

## Model a login as a family

Imagine a ranger signs in on a field tablet and a laptop. The two sessions belong to one account. Logging out of the tablet should leave the laptop signed in. Logging out everywhere should end both. Give the ranger the same subject ID on both devices. Call [Issue](/reference/auth#RefreshTokenManager.Issue) once for each successful sign-in. Each call starts an independent family.

An access credential lets the application perform actions now. A refresh token lets it request a new session credential. Forest's manager handles the refresh part. Your application still authenticates the initial login, issues its own access credentials, and chooses how those credentials expire. Revoking a refresh family alone leaves any previously issued access credentials subject to their own validation rules.

## Exchange a refresh credential for a new pair

Create one manager at application startup and supply a store shared by the instances that accept refreshes. The sign-in handler calls `Issue` after checking the user's identity. A refresh handler exchanges the previous value and signs an access token for the subject recorded by the manager.

```go
package example

import (
	"context"
	"errors"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
)

type Pair struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
}
type Exchange struct {
	Token string `json:"refresh_token" validate:"required"`
}
type Sessions struct {
	refresh *auth.RefreshTokenManager
	access  *auth.JWT
}

func NewSessions(store auth.RefreshTokenStore, access *auth.JWT) *Sessions {
	return &Sessions{auth.NewRefreshTokenManager(store, 14*24*time.Hour), access}
}

func (s *Sessions) SignIn(ctx context.Context, subject string) (Pair, error) {
	token, err := s.access.Sign(auth.Claims{Subject: subject})
	if err != nil {
		return Pair{}, err
	}
	refresh, _, err := s.refresh.Issue(ctx, subject, nil)
	if err != nil {
		return Pair{}, err
	}
	return Pair{token, refresh}, nil
}

func (s *Sessions) Rotate(c *forest.Ctx, input Exchange) (Pair, error) {
	c.SetHeader("Cache-Control", "no-store")
	next, record, err := s.refresh.Rotate(c.Context(), input.Token)
	if errors.Is(err, auth.ErrRefreshTokenReused) || errors.Is(err, auth.ErrRefreshTokenInvalid) {
		return Pair{}, forest.Unauthorized("sign in again")
	}
	if err != nil {
		return Pair{}, err
	}
	token, err := s.access.Sign(auth.Claims{Subject: record.Subject})
	if err != nil {
		return Pair{}, err
	}
	return Pair{token, next}, nil
}
```

The sign-in service returns a pair only after successful authentication. Discard the result whenever `SignIn` returns an error. The refresh route can accept the pair's refresh field in a JSON body.

```go
sessions := NewSessions(store, signer)
app.Router().POST("/auth/refresh", forest.Handle(sessions.Rotate)).
	Response(401, "Sign in again")
```

A successful typed POST returns `201`. Replace both credentials together and serialize exchanges per device. These access tokens contain a subject. If your service needs current roles or scopes, read the account state before signing. If token issuance fails after rotation, recover with a new sign-in. The previous refresh value has already been marked used.

## Wire the lifecycle into your application

| Action | Manager call | Application responsibility |
| --- | --- | --- |
| Successful sign-in | `Issue(ctx, subject, meta)` | Deliver the plaintext value once to that session. |
| Renew session | `Rotate(ctx, token)` | Replace the client's saved value and issue an access credential for the returned subject. |
| Sign out here | `Revoke(ctx, token)` | Clear this client's credentials. |
| Sign out everywhere | `RevokeAll(ctx, subject)` | Resolve the subject from the authenticated account. |

The manager returns a plaintext value and a [RefreshTokenRecord](/reference/auth#RefreshTokenRecord). Only the record goes into the store. Keep plaintext out of logs and error responses. Metadata survives rotation. Use it for descriptive details such as a device label. Check current permissions separately before issuing access credentials.

A nonpositive lifetime selects 30 days. Each rotation starts a fresh lifetime. If your account policy sets an absolute session end, preserve the original start time separately and enforce that deadline when processing renewals.

## Diagnose a session that disappears

**After a deployment.** A nil store selects a process-local memory store. Restarting the process discards every record. Two replicas using separate memory stores can disagree about the same token. Implement [RefreshTokenStore](/reference/auth#RefreshTokenStore) against shared storage before serving the same sessions from multiple replicas.

**After two simultaneous requests.** A renewal consumes a value. Coordinate waiting callers so they share one renewal operation. A delayed retry with the old value can invalidate its successor. Forest performs lookup, marking and saving as separate calls. An in-memory lock on each store method does not make the entire exchange atomic. Where concurrent requests are possible, serialize exchanges for a session and test competing requests against the actual store.

**During a storage outage.** A lookup failure during rotation becomes `ErrRefreshTokenInvalid`. A missing record during `Revoke` returns nil, and the reuse path returns `ErrRefreshTokenReused` even if the requested family revocation failed. Instrument store errors separately. If marking succeeded and saving the replacement failed, return the client to sign-in instead of repeatedly exchanging the old value.

```bash
go test ./auth -run TestRefreshTokenRotationReuseDetectionAndRevocation -v
```

See [Passport](/docs/security-auth/passport) for authenticating routes and [authorization](/docs/security-auth/authorization) for checks against the current user.

## Test rotation across two devices

Save the test as `sessions_test.go`. From a Forest checkout, run `go test -v /path/to/sessions_test.go`. All values live only for this test. There is no database or external login service.

```go
package example_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/auth"
)

func TestRangerSessions(t *testing.T) {
	m := auth.NewRefreshTokenManager(nil, time.Hour)
	ctx := t.Context()
	signIn := func(device string) (string, *auth.RefreshTokenRecord) {
		t.Helper()
		token, record, err := m.Issue(ctx, "ranger-7", map[string]any{"device": device})
		if err != nil {
			t.Fatal(err)
		}
		return token, record
	}
	tablet, first := signIn("tablet")
	laptop, other := signIn("laptop")
	if first.FamilyID == other.FamilyID || first.Subject != other.Subject {
		t.Fatal("expected two sessions for one ranger")
	}

	next, second, err := m.Rotate(ctx, tablet)
	if err != nil {
		t.Fatal(err)
	}
	if next == tablet || first.FamilyID != second.FamilyID || second.Meta["device"] != "tablet" {
		t.Fatal("rotation must replace the token and preserve the session")
	}
	if second.ExpiresAt.Sub(second.IssuedAt) != time.Hour {
		t.Fatal("unexpected lifetime")
	}

	expectFailure := func(token string, want error) {
		t.Helper()
		if _, _, err := m.Rotate(ctx, token); !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
	expectFailure(tablet, auth.ErrRefreshTokenReused)
	expectFailure(next, auth.ErrRefreshTokenInvalid)

	fresh, _, err := m.Rotate(ctx, laptop)
	if err != nil {
		t.Fatal("laptop session should survive", err)
	}
	if err := m.RevokeAll(ctx, "ranger-7"); err != nil {
		t.Fatal(err)
	}
	expectFailure(fresh, auth.ErrRefreshTokenInvalid)
}
```

The first exchange consumes the tablet token. Presenting that consumed value again causes [Rotate](/reference/auth#RefreshTokenManager.Rotate) to request revocation of the entire tablet family. The replacement now fails as well. The laptop can still refresh until the test logs out the subject everywhere.
