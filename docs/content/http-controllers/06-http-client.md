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

In the checkout after v0.8.0, a positive `httpclient.WithTimeout(d)` replaces the configured timeout for a single call. It can shorten or extend the budget and includes any retries and backoff. An earlier deadline on the caller’s context still wins.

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

The request hook runs on each attempt after defaults, call-specific headers and trace propagation. The response hook receives headers and status after the response body has been read and closed for buffered calls (`Get`, `Post`, `DoJSON`, `PostForm`), or as soon as headers arrive for raw streaming calls (`DoRaw`, `Stream`, `Download`). An error returned by either hook ends the operation.

## Stream responses and cancel downloads

`Get`, `Post` and `DoJSON` buffer the full response body in memory under `Config.Timeout`. For large files, exports or long-lived streams, use `DoRaw`, `Stream` or `Download`. Streaming calls make one attempt. By default, `Config.Timeout` limits dispatch through receipt of the response headers. Once the headers arrive, a long download can continue until your context ends. To set a budget for the entire transfer, including the body, pass `httpclient.WithTimeout` or a context with a deadline.

With `DoRaw`, you own the unbuffered `*httpclient.RawResponse` body, including error responses. Close it to release the connection, timer and trace span.

```go
resp, err := client.DoRaw(ctx, http.MethodGet, "/exports/trails.csv", nil,
	httpclient.WithBearer(token))
if err != nil {
	return err
}
defer resp.Close()

if err := resp.ErrOnStatus(64 << 10); err != nil {
	return err
}
_, err = io.Copy(dst, resp.Body)
```

`Stream` checks for a 2xx response and closes the body when your callback returns. `Download` streams a `GET` directly into an `io.Writer`. Here a context deadline bounds the transfer.

```go
dlCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
defer cancel()

written, headers, err := client.Download(dlCtx, "/archives/map.tar.gz", file)
if err != nil {
	return err
}
_ = written
_ = headers
```

## Submit forms and multipart uploads

Send `application/x-www-form-urlencoded` requests with `PostForm`, `DoForm` or `PostFormRaw`.

```go
tokenRes, err := httpclient.PostForm[TokenResponse](ctx, client, "/oauth/token", url.Values{
	"grant_type": {"client_credentials"},
	"scope":      {"trails:read"},
})
```

Build `multipart/form-data` uploads with `NewMultipartForm`. Use `AddFileBytes` for small in-memory payloads that can be replayed across retries, or `AddFile` with an `io.Reader` to pipe large files in one attempt without buffering the full upload in memory.

```go
form := httpclient.NewMultipartForm().
	SetField("trail", "cedar-ridge").
	AddFile("photo", "bridge.jpg", fileReader, "image/jpeg")

uploaded, err := httpclient.PostMultipart[UploadReceipt](ctx, client, "/uploads", form)
```

For an upload with a streaming reader, `PostMultipart` applies the timeout through the final response body read. Use `client.PostMultipartRaw` for a streaming response and close it when finished. The same header and body deadline rules as `DoRaw` apply.

For a source that may block, use a reader whose `Close` can run concurrently with `Read` and unblock it, such as an `io.PipeReader`. Forest calls `Close` on the active file source if the upload is interrupted. You still own the source after a successful upload. Cancellation returns promptly even with a plain `io.Reader`, but its producer goroutine can stay inside `Read` until the source supplies data or ends. Wait for that read to finish before reusing the source.

## Open outbound WebSocket connections

Use `client.DialWebSocket` to connect to a WebSocket endpoint using the maintained `github.com/coder/websocket` package without building a separate protocol stack. Relative paths resolve against `Config.BaseURL` (converting `http`/`https` to `ws`/`wss`), applying default headers, `CallOption`s, request interceptors, W3C `traceparent` headers and the client's transport. An interceptor can also change the request URL, query and host. An explicit `WebSocketOptions.Host` takes precedence. `Config.Timeout` or a per-call `WithTimeout` bounds only the upgrade handshake.

```go
conn, resp, err := client.DialWebSocket(ctx, "/ws", &httpclient.WebSocketOptions{
	Subprotocols: []string{"forest.v1"},
	ReadLimit:    1 << 20,
}, httpclient.WithBearer(token))
if err != nil {
	return err
}
defer conn.CloseNow()

_ = resp.StatusCode // 101 Switching Protocols
if err := wsjson.Write(ctx, conn, map[string]any{"event": "ping"}); err != nil {
	return err
}
var msg map[string]any
if err := wsjson.Read(ctx, conn, &msg); err != nil {
	return err
}
_ = conn.Close(websocket.StatusNormalClosure, "done")
```

The caller owns `*websocket.Conn` and must close it via `CloseNow` or `Close`. Per `github.com/coder/websocket`, `resp.Body` does not need to be closed.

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
