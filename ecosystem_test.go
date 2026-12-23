package forest_test

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
)

func TestTransientFactorySignedURLsAndOpenAPITryItOut(t *testing.T) {
	var counter atomic.Int32
	type ephemeral struct{ ID int32 }

	mod := forest.NewModule("corex").
		Providers(forest.TransientFactory(func(_ *forest.Container) (*ephemeral, error) {
			return &ephemeral{ID: counter.Add(1)}, nil
		})).
		Controllers(forest.ControllerFunc(func(r *forest.Router) {
			r.GET("/ephemeral", func(c *forest.Ctx) error {
				a, err := forest.Inject[*ephemeral](c)
				if err != nil {
					return err
				}
				b, err := forest.Inject[*ephemeral](c)
				if err != nil {
					return err
				}
				return c.OK(map[string]int32{"a": a.ID, "b": b.ID})
			})
			r.GET("/download/:id", func(c *forest.Ctx) error {
				return c.OK(map[string]string{"file": c.Param("id")})
			}).
				Guards(forest.SignedURLGuard("new-secret", "old-secret")).
				Security("apiKeyAuth").
				Response(403, "Invalid or expired signature").
				Summary("Download signed file")
		}))

	app := forest.New([]*forest.Module{mod}, forest.WithOpenAPI(forest.OpenAPIConfig{
		Title: "Timber API",
	}))
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// 1. TransientFactory creates a brand-new instance on every Resolve
	eRec := httptest.NewRecorder()
	app.ServeHTTP(eRec, httptest.NewRequest(http.MethodGet, "/ephemeral", nil))
	if eRec.Code != 200 || !strings.Contains(eRec.Body.String(), `"a":1,"b":2`) {
		t.Fatalf("expected transient distinct IDs 1 & 2, got %d %s", eRec.Code, eRec.Body.String())
	}

	// 2. SignedURL + secret rotation + tamper rejection + expiry
	signed, err := forest.TemporarySignedURL("/download/invoice42?format=pdf", "old-secret", time.Minute)
	if err != nil {
		t.Fatalf("TemporarySignedURL: %v", err)
	}
	okRec := httptest.NewRecorder()
	app.ServeHTTP(okRec, httptest.NewRequest(http.MethodGet, signed, nil))
	if okRec.Code != 200 || !strings.Contains(okRec.Body.String(), `"file":"invoice42"`) {
		t.Fatalf("valid signed URL failed: %d %s", okRec.Code, okRec.Body.String())
	}

	// Tampered param -> 403
	tampered := strings.Replace(signed, "invoice42", "invoice99", 1)
	badRec := httptest.NewRecorder()
	app.ServeHTTP(badRec, httptest.NewRequest(http.MethodGet, tampered, nil))
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on tampered signed URL, got %d", badRec.Code)
	}

	// Expired URL -> error
	if err := forest.VerifySignedURL("/download/x?expires=1&signature=deadbeef", "old-secret"); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expected expired error, got %v", err)
	}

	// 3. OpenAPI spec includes apiKeyAuth + custom 403 response + interactive vanilla /docs
	spec := app.OpenAPISpec()
	rawSpec, _ := json.Marshal(spec)
	if !strings.Contains(string(rawSpec), `"apiKeyAuth"`) || !strings.Contains(string(rawSpec), `"Invalid or expired signature"`) {
		t.Fatalf("OpenAPI spec missing security/response metadata: %s", string(rawSpec))
	}
	docsRec := httptest.NewRecorder()
	app.ServeHTTP(docsRec, httptest.NewRequest(http.MethodGet, "/docs", nil))
	if docsRec.Code != 200 || !strings.Contains(docsRec.Body.String(), "Send Request") {
		t.Fatalf("expected interactive /docs Try-It-Out UI, got %d", docsRec.Code)
	}
}

func TestWSGatewayEventsRoomsPresenceAndGuards(t *testing.T) {
	type chatDTO struct {
		Text string `json:"text" validate:"required,min=2"`
	}

	gw := forest.NewWSGateway(
		forest.WithWSChannelAuth(func(client *forest.WSClient, room string) (any, bool) {
			if room == "private-forbidden" {
				return nil, false
			}
			return map[string]string{"name": "gopher"}, true
		}),
	)
	forest.OnTyped(gw, "chat", func(client *forest.WSClient, req chatDTO) (any, error) {
		gw.To("presence-lobby").Emit("chat:msg", map[string]string{"from": client.ID, "text": req.Text})
		return map[string]bool{"delivered": true}, nil
	}, func(client *forest.WSClient, msg forest.WSMessage) error {
		if client.Ctx.Query("role") != "member" {
			return forest.Forbidden("members only")
		}
		return nil
	})

	app := forest.New([]*forest.Module{
		forest.NewModule("rt").Controllers(forest.ControllerFunc(func(r *forest.Router) {
			r.GET("/ws", gw.Handler())
		})),
	})
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	srv := httptest.NewServer(app)
	defer srv.Close()

	// Dial real RFC 6455 WebSocket connection
	wsClient := dialTestWS(t, srv.Listener.Addr().String(), "/ws?role=member")
	defer wsClient.Close()

	// 1. Join forbidden private channel -> error frame
	wsClient.writeJSON(t, forest.WSMessage{Event: "join", Room: "private-forbidden", AckID: "1"})
	rep := wsClient.readReply(t)
	if rep.Event != "error" || rep.AckID != "1" {
		t.Fatalf("expected error on forbidden private channel, got %+v", rep)
	}

	// 2. Join presence-lobby -> receives presence:join + ack
	wsClient.writeJSON(t, forest.WSMessage{Event: "join", Room: "presence-lobby", AckID: "2"})
	r1 := wsClient.readReply(t)
	r2 := wsClient.readReply(t)
	if r1.Event != "presence:join" && r2.Event != "presence:join" {
		t.Fatalf("expected presence:join event, got %+v and %+v", r1, r2)
	}
	if len(gw.Presence("presence-lobby")) != 1 {
		t.Fatalf("expected 1 presence member, got %d", len(gw.Presence("presence-lobby")))
	}

	// 3. Invalid typed DTO (text too short) -> validation error frame
	wsClient.writeJSON(t, forest.WSMessage{Event: "chat", Data: json.RawMessage(`{"text":"a"}`), AckID: "3"})
	valErr := wsClient.readReply(t)
	if valErr.Event != "error" || valErr.AckID != "3" {
		t.Fatalf("expected validation error frame, got %+v", valErr)
	}

	// 4. Valid typed chat -> receives room broadcast + ack
	wsClient.writeJSON(t, forest.WSMessage{Event: "chat", Data: json.RawMessage(`{"text":"hello forest"}`), AckID: "4"})
	m1 := wsClient.readReply(t)
	m2 := wsClient.readReply(t)
	eventsSeen := map[string]bool{m1.Event: true, m2.Event: true}
	if !eventsSeen["chat:msg"] || !eventsSeen["chat:ack"] {
		t.Fatalf("expected chat:msg and chat:ack, got %+v and %+v", m1, m2)
	}
}

type rawWSClient struct {
	conn net.Conn
	br   *bufio.Reader
}

func dialTestWS(t *testing.T, addr, path string) *rawWSClient {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	key := base64.StdEncoding.EncodeToString([]byte("1234567890123456"))
	req := "GET " + path + " HTTP/1.1\r\nHost: " + addr + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: " + key + "\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatalf("write handshake: %v", err)
	}
	br := bufio.NewReader(conn)
	status, err := br.ReadString('\n')
	if err != nil || !strings.Contains(status, "101") {
		t.Fatalf("expected 101 handshake, got %q err=%v", status, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil || line == "\r\n" {
			break
		}
	}
	_ = sha1.New()
	return &rawWSClient{conn: conn, br: br}
}

func (c *rawWSClient) Close() { _ = c.conn.Close() }

func (c *rawWSClient) writeJSON(t *testing.T, v any) {
	t.Helper()
	payload, _ := json.Marshal(v)
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	var hdr []byte
	hdr = append(hdr, 0x81) // FIN + text
	n := len(payload)
	if n < 126 {
		hdr = append(hdr, byte(0x80|n))
	} else {
		hdr = append(hdr, 0x80|126, byte(n>>8), byte(n))
	}
	hdr = append(hdr, mask[:]...)
	masked := make([]byte, n)
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	if _, err := c.conn.Write(append(hdr, masked...)); err != nil {
		t.Fatalf("ws write: %v", err)
	}
}

func (c *rawWSClient) readReply(t *testing.T) forest.WSReply {
	t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var hdr [2]byte
	if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
		t.Fatalf("ws read hdr: %v", err)
	}
	length := uint64(hdr[1] & 0x7F)
	if length == 126 {
		var ext [2]byte
		_, _ = io.ReadFull(c.br, ext[:])
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(c.br, buf); err != nil {
		t.Fatalf("ws read body: %v", err)
	}
	var rep forest.WSReply
	if err := json.Unmarshal(buf, &rep); err != nil {
		t.Fatalf("ws unmarshal %q: %v", string(buf), err)
	}
	return rep
}
