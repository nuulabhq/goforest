package forest

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// Default WebSocket frame and message payload ceilings.
const (
	DefaultWSMaxFragments         = 1024     // Includes empty data and continuation frames.
	DefaultWSMaxFrameSize   int64 = 16 << 20 // 16 MiB per frame
	DefaultWSMaxMessageSize int64 = 16 << 20 // 16 MiB per reassembled message
)

// WSOpcode identifies a WebSocket frame opcode (RFC 6455).
type WSOpcode byte

const (
	WSContinuation WSOpcode = 0x0
	WSText         WSOpcode = 0x1
	WSBinary       WSOpcode = 0x2
	WSClose        WSOpcode = 0x8
	WSPing         WSOpcode = 0x9
	WSPong         WSOpcode = 0xA
)

// WSCloseCode identifies an RFC 6455 WebSocket close status code.
type WSCloseCode uint16

const (
	WSCloseNormal          WSCloseCode = 1000
	WSCloseGoingAway       WSCloseCode = 1001
	WSCloseProtocolError   WSCloseCode = 1002
	WSCloseUnsupportedData WSCloseCode = 1003
	WSCloseInvalidPayload  WSCloseCode = 1007
	WSClosePolicyViolation WSCloseCode = 1008
	WSCloseMessageTooBig   WSCloseCode = 1009
	WSCloseInternalError   WSCloseCode = 1011
)

// Sentinel errors returned by WSConn when frame or protocol limits are violated.
var (
	ErrWSFrameTooLarge   = errors.New("websocket: frame payload exceeds limit")
	ErrWSMessageTooLarge = errors.New("websocket: message payload exceeds limit")
	ErrWSProtocol        = errors.New("websocket: protocol error")
	ErrWSInvalidUTF8     = errors.New("websocket: invalid UTF-8 in text message")
)

// WSUpgradeOptions configures a WebSocket upgrade, protocol negotiation,
// bounded fragmentation limits, timeouts, and automatic heartbeats.
type WSUpgradeOptions struct {
	// CheckOrigin rejects an upgrade with 403 before hijacking when it returns
	// false. A nil callback leaves origin validation to the application.
	CheckOrigin func(*http.Request) bool

	// Subprotocols lists server-supported Sec-WebSocket-Protocol tokens in
	// server preference order. The first supported protocol also offered by
	// the client is selected and echoed in the 101 response.
	Subprotocols []string

	// SelectSubprotocol optionally overrides Subprotocols matching given the
	// client's offered subprotocols. Returning an empty string selects none.
	// Any non-empty return value must be present in offered.
	SelectSubprotocol func(offered []string) string

	// RequireSubprotocol rejects the upgrade with 400 Bad Request when no
	// subprotocol is negotiated.
	RequireSubprotocol bool

	// MaxFrameSize limits the payload size of any single WebSocket frame.
	// Values <= 0 default to DefaultWSMaxFrameSize (16 MiB).
	MaxFrameSize int64

	// MaxMessageSize limits the total reassembled payload size of a message
	// across continuation frames. Values <= 0 default to
	// max(DefaultWSMaxMessageSize, MaxFrameSize).
	MaxMessageSize int64

	// MaxFragments limits the number of data/continuation frames permitted
	// in a single message. Values <= 0 select DefaultWSMaxFragments.
	MaxFragments int

	// ReadTimeout sets the per-frame read deadline. Values <= 0 disable read deadlines.
	ReadTimeout time.Duration

	// WriteTimeout sets the per-frame write deadline. Values <= 0 disable write deadlines.
	WriteTimeout time.Duration

	// PingInterval enables automatic server-to-client heartbeat pings when > 0.
	// Calling Close stops the heartbeat goroutine.
	PingInterval time.Duration

	// PongTimeout specifies how long to wait for a pong after each heartbeat ping
	// before closing the connection. When <= 0 and PingInterval > 0, defaults to
	// ReadTimeout if set, or 2*PingInterval otherwise.
	PongTimeout time.Duration

	// ResponseHeaders optionally adds extra HTTP headers to the 101 response.
	// Reserved WebSocket handshake headers are ignored.
	ResponseHeaders http.Header

	// OnPong is optionally invoked when a pong control frame is received.
	OnPong func(payload []byte)
}

// WSConn represents a single pure-Go RFC 6455 WebSocket connection.
type WSConn struct {
	conn        net.Conn
	br          *bufio.Reader
	bw          *bufio.Writer
	subprotocol string

	writeMu sync.Mutex
	closed  atomic.Bool

	maxFrameSize   atomic.Int64
	maxMessageSize atomic.Int64
	maxFragments   atomic.Int64
	readTimeout    atomic.Int64 // nanoseconds
	writeTimeout   atomic.Int64 // nanoseconds

	pongs atomic.Uint64
	// Odd while the gateway is executing a synchronous callback. A timeout
	// spanning a callback must allow the read loop to consume a queued pong.
	dispatch atomic.Uint64
	onPong   func([]byte)

	hbMu     sync.Mutex
	hbCancel context.CancelFunc
	hbDone   chan struct{}
}

// UpgradeWebSocket performs an RFC 6455 WebSocket handshake on the request
// using default limits and no subprotocol negotiation.
func (c *Ctx) UpgradeWebSocket() (*WSConn, error) {
	return c.UpgradeWebSocketWith(WSUpgradeOptions{})
}

// UpgradeWebSocketWith performs an RFC 6455 WebSocket handshake with custom
// subprotocol negotiation, frame/message limits, timeouts, and heartbeat settings.
func (c *Ctx) UpgradeWebSocketWith(opts WSUpgradeOptions) (*WSConn, error) {
	r := c.Request()
	if r.Method != http.MethodGet {
		return nil, BadRequest("websocket upgrade requires GET method")
	}
	if !headerContainsToken(r.Header, "Upgrade", "websocket") {
		return nil, BadRequest("missing Upgrade: websocket header")
	}
	if !headerContainsToken(r.Header, "Connection", "upgrade") {
		return nil, BadRequest("missing Connection: Upgrade header")
	}
	if ver := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Version")); ver != "13" || len(r.Header.Values("Sec-WebSocket-Version")) != 1 {
		c.SetHeader("Sec-WebSocket-Version", "13")
		return nil, NewHTTPError(http.StatusUpgradeRequired, "UPGRADE_REQUIRED", "unsupported Sec-WebSocket-Version")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if len(key) != 24 || len(r.Header.Values("Sec-WebSocket-Key")) != 1 {
		return nil, BadRequest("invalid Sec-WebSocket-Key header")
	}
	if nonce, err := base64.StdEncoding.Strict().DecodeString(key); err != nil || len(nonce) != 16 {
		return nil, BadRequest("invalid Sec-WebSocket-Key header")
	}
	if opts.CheckOrigin != nil && !opts.CheckOrigin(r) {
		return nil, Forbidden("websocket origin denied")
	}

	selected, err := negotiateWSSubprotocol(r.Header, opts)
	if err != nil {
		return nil, err
	}

	if c.res.ResponseWriter == nil {
		return nil, InternalServerError("websocket hijack unsupported")
	}
	rc := http.NewResponseController(c.res.ResponseWriter)
	conn, rw, err := rc.Hijack()
	if err != nil {
		if errors.Is(err, http.ErrNotSupported) {
			return nil, InternalServerError("websocket hijack unsupported")
		}
		return nil, err
	}
	c.res.written = true
	c.res.status = http.StatusSwitchingProtocols

	h := sha1.Sum([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(h[:])

	var resp strings.Builder
	resp.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	resp.WriteString("Upgrade: websocket\r\n")
	resp.WriteString("Connection: Upgrade\r\n")
	resp.WriteString("Sec-WebSocket-Accept: ")
	resp.WriteString(accept)
	resp.WriteString("\r\n")
	if selected != "" {
		resp.WriteString("Sec-WebSocket-Protocol: ")
		resp.WriteString(selected)
		resp.WriteString("\r\n")
	}
	for k, vals := range opts.ResponseHeaders {
		ck := http.CanonicalHeaderKey(k)
		switch ck {
		case "Upgrade", "Connection", "Sec-Websocket-Accept", "Sec-Websocket-Protocol":
			continue
		}
		if strings.ContainsAny(ck, "\r\n:") {
			continue
		}
		for _, v := range vals {
			if strings.ContainsAny(v, "\r\n") {
				continue
			}
			resp.WriteString(ck)
			resp.WriteString(": ")
			resp.WriteString(v)
			resp.WriteString("\r\n")
		}
	}
	resp.WriteString("\r\n")

	if opts.WriteTimeout > 0 {
		_ = conn.SetWriteDeadline(time.Now().Add(opts.WriteTimeout))
	}
	if _, err := rw.WriteString(resp.String()); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := rw.Flush(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if opts.WriteTimeout > 0 {
		_ = conn.SetWriteDeadline(time.Time{})
	}

	maxFrame := opts.MaxFrameSize
	if maxFrame <= 0 {
		maxFrame = DefaultWSMaxFrameSize
	}
	maxMsg := opts.MaxMessageSize
	if maxMsg <= 0 {
		maxMsg = DefaultWSMaxMessageSize
		if maxFrame > maxMsg {
			maxMsg = maxFrame
		}
	}

	ws := &WSConn{
		conn:        conn,
		br:          rw.Reader,
		bw:          rw.Writer,
		subprotocol: selected,
		onPong:      opts.OnPong,
	}
	ws.maxFrameSize.Store(maxFrame)
	ws.maxMessageSize.Store(maxMsg)
	ws.SetMaxFragments(opts.MaxFragments)
	if opts.ReadTimeout > 0 {
		ws.readTimeout.Store(int64(opts.ReadTimeout))
	}
	if opts.WriteTimeout > 0 {
		ws.writeTimeout.Store(int64(opts.WriteTimeout))
	}
	if opts.PingInterval > 0 {
		pongTimeout := opts.PongTimeout
		if pongTimeout <= 0 {
			if opts.ReadTimeout > 0 {
				pongTimeout = opts.ReadTimeout
			} else {
				pongTimeout = 2 * opts.PingInterval
			}
		}
		ws.StartHeartbeat(context.Background(), opts.PingInterval, pongTimeout)
	}

	return ws, nil
}

// Subprotocol returns the negotiated Sec-WebSocket-Protocol value, or "" if none was selected.
func (ws *WSConn) Subprotocol() string {
	return ws.subprotocol
}

// SetLimits updates the per-frame and per-message payload ceilings for subsequent reads.
// Values <= 0 restore the respective defaults.
func (ws *WSConn) SetLimits(maxFrameSize, maxMessageSize int64) {
	if maxFrameSize <= 0 {
		maxFrameSize = DefaultWSMaxFrameSize
	}
	if maxMessageSize <= 0 {
		maxMessageSize = DefaultWSMaxMessageSize
		if maxFrameSize > maxMessageSize {
			maxMessageSize = maxFrameSize
		}
	}
	ws.maxFrameSize.Store(maxFrameSize)
	ws.maxMessageSize.Store(maxMessageSize)
}

// SetMaxFragments updates the maximum number of fragments allowed per message.
// Values <= 0 restore DefaultWSMaxFragments.
func (ws *WSConn) SetMaxFragments(n int) {
	if n <= 0 {
		n = DefaultWSMaxFragments
	}
	ws.maxFragments.Store(int64(n))
}

// SetReadTimeout updates the per-frame read deadline duration. Values <= 0 disable read deadlines.
func (ws *WSConn) SetReadTimeout(d time.Duration) {
	if d <= 0 {
		ws.readTimeout.Store(0)
		if ws.conn != nil {
			_ = ws.conn.SetReadDeadline(time.Time{})
		}
		return
	}
	ws.readTimeout.Store(int64(d))
}

// SetWriteTimeout updates the per-frame write deadline duration. Values <= 0 disable write deadlines.
func (ws *WSConn) SetWriteTimeout(d time.Duration) {
	if d < 0 {
		d = 0
	}
	ws.writeTimeout.Store(int64(d))
}

// StartHeartbeat starts a background goroutine that sends periodic Ping frames and
// closes the connection with WSCloseGoingAway if no Pong is received within pongTimeout.
// Calling StartHeartbeat replaces any previously running heartbeat on this connection.
// Calling the returned stop function or Close stops the heartbeat and waits for it to exit.
func (ws *WSConn) StartHeartbeat(ctx context.Context, interval, pongTimeout time.Duration) (stop func()) {
	if interval <= 0 {
		return func() {}
	}
	if pongTimeout <= 0 {
		pongTimeout = 2 * interval
	}
	if ctx == nil {
		ctx = context.Background()
	}

	ws.hbMu.Lock()
	defer ws.hbMu.Unlock()
	ws.stopHeartbeatLocked()
	if ws.closed.Load() {
		return func() {}
	}
	hbCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	ws.hbCancel, ws.hbDone = cancel, done
	go func() {
		defer close(done)
		defer cancel()
		ws.heartbeat(hbCtx, interval, pongTimeout)
	}()
	// A stop function belongs to the heartbeat that returned it. Calling an
	// old stop function after a restart must not stop the replacement.
	return func() {
		cancel()
		<-done
	}
}

func (ws *WSConn) stopHeartbeatLocked() {
	if ws.hbCancel != nil {
		ws.hbCancel()
		<-ws.hbDone
		ws.hbCancel, ws.hbDone = nil, nil
	}
}

func (ws *WSConn) heartbeat(ctx context.Context, interval, timeout time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	timer := time.NewTimer(timeout)
	timer.Stop()
	defer timer.Stop()
	var pending <-chan time.Time
	var pongs, cycle uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-pending:
			if ws.pongs.Load() != pongs {
				pending = nil
				continue
			}
			if now := ws.dispatch.Load(); now != cycle || now%2 != 0 {
				// Control frames are read in order, on the same goroutine as
				// gateway events. Give the reader time after a slow callback.
				cycle = now
				timer.Reset(timeout)
				continue
			}
			_ = ws.closeInternal(WSCloseGoingAway, "heartbeat timeout", false)
			return
		case <-ticker.C:
			if pending != nil && ws.pongs.Load() == pongs {
				continue
			}
			cycle = ws.dispatch.Load()
			if cycle%2 != 0 || !ws.writeMu.TryLock() {
				continue
			}
			if ws.closed.Load() {
				ws.writeMu.Unlock()
				return
			}
			pongs = ws.pongs.Load()
			// A peer that has stopped reading must not trap stop or Close.
			wt := min(timeout, time.Second)
			if configured := time.Duration(ws.writeTimeout.Load()); configured > 0 {
				wt = min(wt, configured)
			}
			err := ws.writeFrameLocked(true, WSPing, nil, wt)
			ws.writeMu.Unlock()
			if err != nil {
				_ = ws.closeInternal(WSCloseGoingAway, "heartbeat failed", false)
				return
			}
			timer.Reset(timeout)
			pending = timer.C
		}
	}
}

// ReadMessage reads the next complete WebSocket data message, reassembling
// fragmented continuation frames up to MaxMessageSize while enforcing
// MaxFrameSize, MaxFragments, UTF-8 validity for text messages, and handling
// interleaved ping/pong/close control frames automatically.
func (ws *WSConn) ReadMessage() (WSOpcode, []byte, error) {
	var (
		inFragment bool
		msgOpcode  WSOpcode
		msgBuf     []byte
		fragments  int64
	)

	for {
		if rt := time.Duration(ws.readTimeout.Load()); rt > 0 {
			_ = ws.conn.SetReadDeadline(time.Now().Add(rt))
		}

		var hdr [2]byte
		if _, err := io.ReadFull(ws.br, hdr[:]); err != nil {
			return 0, nil, err
		}

		fin := (hdr[0] & 0x80) != 0
		rsv := hdr[0] & 0x70
		opcode := WSOpcode(hdr[0] & 0x0F)
		masked := (hdr[1] & 0x80) != 0
		payloadLen := uint64(hdr[1] & 0x7F)

		if rsv != 0 {
			_ = ws.CloseWithCode(WSCloseProtocolError, "non-zero reserved bits")
			return 0, nil, fmt.Errorf("%w: non-zero RSV bits 0x%x", ErrWSProtocol, rsv)
		}
		if !masked {
			_ = ws.CloseWithCode(WSCloseProtocolError, "client frame must be masked")
			return 0, nil, fmt.Errorf("%w: unmasked client frame", ErrWSProtocol)
		}

		switch payloadLen {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(ws.br, ext[:]); err != nil {
				return 0, nil, err
			}
			payloadLen = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(ws.br, ext[:]); err != nil {
				return 0, nil, err
			}
			payloadLen = binary.BigEndian.Uint64(ext[:])
			if payloadLen&(1<<63) != 0 {
				_ = ws.CloseWithCode(WSCloseProtocolError, "invalid 64-bit payload length")
				return 0, nil, fmt.Errorf("%w: payload length MSB set", ErrWSProtocol)
			}
		}

		if isControlOpcode(opcode) {
			if !fin {
				_ = ws.CloseWithCode(WSCloseProtocolError, "fragmented control frame")
				return 0, nil, fmt.Errorf("%w: fragmented control frame", ErrWSProtocol)
			}
			if payloadLen > 125 {
				_ = ws.CloseWithCode(WSCloseProtocolError, "control frame payload too large")
				return 0, nil, fmt.Errorf("%w: control frame payload exceeds 125 bytes", ErrWSProtocol)
			}
			if opcode != WSClose && opcode != WSPing && opcode != WSPong {
				_ = ws.CloseWithCode(WSCloseProtocolError, "unknown control opcode")
				return 0, nil, fmt.Errorf("%w: unknown control opcode 0x%x", ErrWSProtocol, byte(opcode))
			}

			payload, err := ws.readMaskedPayload(payloadLen)
			if err != nil {
				return 0, nil, err
			}

			switch opcode {
			case WSPing:
				_ = ws.WriteFrame(WSPong, payload)
				continue
			case WSPong:
				ws.pongs.Add(1)
				if ws.onPong != nil {
					ws.onPong(payload)
				}
				continue
			case WSClose:
				if err := validateClosePayload(payload); err != nil {
					if errors.Is(err, ErrWSInvalidUTF8) {
						_ = ws.CloseWithCode(WSCloseInvalidPayload, "invalid UTF-8 in close reason")
					} else {
						_ = ws.CloseWithCode(WSCloseProtocolError, "invalid close frame")
					}
					return WSClose, payload, err
				}
				if len(payload) >= 2 {
					code := WSCloseCode(binary.BigEndian.Uint16(payload[:2]))
					_ = ws.CloseWithCode(code, "")
				} else {
					_ = ws.Close()
				}
				return WSClose, payload, io.EOF
			}
		}

		// Validate data/continuation opcode and state transitions (RFC 6455 §5.4).
		switch opcode {
		case WSContinuation:
			if !inFragment {
				_ = ws.CloseWithCode(WSCloseProtocolError, "unexpected continuation frame")
				return 0, nil, fmt.Errorf("%w: unexpected continuation frame", ErrWSProtocol)
			}
		case WSText, WSBinary:
			if inFragment {
				_ = ws.CloseWithCode(WSCloseProtocolError, "interleaved data frame during fragmentation")
				return 0, nil, fmt.Errorf("%w: data frame received before fragmented message completed", ErrWSProtocol)
			}
			msgOpcode = opcode
		default:
			_ = ws.CloseWithCode(WSCloseProtocolError, "unknown data opcode")
			return 0, nil, fmt.Errorf("%w: unknown data opcode 0x%x", ErrWSProtocol, byte(opcode))
		}

		maxFrame := ws.effectiveMaxFrameSize()
		if payloadLen > uint64(maxFrame) {
			_ = ws.CloseWithCode(WSCloseMessageTooBig, "frame exceeds limit")
			return 0, nil, fmt.Errorf("%w: %d > %d", ErrWSFrameTooLarge, payloadLen, maxFrame)
		}

		maxMsg := ws.effectiveMaxMessageSize()
		if uint64(len(msgBuf)) > uint64(maxMsg) || payloadLen > uint64(maxMsg)-uint64(len(msgBuf)) {
			_ = ws.CloseWithCode(WSCloseMessageTooBig, "message exceeds limit")
			return 0, nil, fmt.Errorf("%w: exceeds %d bytes", ErrWSMessageTooLarge, maxMsg)
		}

		fragments++
		if maxFrags := ws.maxFragments.Load(); maxFrags > 0 && fragments > maxFrags {
			_ = ws.CloseWithCode(WSCloseMessageTooBig, "too many message fragments")
			return 0, nil, fmt.Errorf("%w: fragment count %d > %d", ErrWSMessageTooLarge, fragments, maxFrags)
		}

		payload, err := ws.readMaskedPayload(payloadLen)
		if err != nil {
			return 0, nil, err
		}

		if !inFragment && fin {
			if msgOpcode == WSText && !utf8.Valid(payload) {
				_ = ws.CloseWithCode(WSCloseInvalidPayload, "invalid UTF-8")
				return 0, nil, ErrWSInvalidUTF8
			}
			return msgOpcode, payload, nil
		}

		inFragment = true
		msgBuf = append(msgBuf, payload...)
		if fin {
			if msgOpcode == WSText && !utf8.Valid(msgBuf) {
				_ = ws.CloseWithCode(WSCloseInvalidPayload, "invalid UTF-8")
				return 0, nil, ErrWSInvalidUTF8
			}
			return msgOpcode, msgBuf, nil
		}
	}
}

func (ws *WSConn) readMaskedPayload(payloadLen uint64) ([]byte, error) {
	var maskKey [4]byte
	if _, err := io.ReadFull(ws.br, maskKey[:]); err != nil {
		return nil, err
	}
	payload := make([]byte, payloadLen)
	if payloadLen > 0 {
		if _, err := io.ReadFull(ws.br, payload); err != nil {
			return nil, err
		}
		for i := range payload {
			payload[i] ^= maskKey[i&3]
		}
	}
	return payload, nil
}

func (ws *WSConn) effectiveMaxFrameSize() int64 {
	if v := ws.maxFrameSize.Load(); v > 0 {
		return v
	}
	return DefaultWSMaxFrameSize
}

func (ws *WSConn) effectiveMaxMessageSize() int64 {
	if v := ws.maxMessageSize.Load(); v > 0 {
		return v
	}
	mf := ws.effectiveMaxFrameSize()
	if mf > DefaultWSMaxMessageSize {
		return mf
	}
	return DefaultWSMaxMessageSize
}

// WriteFrame writes a single complete (FIN=1) unmasked server-to-client WebSocket frame.
func (ws *WSConn) WriteFrame(opcode WSOpcode, data []byte) error {
	if isControlOpcode(opcode) && len(data) > 125 {
		return fmt.Errorf("%w: control frame payload exceeds 125 bytes", ErrWSProtocol)
	}
	ws.writeMu.Lock()
	defer ws.writeMu.Unlock()
	if ws.closed.Load() {
		return net.ErrClosed
	}
	return ws.writeRawFrameLocked(true, opcode, data)
}

// WriteFragmented sends a data message split into RFC 6455 continuation frames
// of at most maxFrameSize bytes each. Holds the write lock for the entire sequence
// so concurrent writers cannot interleave frames.
func (ws *WSConn) WriteFragmented(opcode WSOpcode, data []byte, maxFrameSize int) error {
	if opcode != WSText && opcode != WSBinary {
		return fmt.Errorf("%w: only text and binary messages may be fragmented", ErrWSProtocol)
	}
	ws.writeMu.Lock()
	defer ws.writeMu.Unlock()
	if ws.closed.Load() {
		return net.ErrClosed
	}
	if maxFrameSize <= 0 || len(data) <= maxFrameSize {
		return ws.writeRawFrameLocked(true, opcode, data)
	}
	first := true
	for len(data) > 0 {
		chunk := data
		if len(chunk) > maxFrameSize {
			chunk = data[:maxFrameSize]
		}
		data = data[len(chunk):]
		fin := len(data) == 0
		op := WSContinuation
		if first {
			op = opcode
			first = false
		}
		if err := ws.writeRawFrameLocked(fin, op, chunk); err != nil {
			return err
		}
	}
	return nil
}

func (ws *WSConn) writeRawFrameLocked(fin bool, opcode WSOpcode, data []byte) error {
	return ws.writeFrameLocked(fin, opcode, data, time.Duration(ws.writeTimeout.Load()))
}

func (ws *WSConn) writeFrameLocked(fin bool, opcode WSOpcode, data []byte, wt time.Duration) error {
	if wt > 0 {
		_ = ws.conn.SetWriteDeadline(time.Now().Add(wt))
		defer ws.conn.SetWriteDeadline(time.Time{})
	}

	var firstByte byte = byte(opcode) & 0x0F
	if fin {
		firstByte |= 0x80
	}

	n := len(data)
	var header [10]byte
	header[0] = firstByte
	hdrLen := 2
	switch {
	case n <= 125:
		header[1] = byte(n)
	case n <= 65535:
		header[1] = 126
		binary.BigEndian.PutUint16(header[2:4], uint16(n))
		hdrLen = 4
	default:
		header[1] = 127
		binary.BigEndian.PutUint64(header[2:10], uint64(n))
		hdrLen = 10
	}

	if _, err := ws.bw.Write(header[:hdrLen]); err != nil {
		return err
	}
	if n > 0 {
		if _, err := ws.bw.Write(data); err != nil {
			return err
		}
	}
	return ws.bw.Flush()
}

// WriteText sends a UTF-8 text message.
func (ws *WSConn) WriteText(msg string) error {
	return ws.WriteFrame(WSText, []byte(msg))
}

// WriteBinary sends a binary WebSocket message.
func (ws *WSConn) WriteBinary(data []byte) error {
	return ws.WriteFrame(WSBinary, data)
}

// WriteJSON marshals v and sends it as a text message.
func (ws *WSConn) WriteJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return ws.WriteFrame(WSText, b)
}

// Ping sends an RFC 6455 ping control frame (payload at most 125 bytes).
func (ws *WSConn) Ping(payload []byte) error {
	return ws.WriteFrame(WSPing, payload)
}

// Close sends a normal close frame and closes the underlying connection.
func (ws *WSConn) Close() error {
	return ws.CloseWithCode(WSCloseNormal, "")
}

// CloseWithCode sends a close frame carrying code and an optional UTF-8 reason,
// stops any active heartbeat, and closes the underlying connection.
func (ws *WSConn) CloseWithCode(code WSCloseCode, reason string) error {
	return ws.closeInternal(code, reason, true)
}

func (ws *WSConn) closeInternal(code WSCloseCode, reason string, stopHB bool) error {
	var err error
	if ws.closed.CompareAndSwap(false, true) {
		// An in-progress write may be blocked indefinitely. Do not wait for
		// its lock or splice a control frame into a partially written frame.
		// Closing the transport releases both the writer and the reader.
		if ws.writeMu.TryLock() {
			wt := time.Duration(ws.writeTimeout.Load())
			if wt <= 0 || wt > time.Second {
				wt = time.Second
			}
			_ = ws.writeFrameLocked(true, WSClose, formatClosePayload(code, reason), wt)
			ws.writeMu.Unlock()
		}
		err = ws.conn.Close()
	}
	if stopHB {
		ws.hbMu.Lock()
		ws.stopHeartbeatLocked()
		ws.hbMu.Unlock()
	}
	return err
}

// ParseClosePayload decodes an RFC 6455 close frame payload into its status code and reason.
func ParseClosePayload(payload []byte) (WSCloseCode, string, bool) {
	if len(payload) < 2 {
		return 0, "", false
	}
	return WSCloseCode(binary.BigEndian.Uint16(payload[:2])), string(payload[2:]), true
}

func formatClosePayload(code WSCloseCode, reason string) []byte {
	if code == 0 {
		return nil
	}
	if len(reason) > 123 {
		reason = truncateUTF8(reason, 123)
	}
	buf := make([]byte, 2+len(reason))
	binary.BigEndian.PutUint16(buf[:2], uint16(code))
	copy(buf[2:], reason)
	return buf
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}

func validateClosePayload(payload []byte) error {
	if len(payload) == 0 {
		return nil
	}
	if len(payload) == 1 {
		return fmt.Errorf("%w: 1-byte close payload", ErrWSProtocol)
	}
	code := binary.BigEndian.Uint16(payload[:2])
	if !isValidWireCloseCode(code) {
		return fmt.Errorf("%w: invalid close status code %d", ErrWSProtocol, code)
	}
	if !utf8.Valid(payload[2:]) {
		return ErrWSInvalidUTF8
	}
	return nil
}

func isValidWireCloseCode(code uint16) bool {
	switch {
	case code >= 1000 && code <= 1003:
		return true
	case code >= 1007 && code <= 1014:
		return true
	case code >= 3000 && code <= 4999:
		return true
	default:
		return false
	}
}

func isControlOpcode(op WSOpcode) bool {
	return (op & 0x08) != 0
}

func headerContainsToken(h http.Header, key, token string) bool {
	for _, v := range h.Values(key) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

func parseWSProtocols(h http.Header) []string {
	var out []string
	for _, v := range h.Values("Sec-WebSocket-Protocol") {
		for _, part := range strings.Split(v, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func isValidWSToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c >= 0x7F || strings.ContainsRune("()<>@,;:\\\"/[]?={}", rune(c)) {
			return false
		}
	}
	return true
}

func negotiateWSSubprotocol(h http.Header, opts WSUpgradeOptions) (string, error) {
	offered := parseWSProtocols(h)
	var selected string
	if opts.SelectSubprotocol != nil {
		selected = strings.TrimSpace(opts.SelectSubprotocol(offered))
		if selected != "" {
			if !isValidWSToken(selected) || !slices.Contains(offered, selected) {
				return "", InternalServerError("selected websocket subprotocol %q was not offered by client", selected)
			}
		}
	} else if len(opts.Subprotocols) > 0 {
		for _, candidate := range opts.Subprotocols {
			if slices.Contains(offered, candidate) {
				selected = candidate
				break
			}
		}
	}
	if selected == "" && opts.RequireSubprotocol {
		return "", BadRequest("unsupported websocket subprotocol")
	}
	return selected, nil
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

// CloseAll closes every registered connection with the given close code and reason
// and clears the hub.
func (h *WSHub) CloseAll(code WSCloseCode, reason string) {
	h.mu.Lock()
	conns := make([]*WSConn, 0, len(h.clients))
	for c := range h.clients {
		conns = append(conns, c)
	}
	clear(h.clients)
	clear(h.rooms)
	h.mu.Unlock()

	for _, c := range conns {
		_ = c.CloseWithCode(code, reason)
	}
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
