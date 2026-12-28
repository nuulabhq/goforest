package fastengine

import (
	"context"
	"errors"
	"net/http"
	"sync"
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

// copyRequest owns the target, headers and body in one allocation. The parser
// has already checked the HTTP version, so skip those wire-only bytes. Only
// the body is exposed as mutable bytes, disjoint from the strings.
func (r *request) copyRequest(dst *forest.BufferedRequest, message []byte) {
	target := message[r.target:r.targetEnd]
	fields := message[r.fields:]
	owned := make([]byte, len(target)+len(fields))
	copy(owned, target)
	copy(owned[len(target):], fields)
	end := len(owned) - r.length
	text := unsafe.String(unsafe.SliceData(owned), end)
	dst.Method = r.method
	dst.Target = text[:len(target)]
	dst.Header = text[len(target):]
	dst.Host = dst.Header[r.host-r.fields : r.hostEnd-r.fields]
	dst.Body = owned[end:]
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
	x := &exchange{}
	r.copyRequest(&x.req, message)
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
	x.ctx.scope = c.scope
	x.req.Context = &x.ctx
	defer x.ctx.finish()
	expired := func() bool { return false }
	if s.config.HandlerTimeout > 0 {
		ctx, cancel := context.WithTimeout(c.scope.context(), s.config.HandlerTimeout)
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

// scope is a child of the server's context shared by some of the connections.
// A cancelable context locks its parent when it starts and when it ends, so
// registering every request with the server's context would make all of them
// wait for one mutex. Cancelling the server's context still reaches each
// request before the cancel function returns.
type scope struct {
	server *server
	once   sync.Once
	ctx    context.Context
	cancel context.CancelFunc // never needed, since the server's context ends it
	_      [64]byte           // keep neighbours off this cache line
}

// The scopes of a server. More of them than processors makes it unlikely that
// two busy connections share one.
const scopeCount = 64

func (s *server) scope(connection uint64) *scope { return &s.scopes[connection%scopeCount] }

// context is called only while serving, once the server's context is final.
func (p *scope) context() context.Context {
	p.once.Do(func() { p.ctx, p.cancel = context.WithCancel(p.server.base) })
	return p.ctx
}

// requestContext is cancelled when its request ends. Most handlers never wait
// on it, so it registers with its scope only when one does.
type requestContext struct {
	scope *scope
	live  atomic.Pointer[liveContext] // nil, finished, or a registered context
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
		return c.scope.server.base, false
	case finished:
		return c.scope.server.base, true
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
		ctx, cancel := context.WithCancel(c.scope.context())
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

func (c *requestContext) Deadline() (time.Time, bool) { return c.scope.server.base.Deadline() }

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
