package fastengine

import (
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// conn answers ordinary requests while fasthttp waits for the first byte of
// one, and returns only the messages it does not recognize. fasthttp still
// owns accepting, concurrency limits, error replies and unusual requests.
//
// Only the goroutine serving the connection calls its methods, except Close.
type conn struct {
	net.Conn
	server      *server
	read, write deadline
	state       atomic.Int32
	boundary    bool // the next byte read starts a request
	served      bool // a request finished, so waiting is idle time
	size        int  // length of fasthttp's empty read buffer
	host        string
	err         error // follows the bytes already returned
}

const (
	stateOpen    int32 = iota // closing is always allowed
	stateIdle                 // waiting for another request
	stateServing              // finish the response first
	stateClosed
)

func (s *server) track(c net.Conn) net.Conn {
	fc := &conn{Conn: c, server: s, boundary: true}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conns == nil {
		s.conns = make(map[*conn]struct{})
	}
	s.conns[fc] = struct{}{}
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

func (c *conn) Read(p []byte) (int, error) {
	if c.boundary && (c.size == 0 || len(p) == c.size) && c.server.app != nil {
		c.size, c.boundary = len(p), false
		n, err := c.serve(p)
		c.state.CompareAndSwap(stateIdle, stateOpen)
		c.state.CompareAndSwap(stateServing, stateOpen)
		return n, err
	}
	if c.err != nil {
		return 0, c.err
	}
	return c.receive(p)
}

func (c *conn) receive(p []byte) (int, error) {
	if err := c.read.arm(c.server.slack, c.Conn.SetReadDeadline); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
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

var outputs = sync.Pool{New: func() any { return new([]byte) }}

// serve uses p, fasthttp's empty read buffer, as its own. It returns when a
// message needs fasthttp or the connection ends.
func (c *conn) serve(p []byte) (int, error) {
	s := c.server
	var (
		r      request
		off, n int
		o      = output{server: s}
		buf    *[]byte // o.out is borrowed while a response is pending
	)
	release := func() {
		if buf != nil && cap(o.out) <= 2*flushSize {
			*buf = o.out[:0]
			outputs.Put(buf)
		}
		buf, o.out = nil, nil
	}
	defer release()
	flush := func() error {
		if len(o.out) == 0 {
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
				if need = r.end + r.length; need > len(p) || r.length > s.config.MaxRequestBodySize {
					found = unusual
				} else if n-off < need {
					found = incomplete
				}
			}
		}
		if found == ordinary && !s.closed.Load() {
			if buf == nil {
				buf = outputs.Get().(*[]byte)
				o.out = *buf
			}
			keep := s.answer(c, p[off:off+need], &r, &o)
			off, need = off+need, 0
			timed, c.served = false, true
			if !keep {
				_ = flush()
				return 0, io.EOF
			}
			if len(o.out) >= flushSize {
				if flush() != nil {
					return 0, io.EOF
				}
			}
			continue
		}
		if flush() != nil {
			return 0, io.EOF
		}
		n = copy(p, p[off:n])
		off = 0
		if found != incomplete || n == len(p) {
			reading()
			return n, nil
		}
		if n > 0 {
			reading()
		} else if c.served {
			c.state.Store(stateIdle)
			if s.closed.Load() {
				return 0, io.EOF
			}
		}
		m, err := c.receive(p[n:])
		if state := c.state.Load(); state == stateClosed || !c.state.CompareAndSwap(state, stateServing) {
			return 0, io.EOF
		}
		n += m
		if err != nil {
			if n == 0 && c.served {
				return 0, io.EOF // close quietly between requests
			}
			if n == 0 {
				return 0, err
			}
			c.err = err
			return n, nil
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

func (c *conn) SetReadDeadline(t time.Time) error  { c.read.want = t; return nil }
func (c *conn) SetWriteDeadline(t time.Time) error { c.write.want = t; return nil }

func (c *conn) SetDeadline(t time.Time) error {
	c.read.want, c.write.want = t, t
	return nil
}
