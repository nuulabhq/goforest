package forest

import (
	"context"
	"net/http"
	"reflect"
	"testing"
)

func TestBufferedRequestHeaderSizing(t *testing.T) {
	for _, tt := range []struct {
		name, block string
		want        http.Header
	}{
		{"empty", "", http.Header{}},
		{"host only", "Host: api.local\r\n\r\n", http.Header{}},
		{"leading host", "hOsT: api.local\r\nX-A: a\r\nX-B: b\r\n\r\n", http.Header{"X-A": {"a"}, "X-B": {"b"}}},
		{"late host", "X-A: a\r\nHost: api.local\r\nX-B: b", http.Header{"X-A": {"a"}, "X-B": {"b"}}},
		{"repeated", "Host: api.local\r\nX-A: a\r\nx-a: b\r\nX-B: c\r\n", http.Header{"X-A": {"a", "b"}, "X-B": {"c"}}},
		{"no host line", "X-A: a\r\nX-B: b", http.Header{"X-A": {"a"}, "X-B": {"b"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := BufferedRequest{Target: "/", Method: "GET", Host: "api.local", Header: tt.block, Context: context.Background()}
			r := b.httpRequest(false)
			if r.Host != b.Host || !reflect.DeepEqual(r.Header, tt.want) {
				t.Fatalf("got host %q headers %v, want %q %v", r.Host, r.Header, b.Host, tt.want)
			}
			r.Header.Add("X-A", "changed")
			if got, want := r.Header.Get("X-B"), tt.want.Get("X-B"); got != want {
				t.Fatalf("adding X-A changed X-B from %q to %q", want, got)
			}
		})
	}
}
