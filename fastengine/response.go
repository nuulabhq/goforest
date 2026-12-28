package fastengine

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/valyala/fasthttp"
	"golang.org/x/net/http/httpguts"
)

// ErrResponseTooLarge reports a write exceeding Engine.MaxResponseBodySize.
// The server discards the entire buffered response and sends a generic 500.
var ErrResponseTooLarge = errors.New("fastengine: response body too large")

// output is the part of a response that never outlives its handler. The
// connection reuses one for each request it answers itself.
type output struct {
	server *server
	dst    *fasthttp.Response // set when fasthttp sends the response
	body   []byte
	length int64
	err    error
	sniff  bool
	dated  bool
	close  bool
	head   bool
	used   bool // since it was taken from the pool

	status, size int
	header       http.Header
	fields       []field // set by ForestHeader while header is nil
	contentType  string  // set by ForestWrite while header is nil

	// Without dst, out[mark:] is the message. Until sealed it holds the status
	// line and header fields, and body collects the handler's writes.
	out    []byte
	mark   int
	sealed int // where the body starts after a single complete write
	tail   int // where the framing fields start in a sealed message

	// The buffers behind out and body, borrowed from the first byte on. Until
	// then a waiting or preempted handler leaves them to other connections.
	outBuffer, bodyBuffer *[]byte
}

var buffers = sync.Pool{New: func() any { return new([]byte) }}

// giveBack returns a borrowed buffer in the state b, which may have moved to a
// larger array. It drops one which grew too large to keep.
func giveBack(from *[]byte, b []byte) {
	if from != nil {
		if cap(b) > 2*flushSize {
			b = nil
		}
		*from = b[:0]
		buffers.Put(from)
	}
}

// begin precedes the first append to out. Responses which already wait there
// keep their buffer.
func (o *output) begin() {
	if o.outBuffer == nil {
		o.outBuffer = buffers.Get().(*[]byte)
		o.out = *o.outBuffer
	}
}

// collect adds to a body whose length is not known yet.
func (o *output) collect(p []byte) {
	if o.bodyBuffer == nil {
		o.bodyBuffer = buffers.Get().(*[]byte)
		o.body = *o.bodyBuffer
	}
	o.body = append(o.body, p...)
}

func (o *output) dropBody() {
	giveBack(o.bodyBuffer, o.body)
	o.body, o.bodyBuffer = nil, nil
}

// reset starts the next message after the ones in out. It keeps nothing of the
// previous request reachable.
func (o *output) reset() {
	if !o.used { // recycle left nothing behind
		o.used = true
		return
	}
	clear(o.fields)
	o.dropBody() // a failed response can leave one
	*o = output{server: o.server, fields: o.fields[:0], out: o.out, outBuffer: o.outBuffer, mark: len(o.out), used: true}
}

// response commits HTTP headers once. Neither the writer nor the header map is
// shared across requests. Setting output to nil when the handler returns keeps
// a retained writer away from the connection's next response.
type response struct{ *output }

const jsonType = "application/json; charset=utf-8" // the common case needs no check

type field struct{ name, value string }

// ForestBufferedResponse tells Forest to decline flush-based streams before
// invoking the producer, even if a middleware wrapper implements Flush.
func (*response) ForestBufferedResponse() {}

func (w *response) Header() http.Header {
	if w.output == nil {
		return make(http.Header) // too late to affect the response
	}
	if w.header == nil {
		w.header = make(http.Header, len(w.fields)+1)
		for _, f := range w.fields {
			w.header[f.name] = append(w.header[f.name], f.value)
		}
		if w.contentType != "" {
			w.header["Content-Type"] = []string{w.contentType}
		}
		clear(w.fields)
		w.fields = w.fields[:0]
	}
	return w.header
}

// ForestHeader records an ordinary field without a header map. It declines
// once the map exists, and for names and values which need checks later.
func (w *response) ForestHeader(name, value string, add bool) bool {
	if w.output == nil || w.header != nil || w.status != 0 || !printableString(value) {
		return false
	}
	if !canonical(name) {
		if !httpguts.ValidHeaderFieldName(name) {
			return false
		}
		name = http.CanonicalHeaderKey(name)
	}
	switch name {
	case "Content-Length", "Transfer-Encoding", "Trailer", "Connection", "Content-Type", "Content-Encoding", "Date":
		return false
	}
	if !add && len(w.fields) > 0 {
		w.fields = slices.DeleteFunc(w.fields, func(f field) bool { return f.name == name })
	}
	if w.fields == nil {
		w.fields = make([]field, 0, 4)
	}
	w.fields = append(w.fields, field{name, strings.Trim(value, " ")})
	return true
}

// canonical reports whether name is already in the form a header map uses, with
// only letters, digits and dashes.
func canonical(name string) bool {
	upper := true
	for i := range len(name) {
		c := name[i]
		switch {
		case c >= 'A' && c <= 'Z' && upper, c >= 'a' && c <= 'z' && !upper, c >= '0' && c <= '9', c == '-':
		default:
			return false
		}
		upper = c == '-'
	}
	return name != ""
}

func printableString(s string) bool {
	for i := range len(s) {
		if s[i] < ' ' || s[i] >= 0x7f {
			return false
		}
	}
	return true
}

// ForestWrite sends a complete response of a known type. It declines when a
// header map or an earlier write means the regular path applies.
func (w *response) ForestWrite(status int, contentType string, body []byte) (bool, error) {
	if w.output == nil || w.header != nil || w.status != 0 || status < 200 || status > 999 {
		return false, nil
	}
	if contentType != jsonType && !printableString(contentType) {
		return false, nil
	}
	if w.dst != nil || w.head || status == http.StatusNoContent || status == http.StatusNotModified || len(body) > w.server.config.MaxResponseBodySize {
		w.Header()["Content-Type"] = []string{contentType}
		w.WriteHeader(status)
		if len(body) == 0 {
			return true, nil
		}
		_, err := w.Write(body)
		return true, err
	}
	w.status, w.length, w.size, w.contentType = status, -1, len(body), contentType
	w.begin()
	b := slices.Grow(w.out, 256+len(body))
	b = appendStatus(b, status)
	b = append(b, w.server.dateLine()...)
	b = append(b, "Content-Type: "...)
	b = append(b, contentType...)
	b = append(b, "\r\n"...)
	for _, f := range w.fields {
		b = appendField(b, f.name, f.value)
	}
	w.tail = len(b)
	b = append(b, "Content-Length: "...)
	b = strconv.AppendInt(b, int64(len(body)), 10)
	b = append(b, "\r\n\r\n"...)
	w.sealed = len(b)
	w.out = append(b, body...)
	return true, nil
}

func (w *response) WriteHeader(status int) {
	if w.output == nil || w.status != 0 {
		return
	}
	if status < 100 || status > 999 {
		panic("fastengine: invalid HTTP status")
	}
	if status < 200 {
		if status == http.StatusSwitchingProtocols {
			w.err = http.ErrNotSupported
		}
		return
	}
	w.status, w.length = status, -1
	if w.dst != nil {
		w.dst.Header.SetStatusCode(status)
	} else {
		w.begin()
		w.out = appendStatus(w.out, status)
	}
	w.sniff = true
	for _, f := range w.fields {
		w.add(f.name, f.value)
	}
	for k, values := range w.header {
		if !httpguts.ValidHeaderFieldName(k) {
			continue
		}
		switch http.CanonicalHeaderKey(k) {
		case "Content-Length":
			if len(values) == 1 {
				if n, err := strconv.ParseInt(values[0], 10, 64); err == nil && n >= 0 {
					w.length = n
				}
			}
			continue
		case "Transfer-Encoding":
			// The server owns framing for fully buffered responses.
			continue
		case "Trailer":
			w.err = http.ErrNotSupported
			continue
		case "Content-Type", "Content-Encoding":
			w.sniff = false
		case "Date":
			w.dated = true
		case "Connection":
			if httpguts.HeaderValuesContainsToken(values, "close") {
				w.close = true
			}
			continue
		}
		for _, v := range values {
			// A newline must not start another field. net/http sends a space.
			v = strings.TrimSpace(newlines.Replace(v))
			if httpguts.ValidHeaderFieldValue(v) {
				w.add(k, v)
			}
		}
	}
}

var newlines = strings.NewReplacer("\n", " ", "\r", " ")

func (w *response) add(name, value string) {
	if w.dst != nil {
		w.dst.Header.Add(name, value)
	} else {
		w.out = appendField(w.out, name, value)
	}
}

func (w *response) Write(p []byte) (int, error) {
	if w.output == nil {
		return 0, http.ErrHandlerTimeout
	}
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.err != nil {
		return 0, w.err
	}
	if w.status == http.StatusNoContent || w.status == http.StatusNotModified {
		return 0, http.ErrBodyNotAllowed
	}
	if len(p) > w.server.config.MaxResponseBodySize-w.size {
		w.err = ErrResponseTooLarge
		return 0, w.err
	}
	if w.length >= 0 && int64(w.size+len(p)) > w.length {
		w.err = http.ErrContentLength
		return 0, w.err
	}
	if w.sealed > 0 {
		// The handler wrote again after a complete response. Reopen it.
		w.collect(w.out[w.sealed:])
		w.out, w.sealed, w.dated = w.out[:w.tail], 0, true
	}
	w.size += len(p)
	switch {
	case w.head:
		if w.sniff && len(p) > 0 {
			w.add("Content-Type", http.DetectContentType(p))
			w.sniff = false
		}
	case w.dst != nil:
		w.dst.AppendBody(p)
	default:
		w.collect(p)
	}
	return len(p), nil
}

// settle checks the finished response and returns its Content-Length, or a
// negative number when the response has none.
func (w *response) settle() int64 {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	bodyless := w.status == http.StatusNoContent || w.status == http.StatusNotModified
	// A short copy must not be reframed as a successful, complete response.
	if !w.head && w.length >= 0 && int64(w.size) != w.length && !bodyless {
		w.err = http.ErrContentLength
	}
	switch {
	case bodyless:
		return -1
	case !w.head:
		return int64(w.size)
	case w.length >= 0:
		return w.length
	case w.size > 0:
		return int64(w.size)
	}
	return -1
}

func (w *response) errorStatus() int {
	if errors.Is(w.err, http.ErrNotSupported) {
		return http.StatusNotImplemented
	}
	return http.StatusInternalServerError
}

// finish completes a response that fasthttp sends.
func (w *response) finish(fc *fasthttp.RequestCtx) {
	length := w.settle()
	if w.err != nil {
		fail(fc, w.errorStatus())
		return
	}
	if w.close {
		fc.SetConnectionClose()
	}
	if w.head {
		if length >= 0 && int64(int(length)) == length {
			w.dst.Header.SetContentLength(int(length))
		}
	} else if w.sniff && w.size > 0 {
		w.dst.Header.SetContentType(http.DetectContentType(w.dst.Body()))
	}
}

// complete finishes a response in the connection's pending output.
func (w *response) complete() {
	s := w.server
	// A later write can exceed the body limit before reopening a sealed
	// response. In that case discard it through the normal failure path.
	if w.sealed > 0 && w.err == nil {
		if s.closed.Load() {
			// Say so, or the client learns it from a failed request.
			body := append([]byte(nil), w.out[w.tail:]...)
			w.out = append(append(w.out[:w.tail], "Connection: close\r\n"...), body...)
			w.close = true
		}
		return
	}
	length := w.settle()
	if w.err != nil {
		w.fail(w.errorStatus())
		return
	}
	if !w.dated {
		w.out = append(w.out, s.dateLine()...)
	}
	if w.sniff && len(w.body) > 0 {
		w.out = appendField(w.out, "Content-Type", http.DetectContentType(w.body))
	}
	w.end(length, w.body)
	w.dropBody()
}

// fail replaces the whole response with a generic error and ends the connection.
func (w *response) fail(status int) {
	w.dropBody()
	w.close = true
	body := http.StatusText(status)
	w.begin()
	w.out = appendStatus(w.out[:w.mark], status)
	w.out = append(w.out, w.server.dateLine()...)
	w.out = appendField(w.out, "Content-Type", "text/plain; charset=utf-8")
	if w.head {
		w.end(int64(len(body)), nil)
	} else {
		w.end(int64(len(body)), []byte(body))
	}
}

func (w *response) end(length int64, body []byte) {
	if w.close = w.close || w.server.closed.Load(); w.close {
		w.out = append(w.out, "Connection: close\r\n"...)
	}
	if length >= 0 {
		w.out = append(w.out, "Content-Length: "...)
		w.out = strconv.AppendInt(w.out, length, 10)
		w.out = append(w.out, "\r\n"...)
	}
	w.out = append(w.out, "\r\n"...)
	w.out = append(w.out, body...)
}

func appendField(b []byte, name, value string) []byte {
	b = append(b, name...)
	b = append(b, ": "...)
	b = append(b, value...)
	return append(b, "\r\n"...)
}

var statusLines = func() (lines [600]string) {
	for code := 200; code < len(lines); code++ {
		lines[code] = "HTTP/1.1 " + strconv.Itoa(code) + " " + http.StatusText(code) + "\r\n"
	}
	return
}()

func appendStatus(b []byte, status int) []byte {
	if status < len(statusLines) {
		return append(b, statusLines[status]...)
	}
	b = append(b, "HTTP/1.1 "...)
	b = strconv.AppendInt(b, int64(status), 10)
	return append(b, " \r\n"...)
}

// dateLine returns the Date field, refreshed once a second while serving.
func (s *server) dateLine() string { return *s.date.Load() }

func (s *server) setDate(now time.Time) {
	line := "Date: " + now.UTC().Format(http.TimeFormat) + "\r\n"
	s.date.Store(&line)
}

func (s *server) keepDate() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case now := <-ticker.C:
			s.setDate(now)
		case <-s.base.Done():
			return
		}
	}
}
