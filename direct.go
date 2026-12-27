package forest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/nuulabhq/goforest/internal/fastjson"
	"golang.org/x/net/http/httpguts"
)

// BufferedRequest is a complete HTTP/1.1 request for [App.ServeBuffered].
// Every field must be owned by this request, and a value can be served once.
// The application may keep strings, the body and the context after the handler
// returns.
//
// An engine must validate the message first and send anything unusual through
// [App.ServeHTTP] instead. This form cannot represent transfer encodings,
// trailers, folded headers, upgrades or an absolute request target.
type BufferedRequest struct {
	Method string
	// Target is the path and optional query. It starts with exactly one slash
	// and has no fragment, spaces, control bytes or percent escapes in the path.
	Target string
	// Host is the validated, non-empty Host header.
	Host string
	// Header holds the "Name: value" lines, separated by CRLF.
	Header string
	Body   []byte
	// RemoteAddr must remain valid after the connection closes.
	RemoteAddr net.Addr
	Context    context.Context

	ctx Ctx // shares the engine's allocation
}

// ServeBuffered runs the same routing and handler pipeline as [App.ServeHTTP].
// It lets an [HTTPEngine] dispatch without building an [http.Request].
// [Ctx.Request] builds one on first use, so handlers and middleware see no
// difference.
func (a *App) ServeBuffered(w http.ResponseWriter, r *BufferedRequest) {
	ctx := &r.ctx
	ctx.init(w, a.container)
	ctx.direct = r
	defer func() {
		// Like net/http, remove uploaded files when the handler returns.
		if r := ctx.req.Load(); r != nil && r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	a.serve(w, ctx)
}

// directWriter is implemented by engines which can respond without a header
// map. A method that declines leaves the regular path in charge.
type directWriter interface {
	ForestHeader(name, value string, add bool) (handled bool)
	ForestWrite(status int, contentType string, body []byte) (handled bool, err error)
}

// Request returns the underlying *http.Request. On a matched route,
// Request().PathValue(name) exposes the same captures as [Ctx.Param].
func (c *Ctx) Request() *http.Request {
	if r := c.req.Load(); r != nil || c.direct == nil {
		return r
	}
	// Handlers may share a Ctx between goroutines. Build one request for all.
	c.directMu.Lock()
	defer c.directMu.Unlock()
	if r := c.req.Load(); r != nil {
		return r
	}
	r := c.direct.httpRequest(c.bodyUsed)
	if c.route != nil {
		c.route.eachPathValue(c, r.SetPathValue)
	}
	c.req.Store(r)
	return r
}

// unbuilt returns the direct request until something needs the full
// *http.Request, which then holds the current state.
func (c *Ctx) unbuilt() *BufferedRequest {
	if c.direct == nil || c.req.Load() != nil {
		return nil
	}
	return c.direct
}

func (b *BufferedRequest) path() string {
	path, _, _ := strings.Cut(b.Target, "?")
	return path
}

func (b *BufferedRequest) httpRequest(bodyUsed bool) *http.Request {
	u, err := url.ParseRequestURI(b.Target)
	if err != nil {
		// The engine broke the Target contract. Keep the routed path.
		u = &url.URL{Path: b.path()}
	}
	r := (&http.Request{
		Method: b.Method, URL: u, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Host: b.Host, RequestURI: b.Target, ContentLength: int64(len(b.Body)), Body: http.NoBody,
	}).WithContext(b.Context)
	if b.RemoteAddr != nil {
		r.RemoteAddr = b.RemoteAddr.String()
	}
	if len(b.Body) > 0 {
		body := b.Body
		if bodyUsed {
			body = nil
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	n := strings.Count(b.Header, "\n")
	r.Header = make(http.Header, n)
	values := make([]string, n+1)
	for rest := b.Header; ; {
		var name, value string
		var ok bool
		if name, value, rest, ok = nextHeader(rest); !ok {
			break
		}
		name = http.CanonicalHeaderKey(name)
		if name == "Host" {
			continue // promoted to Request.Host
		}
		if list := r.Header[name]; list != nil {
			r.Header[name] = append(list, value)
			continue
		}
		values[0] = value
		r.Header[name] = values[:1:1]
		values = values[1:]
	}
	r.Close = httpguts.HeaderValuesContainsToken(r.Header["Connection"], "close")
	return r
}

func nextHeader(block string) (name, value, rest string, ok bool) {
	line, rest, _ := strings.Cut(block, "\n")
	colon := strings.IndexByte(line, ':')
	if colon <= 0 {
		return "", "", "", false
	}
	return line[:colon], strings.Trim(line[colon+1:], " \t\r"), rest, true
}

// header matches http.Header.Get on the request httpRequest builds.
func (b *BufferedRequest) header(key string) string {
	if key == "" || equalASCII(key, "Host") || strings.IndexByte(key, ':') >= 0 {
		return ""
	}
	for rest := b.Header; rest != ""; {
		line := rest
		if i := strings.IndexByte(rest, '\n'); i >= 0 {
			line, rest = rest[:i], rest[i+1:]
		} else {
			rest = ""
		}
		if n := len(key); len(line) > n && line[n] == ':' && equalASCII(line[:n], key) {
			return strings.Trim(line[n+1:], " \t\r")
		}
	}
	return ""
}

func equalASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		x, y := a[i], b[i]
		if x == y {
			continue
		}
		if x|0x20 != y|0x20 || x|0x20 < 'a' || x|0x20 > 'z' {
			return false
		}
	}
	return true
}

func queryValue(raw, name string) string {
	value, _ := lookupQuery(raw, name)
	return value
}

// lookupQuery returns the first value url.ParseQuery(raw) holds for name.
func lookupQuery(raw, name string) (string, bool) {
	for raw != "" {
		var pair string
		pair, raw, _ = strings.Cut(raw, "&")
		if pair == "" || strings.Contains(pair, ";") {
			continue
		}
		key, value, _ := strings.Cut(pair, "=")
		if strings.ContainsAny(key, "%+") {
			k, err := url.QueryUnescape(key)
			if err != nil {
				continue
			}
			key = k
		}
		if key != name {
			continue
		}
		if !strings.ContainsAny(value, "%+") {
			return value, true
		}
		if v, err := url.QueryUnescape(value); err == nil {
			return v, true
		}
	}
	return "", false
}

func (c *Ctx) rawQuery() string {
	if b := c.unbuilt(); b != nil {
		_, query, _ := strings.Cut(b.Target, "?")
		return query
	}
	return c.Request().URL.RawQuery
}

// decodeBody decodes the first JSON value in the request body, with the
// results and errors of json.NewDecoder(body).Decode(dst).
func (c *Ctx) decodeBody(dst any) error {
	if b := c.unbuilt(); b != nil && !c.bodyUsed {
		if len(b.Body) == 0 {
			return io.EOF
		}
		if fastjson.Decode(b.Body, dst) {
			c.directMu.Lock()
			c.bodyUsed = true
			c.directMu.Unlock()
			return nil
		}
	}
	r := c.Request()
	const limit = 64 << 10
	if r.ContentLength <= 0 || r.ContentLength > limit {
		return json.NewDecoder(r.Body).Decode(dst)
	}
	// Middleware may have replaced the body, so its length is only a hint.
	buf := bodyBuffers.Get().(*bytes.Buffer)
	defer bodyBuffers.Put(buf)
	buf.Reset()
	_, err := buf.ReadFrom(io.LimitReader(r.Body, limit))
	if err == nil && buf.Len() < limit && fastjson.Decode(buf.Bytes(), dst) {
		return nil
	}
	var rest io.Reader = r.Body
	if err != nil {
		rest = failedReader{err}
	}
	return json.NewDecoder(io.MultiReader(bytes.NewReader(buf.Bytes()), rest)).Decode(dst)
}

var bodyBuffers = sync.Pool{New: func() any { return new(bytes.Buffer) }}

type failedReader struct{ err error }

func (r failedReader) Read([]byte) (int, error) { return 0, r.err }

// hasBody reports whether the request came with a body, without reading it.
func (c *Ctx) hasBody() bool {
	if b := c.unbuilt(); b != nil {
		return true // an empty body reads as EOF, like http.NoBody
	}
	return c.Request().Body != nil
}

func (c *Ctx) contentLength() int64 {
	if b := c.unbuilt(); b != nil {
		return int64(len(b.Body))
	}
	return c.Request().ContentLength
}

func unmarshalJSON(data []byte, dst any) error {
	if fastjson.Decode(data, dst) {
		return nil
	}
	return json.Unmarshal(data, dst)
}

func (c *Ctx) readBody() ([]byte, error) {
	if b := c.unbuilt(); b != nil && !c.bodyUsed {
		c.directMu.Lock()
		c.bodyUsed = true
		c.directMu.Unlock()
		return b.Body, nil
	}
	return io.ReadAll(c.Request().Body)
}
