package forest

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// WSOpcode identifies a WebSocket frame opcode (RFC 6455).
type WSOpcode byte

const (
	WSText   WSOpcode = 0x1
	WSBinary WSOpcode = 0x2
	WSClose  WSOpcode = 0x8
	WSPing   WSOpcode = 0x9
	WSPong   WSOpcode = 0xA
)

// WSConn represents a single pure-Go RFC 6455 WebSocket connection.
type WSConn struct {
	conn net.Conn
	rw   *bufio.ReadWriter
	mu   sync.Mutex
	closed bool
}

// UpgradeWebSocket performs an RFC 6455 WebSocket handshake on the request.
func (c *Ctx) UpgradeWebSocket() (*WSConn, error) {
	r := c.Request()
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return nil, BadRequest("missing Upgrade: websocket header")
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		return nil, BadRequest("missing Sec-WebSocket-Key header")
	}
	hj, ok := c.res.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, InternalServerError("websocket hijack unsupported")
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	c.res.written = true
	c.res.status = http.StatusSwitchingProtocols

	h := sha1.Sum([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(h[:])

	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := rw.WriteString(resp); err != nil {
		conn.Close()
		return nil, err
	}
	if err := rw.Flush(); err != nil {
		conn.Close()
		return nil, err
	}
	return &WSConn{conn: conn, rw: rw}, nil
}

// ReadMessage reads the next data frame (handling ping/pong/close automatically).
func (ws *WSConn) ReadMessage() (WSOpcode, []byte, error) {
	for {
		hdr := make([]byte, 2)
		if _, err := io.ReadFull(ws.rw, hdr); err != nil {
			return 0, nil, err
		}
		opcode := WSOpcode(hdr[0] & 0x0F)
		masked := (hdr[1] & 0x80) != 0
		payloadLen := uint64(hdr[1] & 0x7F)

		switch payloadLen {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(ws.rw, ext[:]); err != nil {
				return 0, nil, err
			}
			payloadLen = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(ws.rw, ext[:]); err != nil {
				return 0, nil, err
			}
			payloadLen = binary.BigEndian.Uint64(ext[:])
		}

		if payloadLen > 16<<20 {
			return 0, nil, errors.New("websocket frame exceeds 16MB limit")
		}

		var maskKey [4]byte
		if masked {
			if _, err := io.ReadFull(ws.rw, maskKey[:]); err != nil {
				return 0, nil, err
			}
		}

		payload := make([]byte, payloadLen)
		if _, err := io.ReadFull(ws.rw, payload); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= maskKey[i%4]
			}
		}

		switch opcode {
		case WSPing:
			_ = ws.WriteFrame(WSPong, payload)
			continue
		case WSPong:
			continue
		case WSClose:
			_ = ws.Close()
			return WSClose, payload, io.EOF
		default:
			return opcode, payload, nil
		}
	}
}

// WriteFrame writes an unmasked server-to-client WebSocket frame.
func (ws *WSConn) WriteFrame(opcode WSOpcode, data []byte) error {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if ws.closed {
		return net.ErrClosed
	}

	n := len(data)
	header := make([]byte, 0, 10)
	header = append(header, 0x80|byte(opcode))
	switch {
	case n <= 125:
		header = append(header, byte(n))
	case n <= 65535:
		header = append(header, 126, byte(n>>8), byte(n))
	default:
		header = append(header, 127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		header = append(header, ext[:]...)
	}

	if _, err := ws.rw.Write(header); err != nil {
		return err
	}
	if n > 0 {
		if _, err := ws.rw.Write(data); err != nil {
			return err
		}
	}
	return ws.rw.Flush()
}

// WriteText sends a UTF-8 text message.
func (ws *WSConn) WriteText(msg string) error {
	return ws.WriteFrame(WSText, []byte(msg))
}

// WriteJSON marshals v and sends it as a text message.
func (ws *WSConn) WriteJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return ws.WriteFrame(WSText, b)
}

// Close sends a close frame and closes the underlying connection.
func (ws *WSConn) Close() error {
	ws.mu.Lock()
	if ws.closed {
		ws.mu.Unlock()
		return nil
	}
	ws.closed = true
	ws.mu.Unlock()
	_, _ = ws.rw.Write([]byte{0x80 | byte(WSClose), 0x00})
	_ = ws.rw.Flush()
	return ws.conn.Close()
}

// WSHub manages connected WebSocket clients with room/topic broadcasting
// (NestJS WebSocketGateway style).
type WSHub struct {
	mu      sync.RWMutex
	clients map[*WSConn]map[string]bool
	rooms   map[string]map[*WSConn]bool
}

// NewWSHub creates a new WebSocket broadcast hub.
func NewWSHub() *WSHub {
	return &WSHub{
		clients: make(map[*WSConn]map[string]bool),
		rooms:   make(map[string]map[*WSConn]bool),
	}
}

// Add registers a connection in the hub.
func (h *WSHub) Add(c *WSConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.clients[c] = make(map[string]bool)
}

// Remove removes a connection from the hub and all rooms.
func (h *WSHub) Remove(c *WSConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if joined, ok := h.clients[c]; ok {
		for room := range joined {
			delete(h.rooms[room], c)
			if len(h.rooms[room]) == 0 {
				delete(h.rooms, room)
			}
		}
		delete(h.clients, c)
	}
}

// Join adds a connection to a named room.
func (h *WSHub) Join(c *WSConn, room string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.clients[c]; !ok {
		h.clients[c] = make(map[string]bool)
	}
	h.clients[c][room] = true
	if h.rooms[room] == nil {
		h.rooms[room] = make(map[*WSConn]bool)
	}
	h.rooms[room][c] = true
}

// BroadcastJSON sends a JSON message to all connected clients.
func (h *WSHub) BroadcastJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	h.mu.RLock()
	conns := make([]*WSConn, 0, len(h.clients))
	for c := range h.clients {
		conns = append(conns, c)
	}
	h.mu.RUnlock()
	for _, c := range conns {
		if err := c.WriteFrame(WSText, b); err != nil {
			h.Remove(c)
			_ = c.Close()
		}
	}
	return nil
}

// EmitRoomJSON sends a JSON message to all clients in a room.
func (h *WSHub) EmitRoomJSON(room string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	h.mu.RLock()
	conns := make([]*WSConn, 0, len(h.rooms[room]))
	for c := range h.rooms[room] {
		conns = append(conns, c)
	}
	h.mu.RUnlock()
	for _, c := range conns {
		if err := c.WriteFrame(WSText, b); err != nil {
			h.Remove(c)
			_ = c.Close()
		}
	}
	return nil
}

// Count returns the number of active connections.
func (h *WSHub) Count() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

func (h *WSHub) String() string {
	return fmt.Sprintf("WSHub(clients=%d)", h.Count())
}
