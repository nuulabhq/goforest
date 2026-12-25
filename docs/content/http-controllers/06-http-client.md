# Make an outbound HTTP request

Fetch a typed conditions report from another service, set a deadline for the entire call and translate upstream failures into useful responses for your own clients.

## Configure a shared client

A trail page needs the current weather at a station. Store the upstream base URL in application configuration. Use [httpclient.Module](/reference/httpclient#Module) to register one client for dependency injection and receive it in the controller constructor. The service exposes only the fields needed by the page.

```go
package example

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/httpclient"
)

type Conditions struct {
	Station string `json:"station"`
	Closed  bool   `json:"closed"`
}
type Station struct {
	ID string `path:"id" validate:"required"`
}
type Weather struct{ client *httpclient.Client }

func (w *Weather) Routes(r *forest.Router) {
	r.GET("/stations/:id", forest.Handle(w.Read)).
		Response(404, "Unknown station").Response(503, "Weather service unavailable")
}

func (w *Weather) Read(c *forest.Ctx, req Station) (Conditions, error) {
	ctx, cancel := context.WithTimeout(c.Context(), 900*time.Millisecond)
	defer cancel()
	res, err := httpclient.Get[Conditions](ctx, w.client, "/conditions",
		httpclient.WithQuery("station", req.ID))
	if err != nil {
		var status *httpclient.StatusError
		if errors.As(err, &status) && status.Status == http.StatusNotFound {
			return Conditions{}, forest.NotFound("unknown station")
		}
		return Conditions{}, forest.ServiceUnavailable("weather service unavailable")
	}
	return res.Data, nil
}

func WeatherModule(baseURL string) *forest.Module {
	client := httpclient.Module(httpclient.Config{
		BaseURL: baseURL, Timeout: 350 * time.Millisecond, Retries: 1,
		RetryWait:      75 * time.Millisecond,
		DefaultHeaders: map[string]string{"Accept": "application/json"},
	})
	return forest.NewModule("weather").Imports(client).
		Controllers(func(c *httpclient.Client) *Weather { return &Weather{client: c} })
}
```

Add `WeatherModule("https://weather.example.org/api")` to your app, substituting the URL of your own service. `GET /stations/cedar` now requests `/api/conditions?station=cedar`. A successful JSON object maps to `Conditions`. The client returns headers, status and raw bytes alongside the decoded `Data`. A `204` or an empty body leaves the result at its zero value. If the upstream requires a body on success, check that explicitly before showing conditions.

[Get](/reference/httpclient#Get) accepts an absolute URL, which bypasses the configured base. Keep the service address in application configuration. Pass caller-supplied search data through `WithQuery`, which handles query escaping and can add multiple values.

## Work out the worst case

| Setting | Default | Effect |
| --- | --- | --- |
| `Timeout` | 15 seconds | Budget for one HTTP attempt |
| `Retries` | 0 | Extra attempts after the first call |
| `RetryWait` | 100 milliseconds | Delay before the first retry, doubling thereafter |
| `Transport` | Go's default transport | Connection handling or a custom `http.RoundTripper` |

This policy allows two attempts of 350 milliseconds plus one wait of 75 milliseconds. A parent deadline can stop it sooner. Forest retries transport failures, read failures, 429 and server errors. Most other non-success statuses immediately return a [StatusError](/reference/httpclient#StatusError). Its text includes the URL and upstream body, so translate it before exposing an error to the caller.

The retry setting applies to writes too. Use a separate client with retries disabled for operations where sending the same request twice would be harmful. A receiver that supports [idempotency keys](/docs/reliability-standalone/idempotency) can recognize a repeated submission.

```go
type Alert struct { Station string `json:"station"` }
type Receipt struct { ID string `json:"id"` }

result, err := httpclient.Post[Alert, Receipt](ctx, writer, "/alerts",
	Alert{Station: station}, httpclient.WithHeader("Idempotency-Key", eventID))
if err != nil {
	return err
}
return saveReceipt(ctx, eventID, result.Data.ID)
```

## Add request and response hooks

Configure hooks once before sharing the client. If you need several clients, inject distinct application wrapper types for each. Registering multiple providers of `*httpclient.Client` leaves consumers with the same dependency key.

```go
client := httpclient.New(cfg).
	UseRequest(func(r *http.Request) error {
		r.Header.Set("X-Calling-Service", "trail-guide")
		return nil
	}).
	UseResponse(func(r *http.Response) error {
		recordStatus(r.StatusCode)
		return nil
	})
```

The request hook runs on each attempt after defaults, call-specific headers and trace propagation. The response hook receives headers and status after the response body has been read and closed. An error returned by either hook ends the operation. The client buffers the full response, so use a streaming reader for large file transfers.

## Verify the retry boundary

Save as `weather_test.go` in a module with Forest installed. Run `go test -v weather_test.go`. The test uses a loopback server and a counter to verify retry count and query encoding.

```go
package example_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/httpclient"
)

func TestConditions(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("station") != "pine & oak" {
			w.WriteHeader(400)
			return
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, `{"closed":true}`)
	}))
	defer srv.Close()
	client := httpclient.New(httpclient.Config{
		BaseURL: srv.URL, Retries: 1, RetryWait: time.Millisecond,
	})
	res, err := httpclient.Get[map[string]bool](t.Context(), client, "/conditions",
		httpclient.WithQuery("station", "pine & oak"))
	if err != nil || !res.Data["closed"] || calls.Load() != 2 {
		t.Fatalf("response=%v err=%v calls=%d", res, err, calls.Load())
	}
}
```

Set `Retries` to zero and expect a single `503`. If an outer policy also retries, multiply the two attempt counts when estimating the load on the service.
