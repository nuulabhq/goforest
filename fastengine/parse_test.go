package fastengine

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/valyala/fasthttp"
	"golang.org/x/net/http/httpguts"
)

var messages = []string{
	"GET / HTTP/1.1\r\nHost: a\r\n\r\n",
	"GET /a/b?x=%20&y=1 HTTP/1.1\r\nHost: Example.com:80\r\nAccept: */*\r\nAccept: text/html\r\nCookie: a=b; c=d\r\n\r\n",
	"POST /p HTTP/1.1\r\nhost:  a \r\nContent-Type: application/json\r\ncontent-length: 2\r\n\r\n{}",
	"PUT /p HTTP/1.1\r\nHost: a\r\nContent-Length: 0\r\nConnection: Keep-Alive\r\n\r\n",
	"DELETE /p HTTP/1.1\r\nHost: a\r\nX-Empty:\r\n\r\n",
	"HEAD / HTTP/1.1\r\nHost: [::1]:80\r\n\r\nGET / HTTP/1.1\r\n",
}

// Everything the parser accepts must mean the same to net/http and fasthttp.
func checkAgainstStandard(t *testing.T, b []byte) verdict {
	t.Helper()
	var r request
	found := r.parse(b, "")
	if found != ordinary || len(b) < r.end+r.length {
		return found
	}
	std, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(b)))
	if err != nil {
		t.Fatalf("net/http rejects %q: %v", b, err)
	}
	body, err := io.ReadAll(std.Body)
	if err != nil {
		t.Fatalf("net/http rejects the body of %q: %v", b, err)
	}
	host := string(b[r.host:r.hostEnd])
	if std.Method != r.method || std.RequestURI != string(b[r.target:r.targetEnd]) || std.Host != host || !httpguts.ValidHostHeader(host) ||
		std.ProtoMinor != 1 || std.Close || len(std.TransferEncoding) != 0 || std.Trailer != nil || string(body) != string(b[r.end:r.end+r.length]) {
		t.Fatalf("different reading of %q: %+v", b, std)
	}
	if path, _, _ := strings.Cut(std.RequestURI, "?"); std.URL.Path != path || std.URL.Host != "" || std.URL.Fragment != "" {
		t.Fatalf("different path in %q: %+v", b, std.URL)
	}
	// Reusing the read buffer or mutating the body must never change a
	// retained target, header or host. Exclude any pipelined next request.
	var owned forest.BufferedRequest
	wire := bytes.Clone(b[:r.end+r.length])
	r.copyRequest(&owned, wire)
	for i := range wire {
		wire[i] ^= 0xff
	}
	if !bytes.Equal(owned.Body, body) {
		t.Fatal("owned body differs from net/http")
	}
	for i := range owned.Body {
		owned.Body[i] ^= 0xff
	}
	if owned.Method != std.Method || owned.Target != std.RequestURI || owned.Host != std.Host || owned.Header != string(b[r.fields:r.end]) {
		t.Fatal("owned request differs from wire after buffer reuse")
	}
	var fast fasthttp.Request
	reader := bufio.NewReaderSize(bytes.NewReader(b), len(b)+1) // fasthttp needs the header block to fit
	if err := fast.Read(reader); err != nil {
		t.Fatalf("fasthttp rejects %q: %v", b, err)
	}
	rest, _ := io.ReadAll(reader)
	if string(fast.Header.Host()) != host || !bytes.Equal(fast.Body(), body) || !bytes.Equal(rest, b[r.end+r.length:]) {
		t.Fatalf("fasthttp reads %q as host %q, body %q, rest %q", b, fast.Header.Host(), fast.Body(), rest)
	}
	return found
}

func TestParse(t *testing.T) {
	for _, m := range messages {
		if got := checkAgainstStandard(t, []byte(m)); got != ordinary {
			t.Errorf("%q: verdict %d", m, got)
		}
		// Every cut of the head must ask for more, never decide wrongly.
		var r request
		r.parse([]byte(m), "")
		for n := range r.end {
			if got := new(request).parse([]byte(m[:n]), ""); got != incomplete {
				t.Errorf("%q: verdict %d", m[:n], got)
			}
		}
	}
	const get, post = "GET / HTTP/1.1\r\nHost: a\r\n", "POST / HTTP/1.1\r\nHost: a\r\n"
	for _, m := range []string{
		// Framing that intermediaries could read differently.
		post + "Content-Length: 1\r\nContent-Length: 1\r\n\r\n", post + "Content-Length: 1, 1\r\n\r\n", post + "Content-Length: +1\r\n\r\n",
		post + "Content-Length: 0x1\r\n\r\n", post + "Content-Length: -1\r\n\r\n", post + "Content-Length:\r\n\r\n", post + "Content-Length: 9999999999\r\n\r\n",
		post + "Content-Length : 1\r\n\r\n", post + "Transfer-Encoding: chunked\r\n\r\n", post + "transfer-encoding: identity\r\nContent-Length: 1\r\n\r\n",
		post + "Content-Length: 1\r\nTransfer-Encoding:\tchunked\r\n\r\n", post + "\r\n", get + "Content-Length: 1\r\n\r\n",
		// Line endings, folding and control bytes.
		"GET / HTTP/1.1\nHost: a\n\n", get[:len(get)-2] + "\n\r\n", get + "X: a\r\n b\r\n\r\n", get + "X: a\rb\r\n\r\n", get + "X: a\x00\r\n\r\n", get + "X: \x7f\r\n\r\n",
		get + "X: \xe9\r\n\r\n", get + ": a\r\n\r\n", get + "X\r\n\r\n", get + "X y: a\r\n\r\n", get + "X: a\n\r\n", get + "\rX", "GET /\n", "\r\nGET / HTTP/1.1\r\n",
		// Targets, versions and methods.
		"GET http://a/ HTTP/1.1\r\n", "GET //a HTTP/1.1\r\n", "GET * HTTP/1.1\r\n", "GET /a%2Fb HTTP/1.1\r\n", "GET /#a HTTP/1.1\r\n", "GET /\xe9 HTTP/1.1\r\n",
		"GET  / HTTP/1.1\r\n", "GET / HTTP/1.0\r\n", "GET / HTTP/1.1 \r\n", "GET / http/1.1\r\n", "get / HTTP/1.1\r\n", "TRACE / HTTP/1.1\r\n", "CONNECT a:1 HTTP/1.1\r\n",
		// Hosts and connection semantics.
		"GET / HTTP/1.1\r\n\r\n", get + "Host: a\r\n\r\n", "GET / HTTP/1.1\r\nHost:\r\n\r\n", "GET / HTTP/1.1\r\nHost: a b\r\n\r\n", "GET / HTTP/1.1\r\nHost: a/b\r\n\r\n",
		get + "Connection: close\r\n\r\n", get + "Connection: keep-alive, Upgrade\r\n\r\n", get + "Upgrade: h2c\r\n\r\n", get + "Expect: 100-continue\r\n\r\n", get + "Trailer: X\r\n\r\n",
		get + "Content-Type: a\r\nContent-Type: b\r\n\r\n",
	} {
		if got := new(request).parse([]byte(m), ""); got != unusual {
			t.Errorf("%q: verdict %d", m, got)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, m := range messages {
		f.Add([]byte(m))
	}
	f.Add([]byte("GET / HTTP/1.1\r\nHost: " + strings.Repeat("a", 5000) + "\r\n\r\n"))
	f.Fuzz(func(t *testing.T, b []byte) { checkAgainstStandard(t, b) })
}

func TestCanonicalAndPrintable(t *testing.T) {
	for _, name := range []string{"X-Request-Id", "Etag", "X--A", "X-1a", "A"} {
		if !canonical(name) || http.CanonicalHeaderKey(name) != name {
			t.Error(name)
		}
	}
	for _, name := range []string{"", "x", "X-ID", "X_Y", "X-a", "É"} {
		if canonical(name) {
			t.Error(name)
		}
	}
	for c := range 256 {
		for at := range 17 {
			b := bytes.Repeat([]byte{'~'}, 17)
			b[at] = byte(c)
			if want := c >= ' ' && c < 0x7f; printable(b) != want || printableString(string(b)) != want {
				t.Fatalf("byte %#x at %d", c, at)
			}
		}
	}
}
