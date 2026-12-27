package fastjson

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestScalarResponseEncoding(t *testing.T) {
	type status string
	type count int
	type record struct {
		Status status  `json:"status"`
		Count  count   `json:"count"`
		ID     int64   `json:"id"`
		Rate   float64 `json:"rate"`
		Done   bool    `json:"done"`
	}
	v := record{"<ok>\n🍃", -9, math.MinInt64, 1.234e-11, true}
	type embedded struct{ Label string }
	for _, response := range []any{
		v, &v, []record{v}, map[string]any{"result": v},
		struct{ embedded }{embedded{"name"}},
		struct {
			ID int `json:"id,omitempty"`
		}{},
		struct{ ID upper }{"mixed case"},
		struct {
			secret string
			Name   string
		}{"hidden", "public"},
	} {
		if !sameEncoding(t, response) {
			t.Fatalf("unexpected fallback for %T", response)
		}
	}
	v.Rate = math.NaN()
	if _, ok := Append(nil, v); ok {
		t.Error("accepted a non-finite float")
	}
}

func TestMapMemberOrder(t *testing.T) {
	m := make(map[string]any)
	labels := make(map[string]string)
	for i := range 2*smallMapSize + 2 {
		key := string(rune('z'-i)) + "<"
		labels[key] = "escaped &" + key
		m[key] = []any{i, true, labels[key], nil}
		if !sameEncoding(t, labels) || !sameEncoding(t, m) {
			t.Fatalf("unexpected map fallback at %d keys", len(m))
		}
	}
	m = map[string]any{}
	m["self"] = m
	if _, ok := Append(nil, m); ok {
		t.Fatal("accepted cyclic map")
	}
}

func TestShortRecordDecoding(t *testing.T) {
	type record struct {
		Label string `json:"label"`
		N     int    `json:"n"`
		ID    int64  `json:"id"`
	}
	for n := 0; n < 18; n++ {
		for _, suffix := range []string{"", "\\", "a\"b", "©", "🌲", "\t\n", "\x00", "\u2028"} {
			value := record{strings.Repeat("a", n) + suffix, -125, -9223372036854775808}
			doc, err := json.Marshal(value)
			if err != nil || !sameDecoding(t, doc, new(record)) {
				t.Fatalf("did not decode %q (%v)", doc, err)
			}
		}
	}
	for _, doc := range []string{
		`{"n":-0}`, `{"id":-999999999999999999}`, `{"label" : "1", "n" : -1}`,
		`{"n":0,"label":"short","id":-18}`, `{"name":"value","n":14}`,
	} {
		if !sameDecoding(t, []byte(doc), new(record)) {
			t.Errorf("unexpected fallback for %s", doc)
		}
	}
	for _, doc := range []string{
		`{"n":-}`, `{"n":--1}`, `{"n":-01}`, `{"n":-1e0}`, `{"n":-1.0}`,
		`{"id":-9223372036854775809}`, `{"label":"copied","n":-`,
		`{"label":"one","label":"two"}`, `{"label":`, `{"label" `, `{"n"`,
	} {
		if sameDecoding(t, []byte(doc), new(record)) {
			t.Errorf("expected fallback for %s", doc)
		}
	}
}

func BenchmarkShortResponse(b *testing.B) {
	type note struct {
		Message string `json:"message"`
	}
	type update struct {
		Title string `json:"title"`
		Count int    `json:"count"`
		Total int64  `json:"total"`
	}
	buf := make([]byte, 0, 128)
	b.Run("Notice", func(b *testing.B) {
		b.ReportAllocs()
		v := note{"Document saved"}
		for b.Loop() {
			if _, ok := Append(buf, v); !ok {
				b.Fatal()
			}
		}
	})
	b.Run("Update", func(b *testing.B) {
		b.ReportAllocs()
		v := update{"Violet", 10, 72}
		for b.Loop() {
			if _, ok := Append(buf, v); !ok {
				b.Fatal()
			}
		}
	})
	b.Run("Map", func(b *testing.B) {
		b.ReportAllocs()
		v := map[string]any{"title": "Violet", "count": 10, "total": 72, "active": true}
		for b.Loop() {
			if _, ok := Append(buf, v); !ok {
				b.Fatal()
			}
		}
	})
	b.Run("Rejected", func(b *testing.B) {
		b.ReportAllocs()
		body := []byte(`{"title":"Branch","count":-2,"total":0}`)
		for b.Loop() {
			var v update
			if !Decode(body, &v) || v.Count >= 0 {
				b.Fatal()
			}
			if _, ok := Append(buf, note{"Count must be positive"}); !ok {
				b.Fatal()
			}
		}
	})
}

func TestIgnoredObjectKeysStillRequireValidEscapes(t *testing.T) {
	var dst struct{ Name string }
	if Decode([]byte(`{"ignored":{"\q":1},"Name":"ok"}`), &dst) {
		t.Fatal("accepted invalid escape in ignored object key")
	}
}
