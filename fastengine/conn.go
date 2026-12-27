package fastengine

import (
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/valyala/fasthttp"
)

// conn answers ordinary requests while fasthttp waits for the first byte of
// one, and returns only the messages it does not recognize. fasthttp still
// owns accepting, concurrency limits, error replies and unusual requests.
//
// Only the goroutine serving the connection calls its methods, except Close.
type conn struct {
	net.Conn
	server      *server
	scope       *scope
	socket      *socket // nil unless it can wait without a read buffer
	read, write deadline
	state       atomic.Int32
	boundary    bool // the next byte read starts a request
	served      bool // a request finished, so waiting is idle time
	large       bool // a message or batch outgrew the small buffer
	host        string
	rest        []byte    // bytes fasthttp must read before the socket's
	lent        *[]byte   // the buffer holding rest
	limit       time.Time // read deadline of the message being handed over
	err         error     // follows rest
}

const (
	stateOpen    int32 = iota // closing is always allowed
	stateIdle                 // waiting for another request
	stateServing              // finish the response first
	stateClosed
)

func (s *server) track(c net.Conn) net.Conn {
	fc := &conn{Conn: c, server: s, boundary: true, large: s.readSize <= smallBuffer}
	if s.app != nil {
		fc.socket = newSocket(s, c)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conns == nil {
		s.conns = make(map[*conn]struct{})
	}
	s.conns[fc] = struct{}{}
	fc.scope = s.scope(s.tracked)
	s.tracked++
	return fc
}

// closeIdle runs after closed is set. A connection which becomes idle later
// sees that flag itself.
func (s *server) closeIdle() {
	s.mu.Lock()
	var idle []*conn
	for c := range s.conns {
		if c.state.CompareAndSwap(stateIdle, stateClosed) {
			idle = append(idle, c)
		}
	}
	s.mu.Unlock()
	for _, c := range idle {
		c.Close()
	}
}

// Close does nothing while a response is in progress. Only a shutdown calls it
// then, and the serving goroutine ends the connection after that response.
func (c *conn) Close() error {
	for {
		state := c.state.Load()
		if state == stateServing {
			return nil
		}
		if state == stateClosed || c.state.CompareAndSwap(state, stateClosed) {
			break
		}
	}
	c.server.mu.Lock()
	delete(c.server.conns, c)
	c.server.mu.Unlock()
	return c.Conn.Close()
}

// Read hands fasthttp the messages that serve leaves to it.
func (c *conn) Read(p []byte) (int, error) {
	if c.boundary && c.server.app != nil && len(c.rest) == 0 && len(p) > 0 {
		c.boundary = false
		err := c.serve()
		c.state.CompareAndSwap(stateIdle, stateOpen)
		c.state.CompareAndSwap(stateServing, stateOpen)
		if err != nil {
			return 0, err
		}
	}
	if len(c.rest) > 0 {
		n := copy(p, c.rest)
		if c.rest = c.rest[n:]; len(c.rest) == 0 {
			c.server.putBuffer(c.lent)
			c.rest, c.lent = nil, nil
		}
		return n, nil
	}
	if c.err != nil {
		return 0, c.err
	}
	return c.receive(p)
}

// connState follows fasthttp's view of the connection. Only a read between these
// two states starts a request. Any other read continues one, even if fasthttp
// had it buffered behind an earlier request.
func (s *server) connState(nc net.Conn, state fasthttp.ConnState) {
	c, ok := nc.(*conn)
	if !ok {
		return
	}
	switch state {
	case fasthttp.StateIdle:
		c.boundary, c.served, c.limit = true, true, time.Time{}
	case fasthttp.StateActive:
		c.boundary = false
	}
}

func (c *conn) receive(p []byte) (int, error) {
	if err := c.read.arm(c.server.slack, c.Conn.SetReadDeadline); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}

// await waits for the start of a message and returns the buffer it is in, which
// can be nil after an error.
func (c *conn) await() (*[]byte, int, error) {
	if c.socket == nil {
		in := c.server.getBuffer(c.large)
		n, err := c.receive(*in)
		return in, n, err
	}
	if err := c.read.arm(c.server.slack, c.Conn.SetReadDeadline); err != nil {
		return nil, 0, err
	}
	return c.socket.read(c.large)
}

func (c *conn) Write(p []byte) (int, error) {
	if err := c.write.arm(c.server.slack, c.Conn.SetWriteDeadline); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

// Pending responses are written together once no complete request is buffered,
// or when they reach this size.
const flushSize = 64 << 10

// Only a connection with a response in progress holds an output.
var outputs = sync.Pool{New: func() any { return new(output) }}

// recycle drops everything that refers to a request or its connection, so an
// idle connection does not keep its last request alive.
func (o *output) recycle() {
	clear(o.fields)
	o.dropBody()
	giveBack(o.outBuffer, o.out)
	*o = output{fields: o.fields[:0]}
	outputs.Put(o)
}

// Most requests fit in this much, so a connection reads into a buffer of
// ReadBufferSize only once it needs one, and then keeps using that size.
const smallBuffer = 4 << 10

// getBuffer returns a read buffer. No request refers to it, since answer and
// fasthttp both copy what they keep.
func (s *server) getBuffer(large bool) *[]byte {
	pool, size := &s.small, smallBuffer
	if large {
		pool, size = &s.large, s.readSize
	}
	if v, ok := pool.Get().(*[]byte); ok {
		return v
	}
	b := make([]byte, size)
	return &b
}

func (s *server) putBuffer(b *[]byte) {
	if len(*b) == s.readSize {
		s.large.Put(b)
	} else {
		s.small.Put(b)
	}
}

// serve returns nil when a message needs fasthttp, with its bytes in c.rest, or
// an error when the connection ends.
func (c *conn) serve() error {
	s := c.server
	var in *[]byte // nil while nothing is buffered
	var p []byte   // *in
	defer func() {
		if c.lent == nil && in != nil {
			s.putBuffer(in)
		}
	}()
	// handOver lends fasthttp the buffer until it has read b.
	handOver := func(b []byte) {
		c.rest, c.lent, c.limit = b, in, c.read.want
	}
	var (
		r      request
		off, n int
		o      *output // borrowed while a response is pending
	)
	release := func() {
		if o != nil {
			o.recycle()
			o = nil
		}
	}
	defer release()
	flush := func() error {
		if o == nil {
			return nil
		}
		now := time.Now()
		c.write.want = after(now, s.config.WriteTimeout)
		c.read.want = after(now, s.config.IdleTimeout)
		_, err := c.Write(o.out)
		release()
		return err
	}
	// The rest of a request gets one read timeout from its first bytes, not
	// the idle one. A new connection keeps the deadline set when it opened.
	timed := !c.served
	reading := func() {
		if !timed {
			timed, c.read.want = true, after(time.Now(), s.http.ReadTimeout)
		}
	}
	for need := 0; ; {
		found := incomplete
		if off < n && n-off >= need {
			if found = r.parse(p[off:n], c.host); found == ordinary {
				if need = r.end + r.length; need > s.readSize || r.length > s.config.MaxRequestBodySize {
					found = unusual
				} else if n-off < need {
					found = incomplete
				}
			}
		}
		if found == ordinary && !s.closed.Load() {
			if o == nil {
				o = outputs.Get().(*output)
				o.server = s
			}
			message := p[off : off+need]
			off, need = off+need, 0
			var spent *[]byte
			if off == n {
				// answer returns the buffer before it runs the handler.
				spent, in, p, off, n = in, nil, nil, 0, 0
			}
			keep := s.answer(c, message, spent, &r, o)
			timed, c.served = false, true
			if !keep {
				_ = flush()
				return io.EOF
			}
			if len(o.out) >= flushSize {
				if flush() != nil {
					return io.EOF
				}
			}
			continue
		}
		if flush() != nil {
			return io.EOF
		}
		if found != incomplete || n-off == s.readSize {
			reading()
			handOver(p[off:n])
			return nil
		}
		var m int
		var err error
		if n == off { // in is nil here
			off, n = 0, 0
			if c.served {
				c.state.Store(stateIdle)
				if s.closed.Load() {
					return io.EOF
				}
			}
			in, m, err = c.await()
			if in != nil {
				p = *in
			}
		} else {
			if !c.large && (n == len(p) || need > len(p)) {
				// This message or a batch of them needs more room.
				c.large = true
				next := s.getBuffer(true)
				n = copy(*next, p[off:n])
				s.putBuffer(in)
				in, p = next, *next
			} else {
				n = copy(p, p[off:n])
			}
			off = 0
			reading()
			m, err = c.receive(p[n:])
		}
		if state := c.state.Load(); state == stateClosed || !c.state.CompareAndSwap(state, stateServing) {
			return io.EOF
		}
		n += m
		if err != nil {
			if n == 0 && c.served {
				return io.EOF // close quietly between requests
			}
			if n == 0 {
				var timeout net.Error
				if errors.As(err, &timeout) && timeout.Timeout() {
					// fasthttp cannot tell this from a closed connection.
					o = outputs.Get().(*output)
					o.server = s
					o.reset()
					(&response{o}).fail(http.StatusRequestTimeout)
					_ = flush()
				}
				return err
			}
			handOver(p[:n])
			c.err = err
			return nil
		}
	}
}

func after(now time.Time, d time.Duration) time.Time {
	if d <= 0 {
		return time.Time{}
	}
	return now.Add(d)
}

// deadline is armed only when an operation could wait under it. Each move
// updates a runtime timer, and most are replaced before the next read or
// write. A move smaller than slack is skipped, so a timeout can fire early by
// that much but never late.
type deadline struct{ want, armed time.Time }

func (d *deadline) arm(slack time.Duration, apply func(time.Time) error) error {
	if d.want.Equal(d.armed) {
		return nil
	}
	if !d.want.IsZero() && !d.armed.IsZero() {
		if later := d.want.Sub(d.armed); later >= 0 && later < slack {
			return nil
		}
	}
	if err := apply(d.want); err != nil {
		return err
	}
	d.armed = d.want
	return nil
}

// SetReadDeadline never extends the deadline of a message that serve began to
// read. fasthttp starts its own timeout when it receives the first byte.
func (c *conn) SetReadDeadline(t time.Time) error {
	if !c.limit.IsZero() && t.After(c.limit) {
		t = c.limit
	}
	c.read.want = t
	return nil
}

func (c *conn) SetWriteDeadline(t time.Time) error { c.write.want = t; return nil }

func (c *conn) SetDeadline(t time.Time) error {
	c.write.want = t
	return c.SetReadDeadline(t)
}
