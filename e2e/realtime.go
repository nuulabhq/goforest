package e2e

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

/* ───────────────────────── Pure-Go RFC 6455 WebSocket Client ───────────────────────── */

// WSClient is a real RFC 6455 WebSocket client for E2E testing over live TCP.
type WSClient struct {
	t      testing.TB
	conn   net.Conn
	rw     *bufio.ReadWriter
	mu     sync.Mutex
	closed bool
}

// WebSocket dials a real WebSocket connection to path on the live E2E server.
func (s *Suite) WebSocket(path string, extraHeaders ...http.Header) *WSClient {
	s.t.Helper()
	full := s.URL(path)
	u, err := url.Parse(full)
	if err != nil {
		s.t.Fatalf("e2e: invalid WebSocket URL %q: %v", full, err)
	}
	conn, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
	if err != nil {
		s.t.Fatalf("e2e: WebSocket dial %s failed: %v", u.Host, err)
	}

	var keyBytes [16]byte
	_, _ = rand.Read(keyBytes[:])
	wsKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	hdrs := make(http.Header)
	for k, vals := range s.defaultHdrs {
		hdrs[k] = append([]string(nil), vals...)
	}
	for _, eh := range extraHeaders {
		for k, vals := range eh {
			hdrs[k] = append([]string(nil), vals...)
		}
	}

	reqURI := u.RequestURI()
	var reqBuf strings.Builder
	reqBuf.WriteString("GET " + reqURI + " HTTP/1.1\r\n")
	reqBuf.WriteString("Host: " + u.Host + "\r\n")
	reqBuf.WriteString("Upgrade: websocket\r\n")
	reqBuf.WriteString("Connection: Upgrade\r\n")
	reqBuf.WriteString("Sec-WebSocket-Key: " + wsKey + "\r\n")
	reqBuf.WriteString("Sec-WebSocket-Version: 13\r\n")
	for k, vals := range hdrs {
		for _, v := range vals {
			reqBuf.WriteString(k + ": " + v + "\r\n")
		}
	}
	reqBuf.WriteString("\r\n")

	rw := bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
	if _, err := rw.WriteString(reqBuf.String()); err != nil {
		conn.Close()
		s.t.Fatalf("e2e: WebSocket handshake write failed: %v", err)
	}
	if err := rw.Flush(); err != nil {
		conn.Close()
		s.t.Fatalf("e2e: WebSocket handshake flush failed: %v", err)
	}

	resp, err := http.ReadResponse(rw.Reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		conn.Close()
		s.t.Fatalf("e2e: WebSocket handshake response failed: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		conn.Close()
		s.t.Fatalf("e2e: WebSocket expected 101 Switching Protocols, got %d", resp.StatusCode)
	}

	ws := &WSClient{t: s.t, conn: conn, rw: rw}
	s.t.Cleanup(func() { _ = ws.Close() })
	return ws
}

// SendText writes a masked RFC 6455 client text frame.
func (ws *WSClient) SendText(msg string) *WSClient {
	ws.t.Helper()
	if err := ws.writeMaskedFrame(0x1, []byte(msg)); err != nil {
		ws.t.Fatalf("e2e: WebSocket SendText failed: %v", err)
	}
	return ws
}

// SendJSON marshals v and sends it as a masked text frame.
func (ws *WSClient) SendJSON(v any) *WSClient {
	ws.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		ws.t.Fatalf("e2e: WebSocket SendJSON marshal failed: %v", err)
	}
	if err := ws.writeMaskedFrame(0x1, b); err != nil {
		ws.t.Fatalf("e2e: WebSocket SendJSON failed: %v", err)
	}
	return ws
}

func (ws *WSClient) writeMaskedFrame(opcode byte, payload []byte) error {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if ws.closed {
		return net.ErrClosed
	}

	var mask [4]byte
	_, _ = rand.Read(mask[:])

	n := len(payload)
	hdr := []byte{0x80 | opcode}
	switch {
	case n <= 125:
		hdr = append(hdr, 0x80|byte(n))
	case n <= 65535:
		hdr = append(hdr, 0x80|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 0x80|127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		hdr = append(hdr, ext[:]...)
	}
	hdr = append(hdr, mask[:]...)

	masked := make([]byte, n)
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}

	if _, err := ws.rw.Write(hdr); err != nil {
		return err
	}
	if n > 0 {
		if _, err := ws.rw.Write(masked); err != nil {
			return err
		}
	}
	return ws.rw.Flush()
}

// ReadText reads the next text message within timeout.
func (ws *WSClient) ReadText(timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	_ = ws.conn.SetReadDeadline(time.Now().Add(timeout))
	defer ws.conn.SetReadDeadline(time.Time{})

	for {
		var hdr [2]byte
		if _, err := io.ReadFull(ws.rw, hdr[:]); err != nil {
			return "", err
		}
		opcode := hdr[0] & 0x0F
		masked := (hdr[1] & 0x80) != 0
		plen := uint64(hdr[1] & 0x7F)
		switch plen {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(ws.rw, ext[:]); err != nil {
				return "", err
			}
			plen = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(ws.rw, ext[:]); err != nil {
				return "", err
			}
			plen = binary.BigEndian.Uint64(ext[:])
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(ws.rw, mask[:]); err != nil {
				return "", err
			}
		}
		data := make([]byte, plen)
		if _, err := io.ReadFull(ws.rw, data); err != nil {
			return "", err
		}
		if masked {
			for i := range data {
				data[i] ^= mask[i%4]
			}
		}
		if opcode == 0x9 { // Ping -> Pong
			_ = ws.writeMaskedFrame(0xA, data)
			continue
		}
		if opcode == 0x8 {
			return "", io.EOF
		}
		return string(data), nil
	}
}

// ExpectText asserts the next WebSocket text message equals want within timeout.
func (ws *WSClient) ExpectText(want string, timeout time.Duration) *WSClient {
	ws.t.Helper()
	got, err := ws.ReadText(timeout)
	if err != nil {
		ws.t.Fatalf("e2e: WebSocket ExpectText(%q) failed: %v", want, err)
	}
	if got != want {
		ws.t.Fatalf("e2e: WebSocket got %q, want %q", got, want)
	}
	return ws
}

// ExpectJSON reads the next WebSocket text frame and decodes JSON into dst.
func (ws *WSClient) ExpectJSON(dst any, timeout time.Duration) *WSClient {
	ws.t.Helper()
	raw, err := ws.ReadText(timeout)
	if err != nil {
		ws.t.Fatalf("e2e: WebSocket ExpectJSON failed: %v", err)
	}
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		ws.t.Fatalf("e2e: WebSocket ExpectJSON decode (%q) failed: %v", raw, err)
	}
	return ws
}

// Close closes the WebSocket connection cleanly.
func (ws *WSClient) Close() error {
	ws.mu.Lock()
	if ws.closed {
		ws.mu.Unlock()
		return nil
	}
	ws.closed = true
	ws.mu.Unlock()
	return ws.conn.Close()
}

/* ───────────────────────── Real SSE Streaming E2E Client ───────────────────────── */

// SSEEvent represents a single parsed Server-Sent Event.
type SSEEvent struct {
	Event string
	Data  string
}

// SSEClient consumes a live text/event-stream HTTP response.
type SSEClient struct {
	t      testing.TB
	resp   *http.Response
	cancel context.CancelFunc
	events chan SSEEvent
	errs   chan error
}

// SSE opens a live Server-Sent Events stream against path on the E2E server.
func (s *Suite) SSE(path string) *SSEClient {
	s.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL(path), nil)
	if err != nil {
		cancel()
		s.t.Fatalf("e2e: SSE request build failed: %v", err)
	}
	for k, vals := range s.defaultHdrs {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Accept", "text/event-stream")

	streamClient := &http.Client{Jar: s.client.Jar} // no short timeout on streaming body
	resp, err := streamClient.Do(req)
	if err != nil {
		cancel()
		s.t.Fatalf("e2e: SSE connect %s failed: %v", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		s.t.Fatalf("e2e: SSE expected 200 OK, got %d", resp.StatusCode)
	}

	client := &SSEClient{
		t:      s.t,
		resp:   resp,
		cancel: cancel,
		events: make(chan SSEEvent, 64),
		errs:   make(chan error, 1),
	}
	go client.readLoop()
	s.t.Cleanup(func() { client.Close() })
	return client
}

func (c *SSEClient) readLoop() {
	defer close(c.events)
	sc := bufio.NewScanner(c.resp.Body)
	var evName string
	var dataLines []string

	flush := func() {
		if evName == "" && len(dataLines) == 0 {
			return
		}
		c.events <- SSEEvent{Event: evName, Data: strings.Join(dataLines, "\n")}
		evName = ""
		dataLines = nil
	}

	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			evName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	flush()
	if err := sc.Err(); err != nil {
		select {
		case c.errs <- err:
		default:
		}
	}
}

// NextEvent reads the next SSE event within timeout.
func (c *SSEClient) NextEvent(timeout time.Duration) (SSEEvent, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	select {
	case ev, ok := <-c.events:
		if !ok {
			return SSEEvent{}, io.EOF
		}
		return ev, nil
	case err := <-c.errs:
		return SSEEvent{}, err
	case <-time.After(timeout):
		return SSEEvent{}, fmt.Errorf("e2e: timed out after %v waiting for SSE event", timeout)
	}
}

// ExpectEvent asserts the next SSE event has the expected event name and returns it.
func (c *SSEClient) ExpectEvent(eventName string, timeout time.Duration) SSEEvent {
	c.t.Helper()
	ev, err := c.NextEvent(timeout)
	if err != nil {
		c.t.Fatalf("e2e: SSE ExpectEvent(%q) failed: %v", eventName, err)
	}
	if eventName != "" && ev.Event != eventName {
		c.t.Fatalf("e2e: SSE expected event %q, got %q (data=%q)", eventName, ev.Event, ev.Data)
	}
	return ev
}

// Close closes the SSE connection.
func (c *SSEClient) Close() {
	c.cancel()
	_ = c.resp.Body.Close()
}
