# Deliver outbound webhooks

Deliver a recorded parcel update to a signed webhook receiver, budget for temporary outages and persist the delivery outcome.

## Separate an event from an attempt

A shipping service sends one `parcel.ready` notification per package. The warehouse may be temporarily unavailable. A retry is another attempt at that same delivery. Assign the notification an ID when you record it in your application. Reuse that ID when a worker resumes after a restart.

An [OutgoingWebhook](/reference/webhook#OutgoingWebhook) carries the URL, ID, event name, payload, optional headers and optional secret override. With no ID, the dispatcher creates one for that `Dispatch` call and reuses it for internal retries. A new call with an empty ID gets a different value. This distinction matters when your job queue also retries failures.

## Deliver a recorded change

Configure the dispatcher once for the receiver. Give the worker an event it can reload from a durable queue, including the original delivery ID. This example gives a short timeout to each HTTP attempt and a longer deadline to the entire operation.

```go
package example

import (
	"context"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/webhook"
)

type Parcel struct {
	ID    string `json:"parcel_id"`
	Depot string `json:"depot"`
}
type Sender struct {
	url        string
	dispatcher *webhook.Dispatcher
}

func NewSender(url, secret string) (*Sender, error) {
	if url == "" || secret == "" {
		return nil, errors.New("missing warehouse settings")
	}
	d := webhook.NewDispatcher(webhook.DispatcherConfig{
		Secret: secret, Timeout: 2 * time.Second, MaxRetries: 2,
		InitialDelay: 200 * time.Millisecond, MaxHistory: 100,
	})
	return &Sender{url, d}, nil
}

func (s *Sender) Deliver(ctx context.Context, deliveryID string, parcel Parcel) (*webhook.DeliveryRecord, error) {
	if deliveryID == "" {
		return nil, errors.New("missing delivery ID")
	}
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	return s.dispatcher.Dispatch(ctx, webhook.OutgoingWebhook{
		ID: deliveryID, URL: s.url, Event: "parcel.ready", Payload: parcel,
	})
}
```

Use a receiver URL from your subscription registry. Save the returned delivery record even when a final HTTP rejection returns an error. Handle the case where preparation failed before a record existed. In a queue handler with a receipt repository, the decision might look like this.

```go
record, err := sender.Deliver(ctx, job.EventID, job.Parcel)
if record != nil {
	if saveErr := history.Save(ctx, job.EventID, record); saveErr != nil {
		return errors.Join(err, saveErr)
	}
}
return err
```

A receiver that returns `503` and then `204` produces one successful delivery record with two attempts. If the receiver accepts the event but the receipt write fails, the job may run again. Keep its ID stable across that retry and make the [receiver](/docs/realtime-webhooks/inbound-webhooks) recognize duplicate deliveries.

## Configure time and retry limits

[NewDispatcher](/reference/webhook#NewDispatcher) applies the following defaults. Positive configuration values replace them.

| Setting | Default | Practical consequence |
| --- | --- | --- |
| `MaxRetries` | 3 | Up to four attempts including the first. Zero retains the default. |
| `InitialDelay` | 100 ms | The delay doubles after each wait. The default waits total 700 ms. |
| `Timeout` | 10 seconds | Applied to the built-in HTTP client. A supplied client keeps its own timeout. |
| `MaxHistory` | 500 | Oldest records are dropped when the bounded in-memory history fills. |

The dispatcher retries network errors, 429 and server failures. Most other 4xx responses end the call immediately. A 2xx response counts as success. The receiver's response body is discarded, so put any acknowledgement you need to track in your own application protocol. Use a context deadline for the total delivery window, including waits between attempts.

## Prepare the payload and recover failed work

Structs and maps are JSON encoded once. Strings and byte slices are sent directly. All receive an `application/json` content type. A plain string containing a parcel number alone may therefore fail a receiver's JSON parser. Prefer a struct with explicit JSON field names.

When the effective secret is set, Forest sends both Standard Webhooks and `X-Webhook-Signature` headers. A request secret overrides the default. Without either secret, the dispatcher sends an unsigned request. Check configuration before accepting work. Extra headers are applied last, so keep them separate from the generated delivery and signature fields.

For a durable workflow, save the event alongside the business change, dispatch from a worker, then persist the [DeliveryRecord](/reference/webhook#DeliveryRecord) and the worker's outcome. A missing URL or JSON encoding failure can return a nil record. Handle the error before reading its fields. Review which failures the worker retries to avoid multiplying the dispatcher's attempts.

```bash
go test ./webhook -run TestWebhookVerifyGuardAndOutgoingDispatcher -v
```

Pair this sender with [inbound verification](/docs/realtime-webhooks/inbound-webhooks) or study the [webhook relay example](/examples/08_webhook_relay).

## Test retry and rejection without a receiver

Save `parcel_test.go` and run `go test -v /path/to/parcel_test.go` from the Forest checkout. The custom transport is the entire destination. No DNS lookup or remote server is involved. It returns 503, then 204, then 422 for a second delivery.

```go
package example_test

import (
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/webhook"
)

type parcelTransport func(*http.Request) (*http.Response, error)

func (f parcelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestParcelRetries(t *testing.T) {
	const fixture = "parcel-test-only"
	statuses := []int{503, 204, 422}
	var ids []string
	client := &http.Client{Transport: parcelTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		id := r.Header.Get("webhook-id")
		ts, err := strconv.ParseInt(r.Header.Get("webhook-timestamp"), 10, 64)
		if err != nil {
			return nil, err
		}
		if r.Method != "POST" || r.Header.Get("X-Webhook-Event") != "parcel.ready" ||
			r.Header.Get("webhook-signature") != webhook.SignStandard(fixture, id, ts, raw) {
			t.Fatal("unexpected delivery envelope")
		}
		if len(ids) >= len(statuses) {
			t.Fatal("unexpected extra delivery")
		}
		status := statuses[len(ids)]
		ids = append(ids, id)
		return &http.Response{StatusCode: status, Body: http.NoBody, Header: make(http.Header)}, nil
	})}
	d := webhook.NewDispatcher(webhook.DispatcherConfig{
		HTTPClient: client, Secret: fixture, MaxRetries: 1,
		InitialDelay: time.Millisecond, MaxHistory: 1,
	})
	job := webhook.OutgoingWebhook{
		ID: "parcel-A", URL: "https://warehouse.invalid/receive",
		Event: "parcel.ready", Payload: map[string]string{"depot": "north"},
	}
	rec, err := d.Dispatch(t.Context(), job)
	if err != nil || !rec.Delivered || rec.StatusCode != 204 || rec.Attempts != 2 {
		t.Fatalf("expected recovery, got %+v %v", rec, err)
	}
	job.ID = "parcel-B"
	rec, err = d.Dispatch(t.Context(), job)
	if err == nil || rec.Delivered || rec.Attempts != 1 || rec.StatusCode != 422 {
		t.Fatalf("expected permanent rejection, got %+v %v", rec, err)
	}
	if len(ids) != 3 || ids[0] != "parcel-A" || ids[1] != ids[0] || ids[2] != "parcel-B" {
		t.Fatalf("unexpected deliveries %v", ids)
	}
	if h := d.History(); len(h) != 1 || h[0].ID != "parcel-B" {
		t.Fatalf("unexpected retained history %+v", h)
	}
}
```

The first call returns success after two attempts. The second returns an error immediately because 422 indicates a rejected request. The one-entry history now contains only the second delivery. Each completed dispatch produces one record even when it takes several attempts.
