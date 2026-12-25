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

## Diagnose missing broadcasts

With a [WSAdapter](/reference/forest#WSAdapter) configured, `To(room).Emit` publishes through the adapter. Call `StartAdapter` with a lifecycle context on each node and ensure the subscription also receives that node's own messages. Local delivery happens through the subscription callback. Instrument publish failures inside the adapter because `Emit` has no error return. Presence snapshots remain local.

```bash
go test . -run TestWSGatewayEventsRoomsPresenceAndGuards -v
```

Explore the [realtime chat example](/examples/09_realtime_chat) or use [server-sent events](/docs/realtime-webhooks/server-sent-events) for one-way updates.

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
