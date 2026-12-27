package forest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestLookupQuery(t *testing.T) {
	check := func(raw string) {
		t.Helper()
		all, _ := url.ParseQuery(raw)
		for _, name := range []string{"a", "b", "", "a b", "é", "a;b"} {
			got, ok := lookupQuery(raw, name)
			if got != all.Get(name) || ok != all.Has(name) {
				t.Fatalf("%q in %q: %q %t, want %q %t", name, raw, got, ok, all.Get(name), all.Has(name))
			}
		}
	}
	rng := rand.New(rand.NewPCG(3, 4))
	parts := []string{"a", "b", "=", "&", ";", "%", "+", "%20", "%C3%A9", "%zz", "é", "1", "a=1", "&a="}
	for range 100_000 {
		var raw strings.Builder
		for range rng.IntN(9) {
			raw.WriteString(parts[rng.IntN(len(parts))])
		}
		check(raw.String())
	}
}

type brokenBody struct{ io.Reader }

func (b brokenBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		err = errors.New("connection lost")
	}
	return n, err
}

func TestBindJSONMatchesStandard(t *testing.T) {
	type item struct {
		Name  string         `json:"name"`
		Price float64        `json:"price"`
		Tags  []string       `json:"tags"`
		Extra map[string]any `json:"extra"`
		Next  *item          `json:"next"`
	}
	bodies := []string{
		"", " ", "null", "{}", "{} {}", "{}x", "x", "{", `{"name":1}`, `{"name":"a","price":"x"}`, `{"NAME":"a"}`, `{"name":"a","name":"b"}`, "[]", `{"tags":[null,"a"],"extra":{"a":1}}`,
		`{"next":{"next":{"name":"é 🌲"}}}`, "{\"name\":\"\xff\"}", `{"price":1e999}`, `{"name":"` + strings.Repeat("a", 70_000) + `"}`, `{"name":"` + strings.Repeat("a", 5_000) + `"} tail`,
	}
	for _, body := range bodies {
		for _, length := range []int64{int64(len(body)), -1, 1, 1 << 20} {
			for _, broken := range []bool{false, true} {
				open := func() io.Reader {
					if broken {
						return brokenBody{strings.NewReader(body)}
					}
					return strings.NewReader(body)
				}
				for _, preset := range []item{{}, {Name: "kept", Tags: []string{"x"}}} {
					want, got := preset, preset
					wantErr := json.NewDecoder(open()).Decode(&want)
					r := httptest.NewRequest(http.MethodPost, "/", open())
					r.ContentLength = length
					gotErr := NewCtx(httptest.NewRecorder(), r).decodeBody(&got)
					if !reflect.DeepEqual(got, want) || (gotErr == nil) != (wantErr == nil) || gotErr != nil && gotErr.Error() != wantErr.Error() {
						t.Errorf("%.60q length %d broken %t: %+v, %v; want %+v, %v", body, length, broken, got, gotErr, want, wantErr)
					}
				}
			}
		}
		// The engine's own body takes another route to the same result.
		var want, got item
		wantErr := json.NewDecoder(bytes.NewReader([]byte(body))).Decode(&want)
		c := &Ctx{direct: &BufferedRequest{Method: "POST", Target: "/", Host: "a", Body: []byte(body), Context: t.Context()}}
		gotErr := c.decodeBody(&got)
		if !reflect.DeepEqual(got, want) || (gotErr == nil) != (wantErr == nil) || gotErr != nil && gotErr.Error() != wantErr.Error() {
			t.Errorf("buffered %.60q: %+v, %v; want %+v, %v", body, got, gotErr, want, wantErr)
		}
	}
}

// A buffered request must preserve RawPath too. Reverse proxies and URL
// signers can use EscapedPath or RequestURI rather than the decoded Path.
func TestBufferedRequestPreservesPathSpelling(t *testing.T) {
	for ch := byte('!'); ch <= '~'; ch++ {
		if ch == '#' || ch == '%' || ch == '?' {
			continue // Not part of a simple, unescaped path.
		}
		raw := "/items/a" + string(ch) + "b?view=all"
		want, err := url.ParseRequestURI(raw)
		if err != nil {
			t.Fatal(err)
		}
		b := BufferedRequest{Method: http.MethodGet, Target: raw, Host: "localhost", Context: t.Context()}
		got := b.httpRequest(false).URL
		if got.RawPath != want.RawPath || got.RequestURI() != want.RequestURI() {
			t.Errorf("%q: got RawPath %q and target %q, want %q and %q", raw, got.RawPath, got.RequestURI(), want.RawPath, want.RequestURI())
		}
	}
}
