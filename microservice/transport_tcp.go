package microservice

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

const maxTCPFrameBytes = 16 << 20 // 16MB frame safety cap

func writeFrame(w io.Writer, data []byte) error {
	if len(data) > maxTCPFrameBytes {
		return fmt.Errorf("microservice/tcp: frame %d exceeds max %d bytes", len(data), maxTCPFrameBytes)
	}
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(data)))
	if _, err := w.Write(lenBuf[:]); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}

func readFrame(r io.Reader) ([]byte, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(lenBuf[:])
	if n > maxTCPFrameBytes {
		return nil, fmt.Errorf("microservice/tcp: frame %d exceeds max %d bytes", n, maxTCPFrameBytes)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

/* ───────────────────────── TCP Server Transport ───────────────────────── */

// TCPServerTransport serves multiplexed, length-prefixed JSON RPC frames over TCP
// (NestJS's default microservice transport, upgraded with concurrent request multiplexing).
type TCPServerTransport struct {
	addr string

	mu       sync.Mutex
	ln       net.Listener
	conns    map[net.Conn]struct{}
	closed   bool
	wg       sync.WaitGroup
}

// NewTCPServer creates a TCP ServerTransport listening on addr (e.g. ":9000" or "127.0.0.1:0").
func NewTCPServer(addr string) *TCPServerTransport {
	return &TCPServerTransport{
		addr:  addr,
		conns: make(map[net.Conn]struct{}),
	}
}

func (t *TCPServerTransport) Name() string { return "tcp" }

// Addr returns the bound TCP address (useful when listening on ":0").
func (t *TCPServerTransport) Addr() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ln != nil {
		return t.ln.Addr().String()
	}
	return t.addr
}

func (t *TCPServerTransport) Serve(ctx context.Context, dispatch Dispatcher) error {
	ln, err := net.Listen("tcp", t.addr)
	if err != nil {
		return fmt.Errorf("microservice/tcp: listen %s: %w", t.addr, err)
	}
	t.mu.Lock()
	t.ln = ln
	t.closed = false
	t.mu.Unlock()

	t.wg.Add(1)
	go func() {
		defer t.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			t.mu.Lock()
			if t.closed {
				t.mu.Unlock()
				_ = conn.Close()
				return
			}
			t.conns[conn] = struct{}{}
			t.mu.Unlock()

			t.wg.Add(1)
			go t.handleConn(ctx, conn, dispatch)
		}
	}()
	return nil
}

func (t *TCPServerTransport) handleConn(ctx context.Context, conn net.Conn, dispatch Dispatcher) {
	defer func() {
		t.mu.Lock()
		delete(t.conns, conn)
		t.mu.Unlock()
		_ = conn.Close()
		t.wg.Done()
	}()

	reader := bufio.NewReader(conn)
	var writeMu sync.Mutex

	for {
		frame, err := readFrame(reader)
		if err != nil {
			return
		}
		var env Envelope
		if err := json.Unmarshal(frame, &env); err != nil {
			continue
		}

		// Handle each incoming request concurrently so slow RPCs never block fast ones
		t.wg.Add(1)
		go func(e Envelope) {
			defer t.wg.Done()
			reply := dispatch(ctx, e)
			if e.Kind == KindEvent || reply == nil {
				return
			}
			raw, err := json.Marshal(reply)
			if err != nil {
				return
			}
			writeMu.Lock()
			_ = writeFrame(conn, raw)
			writeMu.Unlock()
		}(env)
	}
}

func (t *TCPServerTransport) Close(ctx context.Context) error {
	t.mu.Lock()
	t.closed = true
	ln := t.ln
	conns := make([]net.Conn, 0, len(t.conns))
	for c := range t.conns {
		conns = append(conns, c)
	}
	t.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}

	done := make(chan struct{})
	go func() {
		t.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

/* ───────────────────────── TCP Client Transport ───────────────────────── */

// TCPClientTransport multiplexes concurrent RPC requests and events over a
// persistent framed TCP connection with automatic reconnection.
type TCPClientTransport struct {
	addr        string
	dialTimeout time.Duration

	mu      sync.Mutex
	conn    net.Conn
	writeMu sync.Mutex
	pending map[string]chan *Reply
	closed  bool
}

// NewTCPClient creates a multiplexed TCP ClientTransport connecting to addr.
func NewTCPClient(addr string) *TCPClientTransport {
	return &TCPClientTransport{
		addr:        addr,
		dialTimeout: 5 * time.Second,
		pending:     make(map[string]chan *Reply),
	}
}

func (c *TCPClientTransport) Name() string { return "tcp" }

func (c *TCPClientTransport) ensureConn() (net.Conn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, net.ErrClosed
	}
	if c.conn != nil {
		return c.conn, nil
	}
	conn, err := net.DialTimeout("tcp", c.addr, c.dialTimeout)
	if err != nil {
		return nil, fmt.Errorf("microservice/tcp: dial %s: %w", c.addr, err)
	}
	c.conn = conn
	go c.readLoop(conn)
	return conn, nil
}

func (c *TCPClientTransport) readLoop(conn net.Conn) {
	reader := bufio.NewReader(conn)
	for {
		frame, err := readFrame(reader)
		if err != nil {
			c.dropConn(conn, err)
			return
		}
		var rep Reply
		if err := json.Unmarshal(frame, &rep); err != nil {
			continue
		}
		c.mu.Lock()
		ch, ok := c.pending[rep.ID]
		if ok {
			delete(c.pending, rep.ID)
		}
		c.mu.Unlock()
		if ok {
			ch <- &rep
		}
	}
}

func (c *TCPClientTransport) dropConn(conn net.Conn, cause error) {
	_ = conn.Close()
	c.mu.Lock()
	if c.conn == conn {
		c.conn = nil
	}
	pending := c.pending
	c.pending = make(map[string]chan *Reply)
	c.mu.Unlock()

	for id, ch := range pending {
		ch <- &Reply{
			ID: id,
			Error: &RPCError{
				Status:  503,
				Code:    "transport_disconnected",
				Message: fmt.Sprintf("tcp connection lost: %v", cause),
			},
		}
	}
}

func (c *TCPClientTransport) Send(ctx context.Context, env Envelope) (*Reply, error) {
	conn, err := c.ensureConn()
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}

	replyCh := make(chan *Reply, 1)
	c.mu.Lock()
	c.pending[env.ID] = replyCh
	c.mu.Unlock()

	c.writeMu.Lock()
	writeErr := writeFrame(conn, raw)
	c.writeMu.Unlock()
	if writeErr != nil {
		c.mu.Lock()
		delete(c.pending, env.ID)
		c.mu.Unlock()
		c.dropConn(conn, writeErr)
		return nil, writeErr
	}

	select {
	case rep := <-replyCh:
		return rep, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, env.ID)
		c.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (c *TCPClientTransport) Emit(_ context.Context, env Envelope) error {
	conn, err := c.ensureConn()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	err = writeFrame(conn, raw)
	c.writeMu.Unlock()
	if err != nil {
		c.dropConn(conn, err)
	}
	return err
}

func (c *TCPClientTransport) Close() error {
	c.mu.Lock()
	c.closed = true
	conn := c.conn
	c.conn = nil
	pending := c.pending
	c.pending = make(map[string]chan *Reply)
	c.mu.Unlock()

	for _, ch := range pending {
		close(ch)
	}
	if conn != nil {
		return conn.Close()
	}
	return errors.Join()
}
