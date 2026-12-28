package forest_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/nuulabhq/goforest"
	xws "golang.org/x/net/websocket"
)

type rawFrameConn struct {
	conn net.Conn
	br   *bufio.Reader
}

func dialRawRFC6455(t *testing.T, addr, path string, extraHeaders map[string]string) (*rawFrameConn, *http.Response) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	var keyBytes [16]byte
	_, _ = rand.Read(keyBytes[:])
	key := base64.StdEncoding.EncodeToString(keyBytes[:])

	var req strings.Builder
	req.WriteString("GET " + path + " HTTP/1.1\r\n")
	req.WriteString("Host: " + addr + "\r\n")
	req.WriteString("Upgrade: websocket\r\n")
	req.WriteString("Connection: Upgrade\r\n")
	req.WriteString("Sec-WebSocket-Key: " + key + "\r\n")
	if _, hasVer := extraHeaders["Sec-WebSocket-Version"]; !hasVer {
		req.WriteString("Sec-WebSocket-Version: 13\r\n")
	}
	for k, v := range extraHeaders {
		req.WriteString(k + ": " + v + "\r\n")
	}
	req.WriteString("\r\n")

	if _, err := conn.Write([]byte(req.String())); err != nil {
		_ = conn.Close()
		t.Fatalf("write handshake: %v", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = conn.Close()
		t.Fatalf("read handshake response: %v", err)
	}
	return &rawFrameConn{conn: conn, br: br}, resp
}

func (c *rawFrameConn) Close() { _ = c.conn.Close() }

func (c *rawFrameConn) writeFrame(t *testing.T, fin bool, opcode forest.WSOpcode, masked bool, payload []byte) {
	t.Helper()
	b0 := byte(opcode) & 0x0F
	if fin {
		b0 |= 0x80
	}
	var hdr []byte
	hdr = append(hdr, b0)
	maskBit := byte(0)
	if masked {
		maskBit = 0x80
	}
	n := len(payload)
	switch {
	case n <= 125:
		hdr = append(hdr, maskBit|byte(n))
	case n <= 65535:
		hdr = append(hdr, maskBit|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, maskBit|127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		hdr = append(hdr, ext[:]...)
	}

	out := append([]byte(nil), payload...)
	if masked {
		var mask [4]byte
		_, _ = rand.Read(mask[:])
		hdr = append(hdr, mask[:]...)
		for i := range out {
			out[i] ^= mask[i&3]
		}
	}
	if _, err := c.conn.Write(append(hdr, out...)); err != nil {
		t.Fatalf("write frame: %v", err)
	}
}

func (c *rawFrameConn) readFrame(t *testing.T, timeout time.Duration) (bool, forest.WSOpcode, []byte) {
	t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(timeout))
	defer c.conn.SetReadDeadline(time.Time{})

	var hdr [2]byte
	if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
		t.Fatalf("read frame header: %v", err)
	}
	fin := (hdr[0] & 0x80) != 0
	op := forest.WSOpcode(hdr[0] & 0x0F)
	n := uint64(hdr[1] & 0x7F)
	switch n {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			t.Fatalf("read ext16: %v", err)
		}
		n = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			t.Fatalf("read ext64: %v", err)
		}
		n = binary.BigEndian.Uint64(ext[:])
	}
	payload := make([]byte, n)
	if n > 0 {
		if _, err := io.ReadFull(c.br, payload); err != nil {
			t.Fatalf("read payload: %v", err)
		}
	}
	return fin, op, payload
}

func newWSAppServer(t *testing.T, register func(*forest.Router)) *httptest.Server {
	t.Helper()
	app := forest.New([]*forest.Module{
		forest.NewModule("ws").Controllers(forest.ControllerFunc(register)),
	})
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("app.Init: %v", err)
	}
	srv := httptest.NewServer(app)
	t.Cleanup(srv.Close)
	return srv
}

func TestWSContinuationReassemblyInterleavedControlAndLimits(t *testing.T) {
	serverErrs := make(chan error, 8)
	srv := newWSAppServer(t, func(r *forest.Router) {
		r.GET("/ws", func(ctx *forest.Ctx) error {
			ws, err := ctx.UpgradeWebSocketWith(forest.WSUpgradeOptions{
				MaxFrameSize:   64,
				MaxMessageSize: 160,
				MaxFragments:   4,
			})
			if err != nil {
				return err
			}
			defer ws.Close()
			for {
				op, data, err := ws.ReadMessage()
				if err != nil {
					serverErrs <- err
					return nil
				}
				if err := ws.WriteFrame(op, data); err != nil {
					return nil
				}
			}
		})
	})

	addr := srv.Listener.Addr().String()

	t.Run("fragmented UTF-8 with interleaved ping and pong", func(t *testing.T) {
		c, resp := dialRawRFC6455(t, addr, "/ws", nil)
		defer c.Close()
		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("expected 101, got %d", resp.StatusCode)
		}

		// Split a multi-byte UTF-8 rune (€ = 0xE2 0x82 0xAC) across continuation frames
		// and interleave Ping + Pong control frames mid-message.
		full := []byte("price=€" + strings.Repeat("a", 100))
		part1 := full[:7]   // ends with 0xE2 (first byte of €)
		part2 := full[7:60] // starts with 0x82 0xAC
		part3 := full[60:]

		c.writeFrame(t, false, forest.WSText, true, part1)
		c.writeFrame(t, true, forest.WSPing, true, []byte("mid-ping"))
		c.writeFrame(t, false, forest.WSContinuation, true, part2)
		c.writeFrame(t, true, forest.WSPong, true, []byte("unsolicited-pong"))
		c.writeFrame(t, true, forest.WSContinuation, true, part3)

		// Expect Pong reply to interleaved Ping, then echoed full text message.
		fin, op, pongPayload := c.readFrame(t, 2*time.Second)
		if !fin || op != forest.WSPong || string(pongPayload) != "mid-ping" {
			t.Fatalf("expected pong for mid-ping, got fin=%v op=%v payload=%q", fin, op, pongPayload)
		}
		fin, op, echoed := c.readFrame(t, 2*time.Second)
		if !fin || op != forest.WSText || !bytes.Equal(echoed, full) {
			t.Fatalf("expected reassembled %d bytes, got fin=%v op=%v len=%d", len(full), fin, op, len(echoed))
		}
		c.Close()
		<-serverErrs // wait for EOF from cleanly closed connection
	})

	t.Run("frame limit enforced separately from message limit", func(t *testing.T) {
		c, resp := dialRawRFC6455(t, addr, "/ws", nil)
		defer c.Close()
		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("expected 101, got %d", resp.StatusCode)
		}

		// 80 bytes > MaxFrameSize(64) even though < MaxMessageSize(160)
		c.writeFrame(t, true, forest.WSBinary, true, bytes.Repeat([]byte("x"), 80))

		_, op, payload := c.readFrame(t, 2*time.Second)
		code, _, ok := forest.ParseClosePayload(payload)
		if op != forest.WSClose || !ok || code != forest.WSCloseMessageTooBig {
			t.Fatalf("expected close 1009, got op=%v code=%d ok=%v", op, code, ok)
		}
		err := <-serverErrs
		if !errors.Is(err, forest.ErrWSFrameTooLarge) {
			t.Fatalf("expected ErrWSFrameTooLarge, got %v", err)
		}
	})

	t.Run("message limit enforced across continuation frames", func(t *testing.T) {
		c, resp := dialRawRFC6455(t, addr, "/ws", nil)
		defer c.Close()
		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("expected 101, got %d", resp.StatusCode)
		}

		// 3 frames x 60 bytes = 180 > MaxMessageSize(160), each <= MaxFrameSize(64)
		chunk := bytes.Repeat([]byte("b"), 60)
		c.writeFrame(t, false, forest.WSBinary, true, chunk)
		c.writeFrame(t, false, forest.WSContinuation, true, chunk)
		c.writeFrame(t, true, forest.WSContinuation, true, chunk)

		_, op, payload := c.readFrame(t, 2*time.Second)
		code, _, ok := forest.ParseClosePayload(payload)
		if op != forest.WSClose || !ok || code != forest.WSCloseMessageTooBig {
			t.Fatalf("expected close 1009, got op=%v code=%d ok=%v", op, code, ok)
		}
		err := <-serverErrs
		if !errors.Is(err, forest.ErrWSMessageTooLarge) {
			t.Fatalf("expected ErrWSMessageTooLarge, got %v", err)
		}
	})

	t.Run("fragment count limit enforced", func(t *testing.T) {
		c, resp := dialRawRFC6455(t, addr, "/ws", nil)
		defer c.Close()
		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("expected 101, got %d", resp.StatusCode)
		}

		// 5 fragments of 2 bytes = 10 bytes (< 160), exceeds MaxFragments(4)
		c.writeFrame(t, false, forest.WSText, true, []byte("ab"))
		c.writeFrame(t, false, forest.WSContinuation, true, []byte("cd"))
		c.writeFrame(t, false, forest.WSContinuation, true, []byte("ef"))
		c.writeFrame(t, false, forest.WSContinuation, true, []byte("gh"))
		c.writeFrame(t, true, forest.WSContinuation, true, []byte("ij"))

		_, op, payload := c.readFrame(t, 2*time.Second)
		code, _, ok := forest.ParseClosePayload(payload)
		if op != forest.WSClose || !ok || code != forest.WSCloseMessageTooBig {
			t.Fatalf("expected close 1009, got op=%v code=%d ok=%v", op, code, ok)
		}
		err := <-serverErrs
		if !errors.Is(err, forest.ErrWSMessageTooLarge) {
			t.Fatalf("expected ErrWSMessageTooLarge, got %v", err)
		}
	})

	t.Run("protocol and UTF-8 violations return proper close codes", func(t *testing.T) {
		cases := []struct {
			name     string
			send     func(*rawFrameConn)
			wantCode forest.WSCloseCode
			wantErr  error
		}{
			{
				name: "unexpected continuation",
				send: func(c *rawFrameConn) {
					c.writeFrame(t, true, forest.WSContinuation, true, []byte("orphan"))
				},
				wantCode: forest.WSCloseProtocolError,
				wantErr:  forest.ErrWSProtocol,
			},
			{
				name: "interleaved data frame",
				send: func(c *rawFrameConn) {
					c.writeFrame(t, false, forest.WSText, true, []byte("start"))
					c.writeFrame(t, true, forest.WSText, true, []byte("nested"))
				},
				wantCode: forest.WSCloseProtocolError,
				wantErr:  forest.ErrWSProtocol,
			},
			{
				name: "fragmented ping control frame",
				send: func(c *rawFrameConn) {
					c.writeFrame(t, false, forest.WSPing, true, []byte("bad"))
				},
				wantCode: forest.WSCloseProtocolError,
				wantErr:  forest.ErrWSProtocol,
			},
			{
				name: "unmasked client frame",
				send: func(c *rawFrameConn) {
					c.writeFrame(t, true, forest.WSText, false, []byte("unmasked"))
				},
				wantCode: forest.WSCloseProtocolError,
				wantErr:  forest.ErrWSProtocol,
			},
			{
				name: "invalid UTF-8 text message",
				send: func(c *rawFrameConn) {
					c.writeFrame(t, true, forest.WSText, true, []byte{0xff, 0xfe, 0xfd})
				},
				wantCode: forest.WSCloseInvalidPayload,
				wantErr:  forest.ErrWSInvalidUTF8,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				c, resp := dialRawRFC6455(t, addr, "/ws", nil)
				defer c.Close()
				if resp.StatusCode != http.StatusSwitchingProtocols {
					t.Fatalf("expected 101, got %d", resp.StatusCode)
				}
				tc.send(c)
				_, op, payload := c.readFrame(t, 2*time.Second)
				code, _, ok := forest.ParseClosePayload(payload)
				if op != forest.WSClose || !ok || code != tc.wantCode {
					t.Fatalf("expected close %d, got op=%v code=%d ok=%v", tc.wantCode, op, code, ok)
				}
				err := <-serverErrs
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("expected %v, got %v", tc.wantErr, err)
				}
			})
		}
	})
}

func TestWSSubprotocolNegotiationAndInterop(t *testing.T) {
	serverProto := make(chan string, 2)
	srv := newWSAppServer(t, func(r *forest.Router) {
		r.GET("/pref", func(ctx *forest.Ctx) error {
			ws, err := ctx.UpgradeWebSocketWith(forest.WSUpgradeOptions{
				Subprotocols:       []string{"forest.v2", "forest.v1"},
				RequireSubprotocol: true,
				ResponseHeaders:    http.Header{"X-Forest-WS": []string{"ready"}},
			})
			if err != nil {
				return err
			}
			defer ws.Close()
			serverProto <- ws.Subprotocol()
			if ws.Subprotocol() == "forest.v2" {
				if err := ws.WriteFragmented(forest.WSText, []byte("hello-fragmented-from-server"), 7); err != nil {
					return nil
				}
			} else {
				if err := ws.WriteText("hello-single-frame"); err != nil {
					return nil
				}
			}
			_, _, _ = ws.ReadMessage()
			return nil
		})
	})

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/pref"

	// 1. coder/websocket negotiates server preference (forest.v2) and reassembles server-fragmented text.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		Subprotocols: []string{"forest.v1", "forest.v2"},
	})
	if err != nil {
		t.Fatalf("coder/websocket.Dial: %v", err)
	}
	defer conn.CloseNow()

	if conn.Subprotocol() != "forest.v2" {
		t.Fatalf("expected client subprotocol forest.v2, got %q", conn.Subprotocol())
	}
	if resp.Header.Get("X-Forest-WS") != "ready" {
		t.Fatalf("expected X-Forest-WS header, got %q", resp.Header.Get("X-Forest-WS"))
	}
	if got := <-serverProto; got != "forest.v2" {
		t.Fatalf("expected server subprotocol forest.v2, got %q", got)
	}
	msgType, data, err := conn.Read(ctx)
	if err != nil || msgType != websocket.MessageText || string(data) != "hello-fragmented-from-server" {
		t.Fatalf("read server-fragmented message: type=%v data=%q err=%v", msgType, data, err)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "done")

	// 2. Required subprotocol rejects unmatched client with 400 before hijacking.
	_, badResp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		Subprotocols: []string{"unknown.v9"},
	})
	if err == nil || badResp == nil || badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on unmatched required subprotocol, got resp=%v err=%v", badResp, err)
	}

	// 3. Unsupported Sec-WebSocket-Version returns 426 Upgrade Required.
	c, verResp := dialRawRFC6455(t, srv.Listener.Addr().String(), "/pref", map[string]string{
		"Sec-WebSocket-Version":  "8",
		"Sec-WebSocket-Protocol": "forest.v2",
	})
	c.Close()
	if verResp.StatusCode != http.StatusUpgradeRequired || verResp.Header.Get("Sec-WebSocket-Version") != "13" {
		t.Fatalf("expected 426 with Sec-WebSocket-Version: 13, got status=%d hdr=%q", verResp.StatusCode, verResp.Header.Get("Sec-WebSocket-Version"))
	}

	// 4. Interoperability with existing golang.org/x/net/websocket client too.
	xCfg, err := xws.NewConfig(wsURL, srv.URL)
	if err != nil {
		t.Fatalf("xws.NewConfig: %v", err)
	}
	xCfg.Protocol = []string{"forest.v1"}
	xConn, err := xws.DialConfig(xCfg)
	if err != nil {
		t.Fatalf("xws.DialConfig: %v", err)
	}
	defer xConn.Close()
	if got := <-serverProto; got != "forest.v1" {
		t.Fatalf("expected server subprotocol forest.v1 for x/net/websocket, got %q", got)
	}
	var xMsg string
	if err := xws.Message.Receive(xConn, &xMsg); err != nil || xMsg != "hello-single-frame" {
		t.Fatalf("xws receive: %q err=%v", xMsg, err)
	}
}

func TestWSGatewayFragmentedJSONEventDeliveredExactlyOnce(t *testing.T) {
	type noteReq struct {
		Title string `json:"title" validate:"required,min=3"`
		Body  string `json:"body" validate:"required,min=10"`
	}

	var calls atomic.Int32
	var received noteReq
	var negotiatedProto atomic.Value

	gw := forest.NewWSGateway(
		forest.WithWSSubprotocols("forest.events.v1"),
		forest.WithWSLimits(32, 4096),
		forest.WithWSOnConnect(func(c *forest.WSClient) {
			negotiatedProto.Store(c.Subprotocol())
		}),
	)
	forest.OnTyped(gw, "note:create", func(client *forest.WSClient, req noteReq) (any, error) {
		calls.Add(1)
		received = req
		return map[string]any{"ok": true, "len": len(req.Body)}, nil
	})

	srv := newWSAppServer(t, func(r *forest.Router) {
		r.GET("/events", gw.Handler())
	})

	// Send a fragmented JSON event across 5 small masked frames (< 32 bytes each)
	// with an interleaved Ping frame, and confirm the typed handler runs exactly once.
	c, resp := dialRawRFC6455(t, srv.Listener.Addr().String(), "/events", map[string]string{
		"Sec-WebSocket-Protocol": "forest.events.v1",
	})
	defer c.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("expected 101, got %d", resp.StatusCode)
	}
	if resp.Header.Get("Sec-WebSocket-Protocol") != "forest.events.v1" {
		t.Fatalf("expected subprotocol forest.events.v1, got %q", resp.Header.Get("Sec-WebSocket-Protocol"))
	}

	wantBody := "fragmented-payload-across-multiple-rfc6455-frames"
	msgBytes, err := json.Marshal(forest.WSMessage{
		Event: "note:create",
		AckID: "frag-1",
		Data:  json.RawMessage(`{"title":"trail-log","body":"` + wantBody + `"}`),
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const chunkSize = 24
	for offset := 0; offset < len(msgBytes); offset += chunkSize {
		end := offset + chunkSize
		if end > len(msgBytes) {
			end = len(msgBytes)
		}
		fin := end == len(msgBytes)
		op := forest.WSContinuation
		if offset == 0 {
			op = forest.WSText
		}
		c.writeFrame(t, fin, op, true, msgBytes[offset:end])
		if offset == chunkSize {
			c.writeFrame(t, true, forest.WSPing, true, []byte("hb"))
		}
	}

	// Read Pong + note:create:ack
	var gotPong bool
	var ack forest.WSReply
	for i := 0; i < 2; i++ {
		_, op, payload := c.readFrame(t, 2*time.Second)
		if op == forest.WSPong {
			gotPong = string(payload) == "hb"
			continue
		}
		if err := json.Unmarshal(payload, &ack); err != nil {
			t.Fatalf("unmarshal ack: %v", err)
		}
	}
	if !gotPong {
		t.Fatalf("expected pong for interleaved ping")
	}
	if ack.Event != "note:create:ack" || ack.AckID != "frag-1" {
		t.Fatalf("unexpected ack reply: %+v", ack)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected typed handler invoked exactly once, got %d", calls.Load())
	}
	if received.Title != "trail-log" || received.Body != wantBody {
		t.Fatalf("unexpected decoded payload: %+v", received)
	}
	if proto, _ := negotiatedProto.Load().(string); proto != "forest.events.v1" {
		t.Fatalf("expected WSClient.Subprotocol() == forest.events.v1, got %q", proto)
	}
}

func TestWSHeartbeatAliveAndDeadPeerCleanup(t *testing.T) {
	var pongs atomic.Int32
	closedCh := make(chan error, 2)

	srv := newWSAppServer(t, func(r *forest.Router) {
		r.GET("/hb", func(ctx *forest.Ctx) error {
			ws, err := ctx.UpgradeWebSocketWith(forest.WSUpgradeOptions{
				PingInterval: 25 * time.Millisecond,
				PongTimeout:  60 * time.Millisecond,
				OnPong: func([]byte) {
					pongs.Add(1)
				},
			})
			if err != nil {
				return err
			}
			defer ws.Close()
			for {
				op, data, err := ws.ReadMessage()
				if err != nil {
					closedCh <- err
					return nil
				}
				_ = ws.WriteFrame(op, data)
			}
		})
	})

	// 1. Live client (coder/websocket answers pings automatically while reading).
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/hb"
	liveConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial live: %v", err)
	}

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			if _, _, err := liveConn.Read(ctx); err != nil {
				return
			}
		}
	}()

	deadline := time.Now().Add(500 * time.Millisecond)
	for pongs.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if pongs.Load() < 2 {
		t.Fatalf("expected >= 2 heartbeat pongs from live client, got %d", pongs.Load())
	}
	_ = liveConn.Close(websocket.StatusNormalClosure, "bye")
	<-readDone
	<-closedCh

	// 2. Silent client (never responds to pings) is disconnected promptly by heartbeat timeout.
	silent, resp := dialRawRFC6455(t, srv.Listener.Addr().String(), "/hb", nil)
	defer silent.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("expected 101, got %d", resp.StatusCode)
	}
	// Read frames until close (ignoring pings without sending pongs).
	var gotClose bool
	var closeCode forest.WSCloseCode
	for i := 0; i < 5; i++ {
		_, op, payload := silent.readFrame(t, 500*time.Millisecond)
		if op == forest.WSClose {
			closeCode, _, _ = forest.ParseClosePayload(payload)
			gotClose = true
			break
		}
	}
	if !gotClose || closeCode != forest.WSCloseGoingAway {
		t.Fatalf("expected heartbeat timeout close 1001, got closed=%v code=%d", gotClose, closeCode)
	}
	select {
	case <-closedCh:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("expected server ReadMessage to exit after heartbeat timeout")
	}
}

func TestWSGatewayShutdownDrainsClientsAndRejectsNewConnections(t *testing.T) {
	var disconnects atomic.Int32
	connected := make(chan struct{}, 2)

	gw := forest.NewWSGateway(
		// Keep a heartbeat running, but leave the two writers idle for the
		// graceful-close assertion. A blocked writer is tested separately.
		forest.WithWSHeartbeat(time.Minute, 2*time.Minute),
		forest.WithWSOnConnect(func(*forest.WSClient) {
			connected <- struct{}{}
		}),
		forest.WithWSOnDisconnect(func(*forest.WSClient) {
			disconnects.Add(1)
		}),
	)
	forest.OnTyped(gw, "ping", func(_ *forest.WSClient, req map[string]string) (any, error) {
		return req, nil
	})

	idle := make(chan struct{})
	gw.On("barrier", func(*forest.WSClient, forest.WSMessage) (any, error) {
		close(idle)
		return nil, nil
	})

	srv := newWSAppServer(t, func(r *forest.Router) {
		r.GET("/ws", gw.Handler())
	})

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"

	c1, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial c1: %v", err)
	}
	defer c1.CloseNow()
	c2, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial c2: %v", err)
	}
	defer c2.CloseNow()

	<-connected
	<-connected
	if gw.Count() != 2 {
		t.Fatalf("expected 2 connected clients, got %d", gw.Count())
	}

	// Verify active messaging works before shutdown.
	if err := wsjson.Write(ctx, c1, forest.WSMessage{Event: "ping", AckID: "1", Data: json.RawMessage(`{"k":"v"}`)}); err != nil {
		t.Fatalf("wsjson.Write: %v", err)
	}
	var rep forest.WSReply
	if err := wsjson.Read(ctx, c1, &rep); err != nil || rep.Event != "ping:ack" {
		t.Fatalf("wsjson.Read: rep=%+v err=%v", rep, err)
	}

	// Receiving the ack does not guarantee that the server has returned
	// from Write and released its lock. Dispatch the next message without
	// requesting an ack so shutdown cannot race the previous write.
	if err := wsjson.Write(ctx, c1, forest.WSMessage{Event: "barrier"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-idle:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// Shutdown gateway and verify active connections receive GoingAway and drain cleanly.
	if err := gw.Shutdown(ctx); err != nil {
		t.Fatalf("gw.Shutdown: %v", err)
	}
	if disconnects.Load() != 2 || gw.Count() != 0 {
		t.Fatalf("expected 2 disconnects and 0 remaining clients, got disconnects=%d count=%d", disconnects.Load(), gw.Count())
	}

	for i, c := range []*websocket.Conn{c1, c2} {
		_, _, err := c.Read(ctx)
		if websocket.CloseStatus(err) != websocket.StatusGoingAway {
			t.Fatalf("expected StatusGoingAway on c%d, got status=%v err=%v", i+1, websocket.CloseStatus(err), err)
		}
	}

	// Subsequent upgrades are rejected with 503 Service Unavailable.
	_, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 after gateway shutdown, got resp=%v err=%v", resp, err)
	}
}

type wsPipeWriter struct {
	*httptest.ResponseRecorder
	socket net.Conn
}

func (w wsPipeWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.socket, bufio.NewReadWriter(bufio.NewReader(w.socket), bufio.NewWriter(w.socket)), nil
}

// net.Pipe synchronizes each write with a read. Reading only the first byte
// leaves the handler holding the writer lock until shutdown interrupts it.
func TestWSGatewayShutdownStalledWrite(t *testing.T) {
	server, peer := net.Pipe()
	defer peer.Close()
	defer server.Close()
	_ = peer.SetReadDeadline(time.Now().Add(2 * time.Second))
	release := make(chan struct{})
	defer func() {
		if release != nil {
			close(release)
		}
	}()
	wrote := make(chan error, 1)
	disconnected := make(chan struct{})
	block := release
	gw := forest.NewWSGateway(
		forest.WithWSHeartbeat(10*time.Millisecond, 100*time.Millisecond),
		forest.WithWSOnConnect(func(c *forest.WSClient) {
			wrote <- c.Conn.WriteText("this frame cannot complete")
		}),
		forest.WithWSOnDisconnect(func(*forest.WSClient) {
			close(disconnected)
			<-block
		}),
	)
	app := forest.New(nil)
	app.Router().GET("/ws", gw.Handler())
	if err := app.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })
	req := httptest.NewRequest("GET", "/ws", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	req.Header.Set("Sec-WebSocket-Version", "13")
	go app.ServeHTTP(wsPipeWriter{httptest.NewRecorder(), server}, req)
	br := bufio.NewReader(peer)
	resp, err := http.ReadResponse(br, req)
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("handshake: %v, %v", resp, err)
	}
	// Use a one-byte buffer directly on the pipe, not the buffered reader.
	var first [1]byte
	if _, err := peer.Read(first[:]); err != nil || first[0] != 0x81 {
		t.Fatalf("first byte %x: %v", first, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	shutdown := make(chan error, 1)
	go func() { shutdown <- gw.Shutdown(ctx) }()
	select {
	case err := <-shutdown:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Shutdown returned %v with a pending disconnect callback", err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown stuck waiting for writer")
	}
	select {
	case <-disconnected:
	case <-time.After(time.Second):
		t.Fatal("stalled client not disconnected")
	}
	if err := <-wrote; err == nil {
		t.Fatal("partial frame completed unexpectedly")
	}
	close(release)
	release = nil
	drain, cancelDrain := context.WithTimeout(t.Context(), time.Second)
	defer cancelDrain()
	if err := gw.Shutdown(drain); err != nil {
		t.Fatal(err)
	}
}

func TestWSGatewaySlowHandlerDoesNotExpirePong(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	gw := forest.NewWSGateway(forest.WithWSHeartbeat(20*time.Millisecond, 100*time.Millisecond))
	gw.On("slow", func(_ *forest.WSClient, _ forest.WSMessage) (any, error) {
		close(started)
		<-release
		return "complete", nil
	})
	srv := newWSAppServer(t, func(r *forest.Router) { r.GET("/ws", gw.Handler()) })
	c, _ := dialRawRFC6455(t, srv.Listener.Addr().String(), "/ws", nil)
	defer c.Close()
	resumed := false
	defer func() {
		if !resumed {
			close(release)
		}
	}()
	_, op, payload := c.readFrame(t, time.Second)
	if op != forest.WSPing {
		t.Fatalf("expected heartbeat, got %v", op)
	}
	c.writeFrame(t, true, forest.WSText, true, []byte(`{"event":"slow"}`))
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("handler did not start")
	}
	c.writeFrame(t, true, forest.WSPong, true, payload)
	// Keep the reader busy across two full pong timeouts.
	time.Sleep(230 * time.Millisecond)
	close(release)
	resumed = true
	_, op, payload = c.readFrame(t, time.Second)
	if op != forest.WSText || !bytes.Contains(payload, []byte("slow:ack")) {
		t.Fatalf("expected ack after queued pong, got %v %q", op, payload)
	}
	_, op, _ = c.readFrame(t, time.Second)
	if op != forest.WSPing {
		t.Fatalf("heartbeat did not resume: %v", op)
	}
	_, op, payload = c.readFrame(t, time.Second)
	if code, _, _ := forest.ParseClosePayload(payload); op != forest.WSClose || code != forest.WSCloseGoingAway {
		t.Fatalf("silent client remained after handler: %v %q", op, payload)
	}
}

func TestWSOriginAndDefaultFragmentLimit(t *testing.T) {
	gw := forest.NewWSGateway(forest.WithWSUpgradeOptions(forest.WSUpgradeOptions{
		CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "https://app.example" },
	}))
	srv := newWSAppServer(t, func(r *forest.Router) { r.GET("/ws", gw.Handler()) })
	for _, tc := range []struct {
		extra  map[string]string
		status int
	}{
		{map[string]string{"Origin": "https://other.example"}, 403},
		{map[string]string{"Origin": "https://app.example", "Sec-WebSocket-Version": ""}, 426},
		{map[string]string{"Origin": "https://app.example", "Sec-WebSocket-Key": "invalid"}, 400},
	} {
		c, resp := dialRawRFC6455(t, srv.Listener.Addr().String(), "/ws", tc.extra)
		c.Close()
		if resp.StatusCode != tc.status {
			t.Fatalf("status=%d, want %d", resp.StatusCode, tc.status)
		}
	}
	c, resp := dialRawRFC6455(t, srv.Listener.Addr().String(), "/ws", map[string]string{"Origin": "https://app.example"})
	defer c.Close()
	if resp.StatusCode != 101 {
		t.Fatalf("upgrade failed: %d", resp.StatusCode)
	}
	empty := []byte{0x00, 0x80, 0x00, 0x00, 0x00, 0x00}
	frames := bytes.Repeat(empty, forest.DefaultWSMaxFragments+1)
	frames[0] = byte(forest.WSText)
	if _, err := c.conn.Write(frames); err != nil {
		t.Fatal(err)
	}
	_, op, payload := c.readFrame(t, time.Second)
	if code, _, _ := forest.ParseClosePayload(payload); op != forest.WSClose || code != forest.WSCloseMessageTooBig {
		t.Fatalf("too many empty fragments returned %v %q", op, payload)
	}
}
