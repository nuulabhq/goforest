# Idempotency and replay

Return the original permit number when a caller retries a reservation, and reject a reused key if the request has changed.

## Identify one reservation

A visitor submits a permit application. The server commits a reservation but the connection closes before the browser receives a response. If the visitor tries again with the same logical request, the server should return the permit it already created. A second, intentional booking needs a fresh identifier even when the form fields are identical.

Forest stores a temporary record for the key while an operation runs. Once it completes, a receipt contains the result for later callers. A fingerprint lets the store distinguish a repeat from an attempt to reuse that key with different input. The key identifies the intent. The fingerprint checks that its contents remain consistent.

## Protect a permit endpoint

Scope the submission key to the account making the booking. Authentication and authorization run before the interceptor, including on replays. Use an explicit account check so every request reaching the key function has a stable owner.

```go
package example

import (
	"context"
	"fmt"
	"strings"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/idempotency"
)

type Application struct {
	Trail    string `json:"trail" validate:"required"`
	Visitors int    `json:"visitors" validate:"required,min=1,max=8"`
}
type Receipt struct {
	Permit string `json:"permit"`
}
type Reserve func(ctx context.Context, subject, key string, req Application) (Receipt, error)

func MountPermits(r *forest.Router, jwt *auth.JWT, store idempotency.Store, reserve Reserve) {
	account := forest.GuardFunc(func(c *forest.Ctx) (bool, error) {
		p, ok := auth.PrincipalFromCtx(c)
		return ok && p != nil && p.Subject != "", nil
	})
	once := idempotency.Interceptor(idempotency.Config{
		Store: store, RequireKey: true,
		ScopeKey: func(c *forest.Ctx, key string) string {
			p, _ := auth.PrincipalFromCtx(c)
			return fmt.Sprintf("permits:%q:%q", p.Subject, key)
		},
	})
	r.POST("/permits", forest.Handle(func(c *forest.Ctx, input Application) (Receipt, error) {
		p, _ := auth.PrincipalFromCtx(c)
		return reserve(c.Context(), p.Subject, strings.TrimSpace(c.Header("Idempotency-Key")), input)
	})).Guards(auth.JWTGuard(jwt), account, auth.ScopesGuard("permits:write")).Interceptors(once)
}
```

Use one configured store across the service. The reservation implementation can enforce a unique constraint on the account and submitted key in the same transaction that creates the permit. If the service is multi-tenant, include the verified tenant in both identifiers.

Submit the same request twice without changing the body.

```bash
curl -i http://127.0.0.1:8080/permits \
  -H "Authorization: Bearer $ACCESS_TOKEN" \
  -H 'Idempotency-Key: visit-cedar-148' \
  -H 'Content-Type: application/json' \
  -d '{"trail":"cedar","visitors":2}'
```

Expect the same permit number on the second response. Use a new key for an intentional second visit. The client should retain the key until it has reconciled the result with the server.

## Apply the same idea to HTTP

Register [idempotency.Interceptor](/reference/idempotency#Interceptor) on the routes that create or modify records. Set `RequireKey: true` if each client must provide a key. By default the interceptor checks POST, PUT, PATCH and DELETE. With an optional key, a missing or blank header lets the request through without protection.

| Client action | Expected response | Next step |
| --- | --- | --- |
| Omit a required `Idempotency-Key` | 400 | Create a key once and keep it with the pending submission. |
| Repeat while processing | 409 and `Retry-After: 1` | Allow the first operation to finish. Retry the same payload. |
| Repeat after completion | Saved response with `Idempotent-Replayed: true` | Show the original reservation. |
| Reuse a key with different input | 422 and `IDEMPOTENCY_FINGERPRINT_MISMATCH` | Recover the original payload or start a distinct submission. |

The HTTP fingerprint includes the method, URL path and raw body bytes. Whitespace in JSON matters. Query parameters do not participate. If a query value changes the write, put it in the body or incorporate it into the operation’s scope. Use [Config.ScopeKey](/reference/idempotency#Config) to combine the raw key with authenticated tenant and user identifiers before looking up receipts. Authorize the caller before serving any replay.

## Choose the storage lifetime

The HTTP defaults are a 30-second lock and a 24-hour receipt. The interceptor uses a memory store if you omit one. `Once` also uses a 30-second lock and defaults nonpositive receipt durations to 24 hours. Passing a nil store to `Once` bypasses the mechanism. Share an implementation of [Store](/reference/idempotency#Store) with atomic acquisition across replicas when requests can arrive on different processes.

Use JSON-compatible request and result types for `Once`. Its fingerprint uses the marshaled input and does not surface a marshal error there. Keep the stored result compatible for the receipt lifetime. A changed struct can decode old receipts incorrectly or return `idempotency: decode cached result`.

## Protect the underlying write

A lock can expire during a slow reservation. A process can also stop between the database commit and receipt storage. `Once` ignores the error returned by `Store.Complete`, so a successful response alone does not establish that a receipt is durable. Enforce a unique submission identifier in the database and be able to recover the original permit from it. Check completion errors in your store’s instrumentation.

A failed callback releases its lock. HTTP server errors also release the lock by default unless `CacheServerErrors` is set. Before adding [automatic retries](/docs/reliability-standalone/retries), reproduce these cases in the [playground](/playground?tab=resilience) and consult [troubleshooting](/docs/troubleshooting#idempotency-keys).

```bash
go test -count=1 -v ./idempotency -run '^Test(IdempotencyHTTPReplayMismatchInFlightAndEncryption|IdempotencyOnceCrossTransport)$'
```

## Exercise the three outcomes

Use [idempotency.Once](/reference/idempotency#Once) for a command handler, worker or service method. Save this test in `permits_test.go` and run `go test -run '^TestPermitReplay$' -v`. The nested attempt checks an in-flight duplicate without a race between goroutines.

```go
package example_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/idempotency"
)

func TestPermitReplay(t *testing.T) {
	type Request struct {
		Park     string
		Visitors int
	}
	ctx := context.Background()
	store := idempotency.NewMemoryStore()
	const key = "permits:v1:cedar:user-42:submission-7"
	input := Request{"Cedar", 2}
	issued := 0
	reserve := func(context.Context) (int, error) {
		issued++
		return 100 + issued, nil
	}
	submit := func(req Request) (int, bool, error) {
		return idempotency.Once(ctx, store, key, req, time.Hour, reserve)
	}

	first, replayed, err := idempotency.Once(ctx, store, key, input, time.Hour,
		func(ctx context.Context) (int, error) {
			_, _, duplicate := submit(input)
			if !errors.Is(duplicate, idempotency.ErrRequestInFlight) {
				t.Fatalf("expected in-flight error, got %v", duplicate)
			}
			return reserve(ctx)
		})
	if err != nil || replayed || first != 101 {
		t.Fatalf("first=%d replayed=%t err=%v", first, replayed, err)
	}
	second, replayed, err := submit(input)
	if err != nil || !replayed || second != first {
		t.Fatalf("second=%d replayed=%t err=%v", second, replayed, err)
	}
	input.Visitors++
	_, _, err = submit(input)
	if !errors.Is(err, idempotency.ErrFingerprintMismatch) || issued != 1 {
		t.Fatalf("mismatch=%v permits issued=%d", err, issued)
	}
}
```

The first call issues permit 101. The repeat decodes the saved result and sets `replayed`. The final call changes the group size. Rejection happens before `reserve` runs. The counter stays at one across the in-flight duplicate, the successful replay and the changed request.
