# Receive signed webhooks

Verify a delivery before processing it, allow a retry after a temporary failure, and reject a duplicate once the work succeeds.

## Choose when a delivery counts as processed

A supplier sends your warehouse an `order.packed` event. The first request reaches Forest while the warehouse database is unavailable. The second request carries the same delivery ID. To process it, Forest needs to distinguish a failed attempt from a completed delivery.

[VerifyGuard](/reference/webhook#VerifyGuard) checks the signature and reserves the delivery ID when a deduplication store is configured. The reservation stays in place even if the handler later fails. This works when the application wants to reserve a delivery on receipt and manages recovery separately.

[VerifyInterceptor](/reference/webhook#VerifyInterceptor) uses the same verification checks and calls `Forget` on the stored ID if the downstream handler returns an error. Use this on the warehouse route. Applying both checks with the same store would reserve the ID twice.

## Accept a warehouse event

Register the endpoint with the sender's signing secrets and a deduplication store. The receiving function accepts both the application order number and the delivery ID. Use those identifiers to associate the external delivery with an existing order and to make repeated writes safe.

```go
package example

import (
	"context"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/webhook"
)

type Packed struct {
	Type string `json:"type" validate:"required"`
	Data struct {
		Order string `json:"order" validate:"required"`
	} `json:"data"`
}
type Record func(ctx context.Context, delivery, order string) error

func Warehouse(r *forest.Router, secrets []string, store webhook.DedupeStore, save Record) {
	verify := webhook.VerifyInterceptor(webhook.VerifyConfig{
		Secrets: secrets, Dedupe: store, DedupeTTL: 30 * time.Minute,
	})
	r.POST("/warehouse", forest.HandleVoid(func(c *forest.Ctx, input Packed) error {
		delivery, ok := forest.GetAs[string](c, "webhook_id")
		if !ok || delivery == "" {
			return forest.BadRequest("delivery ID required")
		}
		if input.Type != "order.packed" {
			return forest.BadRequest("unexpected event")
		}
		return save(c.Context(), delivery, input.Data.Order)
	})).Use(forest.RawBody(1 << 20)).Interceptors(verify)
}
```

The sender signs the original request bytes. The application expects this object as its payload.

```json
{"type":"order.packed","data":{"order":"A7"}}
```

The raw-body middleware buffers up to one MiB and restores the body. Verification happens before the typed handler decodes the JSON. `HandleVoid` returns `204` once the storage callback succeeds. For a retryable failure, return an error such as `forest.ServiceUnavailable("warehouse unavailable")`. The interceptor receives the error and releases the delivery reservation.

If handling the order takes minutes, commit a job or [outbox entry](/docs/reliability-standalone/outbox-inbox) before acknowledging the webhook. Do not depend on the request context staying active after the acknowledgement.

## Match the sender's payload

Signatures cover the original bytes. Re-encoding a JSON object can change whitespace and field order. [RawBody](/reference/forest#RawBody) captures the bytes for both verification and parsing. If no raw bytes were cached, verification reads and restores the request body itself. Its `MaxBodyBytes` fallback defaults to 5 MiB. When using the middleware, configure the limit there as the test does.

[ParsePayload](/reference/webhook#ParsePayload) recognizes a Forest envelope when `data` is an object and only `event`, `data`, `timestamp` and `source` keys are present. A supplier's extra `type` key means the entire object becomes `Data`. That explains the nested lookup in the handler. For other objects, event headers such as `X-Webhook-Event` take precedence over the body fields `type` and `event`. JSON arrays and scalars appear under `body`. Plain text appears under `raw`. Validate the fields your integration requires after parsing.

## Diagnose delivery failures

| Observation | What to check |
| --- | --- |
| 401 with an otherwise valid delivery | Standard Webhooks uses `webhook-id`, `webhook-timestamp` in Unix seconds, and `webhook-signature`. The default tolerance is five minutes in either direction. |
| Missing delivery ID | Generic HMAC verification uses `X-GitHub-Delivery` or `X-Delivery-ID`. With neither header present, the generic branch skips deduplication. |
| 409 on a retry | Check whether a prior call completed, a guard retained its reservation, or the handler wrote an error status but returned nil. |
| Duplicates after restart | The in-memory store lasts for one process. Use a shared store across replicas and persist the business operation's own unique identifier. |

The default deduplication interval is ten minutes. Make the database operation idempotent as well. If a write commits before the handler reports an error, the next attempt can reach the same code again.

```bash
go test ./webhook -run 'Test(WebhookVerifyGuardAndOutgoingDispatcher|SignatureStillVerifiedOnRawBody|ThirdPartyJSONBodyBecomesPayload|StripeStyleBodyWithDataKeyIsNotEnvelope)$' -v
```

Next, [send signed events](/docs/realtime-webhooks/outbound-webhooks) or follow a complete [webhook relay](/examples/08_webhook_relay).

## Test a failed write and a successful retry

Save `warehouse_test.go` and run `go test -v /path/to/warehouse_test.go` from the Forest checkout. The test signs an in-memory fixture with Forest's own helper. The fixture label is only for this test. Load the actual integration secret from your application's configuration.

```go
package example_test

import (
	"strconv"
	"testing"
	"time"

	forest "github.com/nuulabhq/goforest"
	foresttest "github.com/nuulabhq/goforest/testing"
	"github.com/nuulabhq/goforest/webhook"
)

func TestWarehouseDelivery(t *testing.T) {
	const secret = "warehouse-test-only"
	const id = "delivery-42"
	body := []byte(`{"type": "order.packed", "data": {"order": "A7"}}`)
	calls := 0
	verify := webhook.VerifyInterceptor(webhook.VerifyConfig{
		Secrets: []string{secret},
		Dedupe:  webhook.NewMemoryDedupeStore(),
	})
	routes := forest.ControllerFunc(func(r *forest.Router) {
		r.POST("/warehouse", func(c *forest.Ctx) error {
			event := webhook.ParsePayload(c.RawBody(), c.Request().Header)
			delivery, ok := forest.GetAs[string](c, "webhook_id")
			if !ok || delivery != id || event.Event != "order.packed" {
				return forest.BadRequest("unexpected delivery")
			}
			item, ok := event.Data["data"].(map[string]any)
			if !ok || item["order"] != "A7" {
				return forest.BadRequest("unknown order")
			}
			calls++
			if calls == 1 {
				return forest.NewHTTPError(503, "WAREHOUSE_BUSY", "try again")
			}
			return c.OK(map[string]string{"accepted": delivery})
		}).Use(forest.RawBody(1 << 20)).Interceptors(verify)
	})
	app := foresttest.New(t, []*forest.Module{
		forest.NewModule("warehouse").Controllers(routes),
	})
	send := func(sent time.Time, status int) {
		t.Helper()
		ts := sent.Unix()
		app.Post("/warehouse").Body("application/json", body).
			Header("webhook-id", id).
			Header("webhook-timestamp", strconv.FormatInt(ts, 10)).
			Header("webhook-signature", webhook.SignStandard(secret, id, ts, body)).
			Do().ExpectStatus(status)
	}
	now := time.Now()
	send(now.Add(-time.Hour), 401)
	send(now, 503)
	send(now, 200)
	send(now, 409)
	if calls != 2 {
		t.Fatalf("handler ran %d times", calls)
	}
}
```

The expired delivery never reaches the handler. The first current delivery returns an error and releases its reservation. The second succeeds. Only after success does a replay produce a conflict. The interceptor checks the returned Go error. Writing a 503 response and returning nil leaves the reservation in place.
