package fastengine

import (
	"bytes"
	"encoding/binary"
	"net/http"
	"strings"

	"golang.org/x/net/http/httpguts"
)

// request locates the parts of one HTTP/1.1 message in a read buffer.
type request struct {
	method        string
	target        int // start of the request target
	targetEnd     int
	fields, end   int // header lines, then the start of the body
	host, hostEnd int
	length        int // Content-Length
}

type verdict uint8

const (
	unusual    verdict = iota // leave the message to fasthttp
	incomplete                // more bytes are needed to decide
	ordinary
)

// parse accepts a strict subset of HTTP/1.1. Every message it calls ordinary
// has exactly one reading: known method, origin-form target without escapes in
// the path, one Host, CRLF line endings, printable ASCII values and a body
// framed by one Content-Length. Anything else, valid or not, is unusual, so
// fasthttp alone decides how to treat ambiguous or malformed input.
func (r *request) parse(b []byte, trustedHost string) verdict {
	i := 0
	switch {
	case len(b) < 8:
		if bytes.IndexByte(b, '\n') >= 0 {
			return unusual
		}
		return incomplete
	case string(b[:4]) == "GET ":
		r.method, i = http.MethodGet, 4
	case string(b[:5]) == "POST ":
		r.method, i = http.MethodPost, 5
	case string(b[:4]) == "PUT ":
		r.method, i = http.MethodPut, 4
	case string(b[:6]) == "PATCH ":
		r.method, i = http.MethodPatch, 6
	case string(b[:7]) == "DELETE ":
		r.method, i = http.MethodDelete, 7
	case string(b[:5]) == "HEAD ":
		r.method, i = http.MethodHead, 5
	case string(b[:8]) == "OPTIONS ":
		r.method, i = http.MethodOptions, 8
	default:
		return unusual
	}
	r.target = i
	for query := false; ; i++ {
		if i == len(b) {
			return incomplete
		}
		c := b[i]
		if c == ' ' {
			break
		}
		if c < ' ' || c >= 0x7f || c == '#' || c == '%' && !query {
			return unusual
		}
		query = query || c == '?'
	}
	r.targetEnd = i
	const version = " HTTP/1.1\r\n"
	t, v := b[r.target:i], b[i:min(len(b), i+len(version))]
	if len(t) == 0 || t[0] != '/' || len(t) > 1 && t[1] == '/' || string(v) != version[:len(v)] {
		return unusual
	}
	if len(v) < len(version) {
		return incomplete
	}
	i += len(version)
	r.fields, r.host, r.length = i, 0, -1
	seenType := false
	for {
		if i < len(b) && b[i] == '\r' {
			if i+1 == len(b) {
				return incomplete
			}
			if b[i+1] != '\n' {
				return unusual
			}
			break
		}
		name := i
		for i < len(b) && tokenByte[b[i]] {
			i++
		}
		if i == len(b) {
			return incomplete
		}
		if i == name || b[i] != ':' {
			return unusual
		}
		field := b[name:i]
		i++
		eol := bytes.IndexByte(b[i:], '\n')
		if eol < 0 {
			return incomplete
		}
		if eol == 0 || b[i+eol-1] != '\r' || !printable(b[i:i+eol-1]) {
			return unusual
		}
		start, value := i, b[i:i+eol-1]
		i += eol + 1
		switch len(field) {
		case 4:
			if !fold(field, "host") {
				continue
			}
			value = bytes.Trim(value, " ")
			if r.host != 0 || len(value) == 0 ||
				string(value) != trustedHost && !httpguts.ValidHostHeader(string(value)) {
				return unusual
			}
			for b[start] == ' ' {
				start++
			}
			r.host, r.hostEnd = start, start+len(value)
		case 6:
			if fold(field, "expect") {
				return unusual
			}
		case 7:
			if fold(field, "upgrade") || fold(field, "trailer") {
				return unusual
			}
		case 10:
			if fold(field, "connection") && !fold(bytes.Trim(value, " "), "keep-alive") {
				return unusual
			}
		case 12:
			if fold(field, "content-type") {
				if seenType {
					return unusual
				}
				seenType = true
			}
		case 14:
			if !fold(field, "content-length") {
				continue
			}
			value = bytes.Trim(value, " ")
			if r.length >= 0 || len(value) == 0 || len(value) > 9 {
				return unusual
			}
			r.length = 0
			for _, c := range value {
				if c < '0' || c > '9' {
					return unusual
				}
				r.length = r.length*10 + int(c-'0')
			}
		case 17:
			if fold(field, "transfer-encoding") {
				return unusual
			}
		}
	}
	r.end = i + 2
	if r.host == 0 {
		return unusual
	}
	switch r.method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
		if r.length < 0 {
			return unusual
		}
	default:
		if r.length > 0 {
			return unusual
		}
		r.length = 0
	}
	return ordinary
}

// fold reports whether b equals name in any ASCII case. name is lower case and
// b holds token bytes, so setting bit five cannot make two of them collide.
func fold(b []byte, name string) bool {
	if len(b) != len(name) {
		return false
	}
	for i, c := range b {
		if c|0x20 != name[i] {
			return false
		}
	}
	return true
}

// printable reports whether b has only bytes from space through tilde.
func printable(b []byte) bool {
	const ones, high = 0x0101010101010101, 0x8080808080808080
	for ; len(b) >= 8; b = b[8:] {
		x := binary.LittleEndian.Uint64(b)
		// With no high bits set, subtracting 0x20 borrows only below a space
		// and adding one carries only from 0x7f.
		if (x|(x-0x20*ones)|(x+ones))&high != 0 {
			return false
		}
	}
	for _, c := range b {
		if c < ' ' || c >= 0x7f {
			return false
		}
	}
	return true
}

var tokenByte = func() (t [256]bool) {
	for c := range t {
		t[c] = c < 0x80 && (c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z' ||
			strings.IndexByte("!#$%&'*+-.^_`|~", byte(c)) >= 0)
	}
	return
}()
