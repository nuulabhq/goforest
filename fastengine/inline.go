package fastengine

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/nuulabhq/goforest"
)

type bufferedHandler interface {
	ServeBuffered(http.ResponseWriter, *forest.BufferedRequest)
}

// exchange groups the per-request state in one allocation. It is never
// pooled, since a handler may retain any part of it.
type exchange struct {
	req forest.BufferedRequest
	ctx requestContext
	res response
}

// answer runs one ordinary request and appends its response to o. It reports
// whether the connection can carry another request. spent is the read buffer if
// message is the last in it. A slow handler must not hold on to that.
func (s *server) answer(c *conn, message []byte, spent *[]byte, r *request, o *output) (keep bool) {
	o.reset()
	o.head = r.method == http.MethodHead
	if s.slots != nil {
		if !s.acquire() {
			if spent != nil {
				s.putBuffer(spent)
			}
			(&response{o}).fail(http.StatusServiceUnavailable)
			return false
		}
		defer s.release()
	}
	// One owned copy holds every string and the body. The read buffer is
	// reused for the next request, and nothing writes to the copy again.
	owned := append([]byte(nil), message[r.target:]...)
	text := unsafe.String(unsafe.SliceData(owned), r.end-r.target)
	x := &exchange{}
	x.req.Method = r.method
	x.req.Target = text[:r.targetEnd-r.target]
	x.req.Header = text[r.fields-r.target:]
	x.req.Host = text[r.host-r.target : r.hostEnd-r.target]
	x.req.Body = owned[r.end-r.target:]
	x.req.RemoteAddr = c.Conn.RemoteAddr()
	if c.host != x.req.Host {
		c.host = string(message[r.host:r.hostEnd]) // do not pin the message
	}
	if spent != nil {
		s.putBuffer(spent) // message is invalid from here
	}
	x.res.output = o
	defer func() {
		if v := recover(); v != nil {
			if v != http.ErrAbortHandler {
				s.log.Error("fastengine: HTTP handler panicked")
			}
			x.res.fail(http.StatusInternalServerError)
		}
		keep, x.res.output = !o.close, nil
	}()
	x.ctx.server = s
	x.req.Context = &x.ctx
	defer x.ctx.finish()
	expired := func() bool { return false }
	if s.config.HandlerTimeout > 0 {
		ctx, cancel := context.WithTimeout(s.base, s.config.HandlerTimeout)
		defer cancel()
		x.req.Context = ctx
		// The application may replace the request's context, but not this one.
		expired = func() bool { return errors.Is(ctx.Err(), context.DeadlineExceeded) }
	}
	s.app.ServeBuffered(&x.res, &x.req)
	if expired() {
		x.res.fail(http.StatusGatewayTimeout)
		return
	}
	x.res.complete()
	return
}

// requestContext is cancelled when its request ends. Most handlers never wait
// on it, so it registers with the server's context only when one does.
type requestContext struct {
	server *server
	live   atomic.Pointer[liveContext] // nil, finished, or a registered context
}

type liveContext struct {
	context.Context
	cancel context.CancelFunc
}

// finished marks a request that ended before anything waited on it.
var finished = new(liveContext)

// current returns the server's context until something waits on this one.
func (c *requestContext) current() (ctx context.Context, done bool) {
	switch live := c.live.Load(); live {
	case nil:
		return c.server.base, false
	case finished:
		return c.server.base, true
	default:
		return live, false // it reports its own cancellation
	}
}

func (c *requestContext) Done() <-chan struct{} {
	for {
		live := c.live.Load()
		if live != nil && live != finished {
			return live.Done()
		}
		ctx, cancel := context.WithCancel(c.server.base)
		if live == finished {
			cancel()
		}
		if c.live.CompareAndSwap(live, &liveContext{ctx, cancel}) {
			return ctx.Done()
		}
		cancel()
	}
}

func (c *requestContext) finish() {
	if !c.live.CompareAndSwap(nil, finished) {
		c.live.Load().cancel()
	}
}

func (c *requestContext) Deadline() (time.Time, bool) { return c.server.base.Deadline() }

func (c *requestContext) Err() error {
	ctx, done := c.current()
	if err := ctx.Err(); err != nil || !done {
		return err
	}
	return context.Canceled
}

// Value reaches the live context once it exists. The context package looks up
// its own cancelable parent this way.
func (c *requestContext) Value(key any) any {
	ctx, _ := c.current()
	return ctx.Value(key)
}
