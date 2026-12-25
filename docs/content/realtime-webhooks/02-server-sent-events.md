# Resume server-sent events

Push trail conditions to a browser, resume delivery from a retained event ID and release the subscription when a visitor closes the page.

## Give each update a stable ID

A weather board displays the latest trail report. It sends no messages back over the connection. A server-sent event stream fits that pattern. The server can send a report immediately, flush each update, and use ordinary HTTP routing and authorization.

Decide what an ID means before opening a connection. Here it is the position of a report in an append-only log. When a browser reconnects after report 41, it can identify its last event. Forest exposes that value through [LastEventID](/reference/forest#Ctx.LastEventID). Your application looks up and sends later reports. Forest provides the stream format and the header accessor. You supply retention and replay.

## Mount a replayable stream

Have one subscription method provide both pending and future reports. It must start strictly after the supplied ID. Use the empty ID to select an initial snapshot or another documented starting point. The returned cleanup callback should unsubscribe the client and stop any producer goroutine.

```go
package example

import (
	"context"
	"time"

	"github.com/nuulabhq/goforest"
)

type Subscribe func(ctx context.Context, after string) (<-chan forest.SSEEvent, func(), error)

func MountReports(r *forest.Router, subscribe Subscribe) {
	r.GET("/reports", func(c *forest.Ctx) error {
		ctx, cancel := context.WithCancel(c.Context())
		defer cancel()
		events, stop, err := subscribe(ctx, c.LastEventID())
		if err != nil {
			return err
		}
		defer func() { cancel(); stop() }()
		stream, err := c.SSE()
		if err != nil {
			return err
		}
		if err := stream.Comment("connected"); err != nil {
			return err
		}
		return stream.StreamChannel(ctx, events, 20*time.Second)
	})
}
```

Register `MountReports(app.Router(), reports.Subscribe)`. The producer should send `forest.SSEEvent{ID: "42", Event: "report", Data: "bridge open"}` for each new observation, assigning a different ID to every stored event. An expired cursor can return a structured error while the subscription is being created. After `SSE` writes the response headers, the client already has a live stream.

Inspect a resumed connection from a terminal. Disable response buffering in curl so the first event is visible before the stream closes.

```bash
curl -N -H 'Last-Event-ID: 41' http://127.0.0.1:8080/reports
```

If report 42 exists, the client should see a connection comment and the next report, followed by new arrivals or periodic keepalive comments. A reconnect may repeat the last item the browser processed. Use the event ID to reconcile the current display.

## Connect a browser

For a running server with the route above and an element named `report`, listen for the exact named event. Close the connection when the page no longer needs updates.

```js
const feed = new EventSource('/reports')
const report = document.getElementById('report')
feed.addEventListener('report', event => {
  report.textContent = event.data
})
window.addEventListener('pagehide', () => feed.close(), { once: true })
feed.onerror = () => {
  console.warn('Report connection state', feed.readyState)
}
```

In a single-page application, also close the feed when the view unmounts. Use `SendJSON` for named JSON packets, then parse `event.data` in the listener. Use [SendEvent](/reference/forest#SSEStream.SendEvent) with a serialized `Data` string when you also need an ID or a retry interval. `Send` and `SendJSON` omit those fields.

## Move from a finite log to live delivery

1. Authorize the feed and validate its cursor before calling `SSE`. That method writes HTTP 200 and flushes immediately. Decide how readers recover when their cursor predates retained history. The test returns 400, while a browser application could request a fresh snapshot.
2. Coordinate the history query with the live subscription. Capture a shared log position or subscribe first and discard IDs already delivered during replay. Otherwise an update arriving between those steps can disappear.
3. Give each subscriber a bounded queue. [StreamChannel](/reference/forest#SSEStream.StreamChannel) returns when its channel closes, the request context ends, or writing fails. Make the producer observe cancellation as well and unsubscribe on return.
4. Set a positive keepalive duration when the connection can sit idle. Omitting the duration disables the periodic comments. When events arrive in batches, inspect middleware and proxy buffering. Forest flushes each frame and sets `X-Accel-Buffering: no`, but the wrapped response writer must support `http.Flusher`.

```bash
go test . -run TestUploadsStreamingSSEViewsSerializationAndRawBody -v
```

For another application of streaming, see [model output in a browser](/docs/ai-workflows-mcp/streaming). For bidirectional messaging, continue with [WebSocket rooms](/docs/realtime-webhooks/websockets).

## Test the reconnect boundary

Save `reports_test.go` and run `go test -v /path/to/reports_test.go` from the Forest checkout. This test replaces a live feed with two retained reports and a closed channel. The response recorder captures the complete stream without a browser or an open port.

```go
package example_test

import (
	"net/http/httptest"
	"testing"
	"time"

	forest "github.com/nuulabhq/goforest"
	foresttest "github.com/nuulabhq/goforest/testing"
)

func TestResumeReports(t *testing.T) {
	reports := []forest.SSEEvent{
		{ID: "41", Event: "report", Data: "rain"},
		{ID: "42", Event: "report", Data: "sunny\nbridge open", Retry: 2 * time.Second},
	}
	routes := forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/reports", func(c *forest.Ctx) error {
			start := 0
			if cursor := c.LastEventID(); cursor != "" {
				start = -1
				for i, item := range reports {
					if item.ID == cursor {
						start = i + 1
						break
					}
				}
				if start < 0 {
					return forest.BadRequest("unknown report ID")
				}
			}
			stream, err := c.SSE()
			if err != nil {
				return err
			}
			if err := stream.Comment("connected"); err != nil {
				return err
			}
			pending := make(chan forest.SSEEvent, len(reports))
			for _, report := range reports[start:] {
				pending <- report
			}
			close(pending)
			return stream.StreamChannel(c.Context(), pending, 15*time.Second)
		})
	})
	app := foresttest.New(t, []*forest.Module{
		forest.NewModule("reports").Controllers(routes),
	}).Start()
	req := httptest.NewRequest("GET", "/reports", nil)
	req.Header.Set("Last-Event-ID", "41")
	w := httptest.NewRecorder()
	app.App().ServeHTTP(w, req)
	if !w.Flushed || w.Code != 200 || w.Header().Get("Content-Type") != "text/event-stream; charset=utf-8" {
		t.Fatalf("stream was not established: %d %v", w.Code, w.Header())
	}
	want := ": connected\n\nid: 42\nevent: report\nretry: 2000\n" +
		"data: sunny\ndata: bridge open\n\n"
	if w.Body.String() != want {
		t.Fatalf("unexpected frames %q", w.Body.String())
	}
	app.Get("/reports").Header("Last-Event-ID", "expired").Do().ExpectStatus(400)
}
```

The output contains just report 42. Its two lines become separate `data` fields within one event. `Retry` is a Go duration written in milliseconds. The initial colon line is a comment. It passes through the connection without becoming a report in the browser.
