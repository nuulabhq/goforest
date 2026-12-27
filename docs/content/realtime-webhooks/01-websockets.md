# Build a WebSocket room

Build an authenticated crew room, check membership on each post and let the client distinguish a broadcast from the reply to its own message.

## Decide who receives each frame

A trail crew sends an update to everyone in a shared room. The author wants confirmation that the server accepted the update. Everyone currently connected to the room, including the author, wants the new message. Those are two separate frames. Treat them differently in your client or each author may see their own update twice.

A [WSGateway](/reference/forest#WSGateway) receives an envelope containing `event` and optional `room`, `data` and `ack_id` fields. The gateway handles `join`, `leave` and `presence` itself. Register your application events with `On` or [OnTyped](/reference/forest#OnTyped). The latter decodes the `data` field into your request type and runs Forest validation before invoking your handler.

## Mount an authenticated room

Give your application a gateway per event vocabulary. Here the HTTP guard supplies a principal, the room check decides whether it can join, and the post handler checks current membership before publishing. The `canPost` callback can reflect a permission change during an open connection.

```go
package example

import (
	"slices"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
)

type Update struct {
	Text string `json:"text" validate:"required,min=2,max=500"`
}

func MountCrew(r *forest.Router, tokens *auth.JWT, canPost func(string) bool) *forest.WSGateway {
	const room = "presence-crew"
	gw := forest.NewWSGateway(forest.WithWSChannelAuth(
		func(client *forest.WSClient, name string) (any, bool) {
			p, ok := auth.PrincipalFromCtx(client.Ctx)
			return "crew member", ok && p.Subject != "" && name == room && canPost(p.Subject)
		}))
	forest.OnTyped(gw, "post", func(client *forest.WSClient, update Update) (any, error) {
		p, ok := auth.PrincipalFromCtx(client.Ctx)
		if !ok || !slices.Contains(client.Rooms(), room) || !canPost(p.Subject) {
			return nil, forest.Forbidden("crew membership required")
		}
		gw.To(room).Emit("update", update)
		return "accepted", nil
	})
	r.GET("/crew", gw.Handler()).Guards(auth.JWTGuard(tokens))
	return gw
}
```

Use a client that can send the bearer header during the HTTP upgrade. A browser using the native WebSocket API can use an authenticated cookie session guard instead. Account for the lifetime of the connection when deciding when to recheck the session.

Send the join frame first. Wait for the acknowledgement with the same ID before submitting the post.

```json
{"event":"join","room":"presence-crew","ack_id":"j"}
```

```json
{"event":"post","data":{"text":"bridge open"},"ack_id":"p"}
```

A valid post produces an `update` in the room and a `post:ack` for the author. The room is fixed by the server. A sender cannot redirect a post by changing a field in the submitted text.

## Understand the access checks

The gateway receives an authenticated HTTP request before upgrading. It checks the verified account again when the visitor joins the crew room or submits a post. Use `WithWSOnConnect` to store any per-connection metadata with `Set` and read it through `Get`.

- Names beginning with `private-` or `presence-` require [WithWSChannelAuth](/reference/forest#WithWSChannelAuth). With no callback these joins fail. Ordinary room names skip that check.
- The callback's first result becomes visible presence information. Use a display name or another public value. The built-in `presence` request looks up a room directly, without checking the requester's membership.
- Built-in actions run before the gateway's global event guards. For registered application events the global guards run first, followed by the event's guards, then decoding and validation for typed handlers. Check permission to publish separately from permission to join.
- Disconnect removes the client from local rooms. A new connection gets a new client ID. Rejoin rooms and rebuild any local presence display on reconnect.

## Negotiate subprotocols and bound fragmented messages

In the checkout after v0.8.0, use gateway options or [WSUpgradeOptions](/reference/forest#WSUpgradeOptions) on a direct `ctx.UpgradeWebSocketWith` call. Upgrades require the standard Go HTTP engine. Use the browser's page origin in the allowlist, including the port for local development.

```go
gw := forest.NewWSGateway(
	forest.WithWSUpgradeOptions(forest.WSUpgradeOptions{
		CheckOrigin: func(r *http.Request) bool {
			values := r.Header.Values("Origin")
			return len(values) == 1 && values[0] == "https://app.example.org"
		},
		MaxFragments: 64,
	}),
	forest.WithWSSubprotocols("forest.v2", "forest.v1"),
	forest.WithWSLimits(64<<10, 1<<20), // 64 KiB max frame, 1 MiB max reassembled message
	forest.WithWSHeartbeat(30*time.Second, 10*time.Second),
	forest.WithWSWriteTimeout(5*time.Second),
)
```

This example requires a browser origin. A missing or disallowed origin returns `403` before the upgrade. The callback is optional. A Go client may omit `Origin`, so decide which clients are allowed and keep the authentication guard in place. The server requires WebSocket version 13 and a valid 16-byte handshake nonce encoded in base64.

Use `WithWSSubprotocols` to list server preferences. Set `RequireSubprotocol: true` in the upgrade options to reject a request with no shared token. Read the chosen token from `client.Subprotocol()` or `conn.Subprotocol()`.

By default, the frame and reassembled message limits are 16 MiB each. A message may contain up to 1,024 data frames, including empty continuations. This example lowers the limits to 64 KiB per frame, 1 MiB per message and 64 fragments. Forest handles interleaved ping and pong frames while assembling the message. A valid fragmented JSON event reaches its handler once.

## Drain a gateway on shutdown

The gateway handles one event at a time per connection. During a synchronous callback, the reader cannot process a queued pong. The gateway gives the reader time to resume before declaring a heartbeat timeout. Bound handler work separately and set a write timeout for peers that stop reading. With a direct `WSConn`, keep calling `ReadMessage` to process control frames.

Call `gw.Shutdown(ctx)` from a shutdown hook with a deadline. Forest rejects new upgrades with `503`, attempts a `1001 Going Away` close on each connection concurrently, and waits for handlers and disconnect callbacks. A stalled writer may see a transport close instead of a close frame. An expired deadline ends the wait. A subsequent shutdown call can wait for remaining callbacks to finish.

## Diagnose missing broadcasts

With a [WSAdapter](/reference/forest#WSAdapter) configured, `To(room).Emit` publishes through the adapter. Call `StartAdapter` with a lifecycle context on each node and ensure the subscription also receives that node's own messages. Local delivery happens through the subscription callback. Instrument publish failures inside the adapter because `Emit` has no error return. Presence snapshots remain local.

```bash
go test -race . -run TestWS -v
```

Explore the [realtime chat example](/examples/09_realtime_chat) or use [server-sent events](/docs/realtime-webhooks/server-sent-events) for one-way updates.

## Connect from a Go client

Use [httpclient.Client.DialWebSocket](/reference/httpclient#Client.DialWebSocket) (backed by `github.com/coder/websocket`) to dial a Forest gateway with subprotocol negotiation, bearer authentication, request interceptors, and W3C trace propagation while keeping explicit ownership of the connection:

```go
client := httpclient.New(httpclient.Config{
	BaseURL: "https://api.example.org",
	Timeout: 5 * time.Second, // bounds the handshake only, not the open socket
})
conn, _, err := client.DialWebSocket(ctx, "/crew", &httpclient.WebSocketOptions{
	Subprotocols: []string{"forest.v2", "forest.v1"},
	ReadLimit:    1 << 20,
}, httpclient.WithBearer(token))
if err != nil {
	return err
}
defer conn.CloseNow()

if err := wsjson.Write(ctx, conn, forest.WSMessage{Event: "join", Room: "presence-crew", AckID: "j"}); err != nil {
	return err
}
var reply forest.WSReply
if err := wsjson.Read(ctx, conn, &reply); err != nil {
	return err
}
_ = conn.Close(websocket.StatusNormalClosure, "done")
```

## Exercise the complete handshake

For this protocol check the local fixture grants the test client access to one room. Authentication and membership checks belong on the deployed gateway as shown above.

Save `crew_test.go` and run `go test -v /path/to/crew_test.go` from the Forest checkout. This opens a temporary loopback listener because upgrading a connection requires an HTTP writer that implements `http.Hijacker`. The test uses the WebSocket client from the checkout's existing `golang.org/x/net` dependency.

```go
package example_test

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	forest "github.com/nuulabhq/goforest"
	foresttest "github.com/nuulabhq/goforest/testing"
	"golang.org/x/net/websocket"
)

func TestCrewRoom(t *testing.T) {
	const room = "presence-crew"
	type update struct {
		Text string `json:"text" validate:"required,min=2"`
	}
	gw := forest.NewWSGateway(forest.WithWSChannelAuth(
		func(_ *forest.WSClient, name string) (any, bool) {
			return "ranger", name == room
		},
	))
	forest.OnTyped(gw, "post", func(c *forest.WSClient, req update) (any, error) {
		if !slices.Contains(c.Rooms(), room) {
			return nil, forest.Forbidden("join the crew first")
		}
		gw.To(room).Emit("update", req)
		return "accepted", nil
	})
	routes := forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/crew", gw.Handler())
	})
	app := foresttest.New(t, []*forest.Module{
		forest.NewModule("crew").Controllers(routes),
	}).Start()
	srv := httptest.NewServer(app.App())
	defer srv.Close()
	conn, err := websocket.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/crew", "", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}

	exchange := func(msg forest.WSMessage, want ...string) {
		t.Helper()
		if err := websocket.JSON.Send(conn, msg); err != nil {
			t.Fatal(err)
		}
		for _, event := range want {
			var reply forest.WSReply
			if err := websocket.JSON.Receive(conn, &reply); err != nil {
				t.Fatal(err)
			}
			if reply.Event != event {
				t.Fatalf("want %s, got %+v", event, reply)
			}
			if event != "update" && event != "presence:join" && reply.AckID != msg.AckID {
				t.Fatalf("wrong correlation ID for %s", event)
			}
		}
	}
	exchange(forest.WSMessage{Event: "join", Room: room, AckID: "j"}, "presence:join", "ack")
	if len(gw.Presence(room)) != 1 {
		t.Fatal("missing crew member")
	}
	exchange(forest.WSMessage{Event: "post", AckID: "a",
		Data: json.RawMessage(`{"text":"x"}`)}, "error")
	exchange(forest.WSMessage{Event: "post", AckID: "b",
		Data: json.RawMessage(`{"text":"bridge open"}`)}, "update", "post:ack")
}
```

In this single-client, local test, publishing to the room completes before the handler returns an acknowledgement. A client with multiple speakers or a remote adapter can receive unrelated frames between the two. Keep pending requests in a map by `ack_id`. Append only `update` frames to the conversation. A successful acknowledgement means the handler accepted the post. It says nothing about individual recipients reading it.
