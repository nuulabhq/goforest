package fastjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"math/rand/v2"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/quick"
	"time"
)

type base struct {
	ID        int64     `json:"id"`
	CreatedAt time.Time `json:"created_at"`
}

type level string

type upper string

func (u upper) MarshalText() ([]byte, error) { return []byte(strings.ToUpper(string(u))), nil }
func (u *upper) UnmarshalText(b []byte) error {
	if len(b) > 40 {
		return errors.New("too long")
	}
	*u = upper(strings.ToLower(string(b)))
	return nil
}

type pointerOnly struct{ N int }

func (p *pointerOnly) MarshalJSON() ([]byte, error) { return []byte(`"pointer"`), nil }

type tree struct {
	Name  string  `json:"name"`
	Left  *tree   `json:"left,omitempty"`
	Nodes []*tree `json:"nodes"`
}

type everything struct {
	base
	Text    string            `json:"text"`
	Level   level             `json:"level,omitempty"`
	Upper   upper             `json:"upper"`
	Bool    bool              `json:"bool,omitempty"`
	I       int               `json:"i"`
	I8      int8              `json:"i8,omitempty"`
	I16     int16             `json:"i16"`
	I32     int32             `json:"i32"`
	U       uint              `json:"u"`
	U8      uint8             `json:"u8"`
	U16     uint16            `json:"u16"`
	U32     uint32            `json:"u32,omitempty"`
	U64     uint64            `json:"u64"`
	F32     float32           `json:"f32"`
	F64     float64           `json:"f64,omitempty"`
	Bytes   []byte            `json:"bytes"`
	List    []string          `json:"list"`
	Ints    []int             `json:"ints,omitempty"`
	Fixed   [3]int16          `json:"fixed"`
	Ptr     *string           `json:"ptr"`
	When    *time.Time        `json:"when,omitempty"`
	Labels  map[string]string `json:"labels"`
	Counts  map[string]int    `json:"counts,omitempty"`
	Keys    map[int]bool      `json:"keys"`
	Nested  struct{ A, B int }
	Items   []base `json:"items"`
	Skip    string `json:"-"`
	private int
}

func sameEncoding(t *testing.T, v any) bool {
	t.Helper()
	want, err := json.Marshal(v)
	got, ok := Append([]byte("x"), v)
	if !ok {
		return false
	}
	if err != nil || string(got[1:]) != string(want) {
		t.Fatalf("encoded %T\n got %s\nwant %s (%v)", v, got[1:], want, err)
	}
	return true
}

func TestAppendMatchesStandard(t *testing.T) {
	loop := &tree{}
	loop.Left = loop
	str := "x"
	now := time.Date(2026, 12, 26, 1, 2, 3, 4500, time.FixedZone("x", -5*3600-1800))
	accelerated := []any{
		nil, "", "plain", true, 0, -7, 10, int64(math.MinInt64), 1.5, 1e21, 1e-7, 1e-10, 123456789.0, -0.0, float32(1e-7), float32(3.4e38),
		"quotes \" \\ / <b>&amp;</b> \b\f\n\r\t\x00\x1f\x7f", "é 日本 \u2028\u2029 \U0001F332", "\u00800123456789",
		[]string(nil), []string{}, []string{"a", ""}, []byte(nil), []byte{}, []byte("bytes"), [2]bool{true},
		map[string]any(nil), map[string]any{}, map[string]any{"b": 1, "a": []any{nil, "x", map[string]string{"<": ">"}}, "c": base{ID: 2}, "": 1.25},
		&str, (*string)(nil), &base{ID: 9, CreatedAt: now}, base{CreatedAt: now.UTC()}, &now, now,
		tree{Name: "root", Left: &tree{}, Nodes: []*tree{nil, {Name: "leaf"}}},
		everything{Text: "x", When: &now, Ptr: &str, Counts: map[string]int{"z": 1, "a": 2}, Keys: map[int]bool{3: true, 20: false}},
		struct{}{}, struct{ A, B any }{1, level("x")}, struct{ E error }{}, json.Number("12"), netip.MustParseAddr("::1"),
		map[level]int{"x": 1}, struct{ N *big.Int }{big.NewInt(12)}, uint8(3), level("a"),
	}
	for _, v := range accelerated {
		if !sameEncoding(t, v) {
			t.Errorf("%T %v did not use the fast encoder", v, v)
		}
	}
	for i := range 0x250 {
		sameEncoding(t, strings.Repeat("a", i%17)+string(rune(i))+"tail<")
	}
	// Two fields with one name cancel out in encoding/json.
	ambiguous := reflect.New(reflect.StructOf([]reflect.StructField{
		{Name: "A", Type: reflect.TypeFor[int](), Tag: `json:"x"`},
		{Name: "B", Type: reflect.TypeFor[int](), Tag: `json:"x"`},
	})).Interface()
	fallback := []any{
		loop, math.NaN(), math.Inf(1), "bad \xff", map[string]any{"\xff": 1}, func() {}, make(chan int), pointerOnly{}, &pointerOnly{},
		[]pointerOnly{{}}, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), struct {
			A int `json:"a,string"`
		}{}, struct {
			A int `json:"a,omitzero"`
		}{}, ambiguous, json.Number("nope"),
	}
	for _, v := range fallback {
		if got, ok := Append(nil, v); ok {
			want, err := json.Marshal(v)
			if err != nil || string(got) != string(want) {
				t.Errorf("%T: accepted %s, want %s (%v)", v, got, want, err)
			}
		}
	}
}

func TestPooledValuesAreCleared(t *testing.T) {
	type secret struct{ Token string }
	Append(nil, secret{"private"})
	x := encoderFor(reflect.TypeFor[secret]())
	for range 10 {
		if v := x.pool.Get().(*reflect.Value); !v.Elem().IsZero() {
			t.Fatal("pool retained a response value")
		}
	}
}

func TestRandomValues(t *testing.T) {
	r := func(s string) string { return strings.ToValidUTF8(s, "?") }
	check := func(e struct {
		Text, Level string
		N           []int64
		F           []float64
		F32         []float32
		U           []uint32
		B           []byte
		M           map[string]string
		P           **int
		S           []struct {
			A string `json:"a,omitempty"`
			B *bool
		}
	}) bool {
		e.Text, e.Level = r(e.Text), r(e.Level)
		for k, v := range e.M {
			delete(e.M, k)
			e.M[r(k)] = r(v)
		}
		for i := range e.S {
			e.S[i].A = r(e.S[i].A)
		}
		if !sameEncoding(t, e) {
			t.Fatal("not accelerated")
		}
		data, _ := json.Marshal(e)
		sameDecoding(t, data, &e)
		return true
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 800}); err != nil {
		t.Fatal(err)
	}
}

// sameDecoding compares a new value of dst's type and reports whether the
// fast decoder handled the document.
func sameDecoding(t testing.TB, data []byte, dst any) bool {
	t.Helper()
	typ := reflect.TypeOf(dst).Elem()
	fast, std := reflect.New(typ), reflect.New(typ)
	input := bytes.Clone(data)
	ok := Decode(input, fast.Interface())
	if !bytes.Equal(input, data) {
		t.Fatal("decoder changed its input")
	}
	clear(input) // decoded values must not alias the request
	if !ok {
		if !fast.Elem().IsZero() {
			t.Fatalf("%s left partial data for %q", typ, data)
		}
		return false
	}
	if err := json.Unmarshal(data, std.Interface()); err != nil {
		t.Fatalf("%s accepted %q, encoding/json says %v", typ, data, err)
	}
	if !reflect.DeepEqual(fast.Interface(), std.Interface()) {
		t.Fatalf("%s from %q\n got %+v\nwant %+v", typ, data, fast.Elem(), std.Elem())
	}
	return true
}

func TestDecodeMatchesStandard(t *testing.T) {
	for _, doc := range []string{
		`{"id":7,"created_at":"2026-12-26T01:02:03Z","text":"a\"b\n","level":"x","upper":"ABC","i":-5,"f32":1.5,"f64":1e3,"list":["a","b","c","d","e"],"ints":[],"ptr":"p","when":null,"labels":{"a":"b","n":null},"counts":{"a":1},"keys":{"1":true},"Nested":{"A":1,"B":2},"items":[{"id":1},null,{"id":3}],"bytes":"YWJj"}`,
		" \n{ \"text\" : \"x\" , \"unknown\" : [1, {\"a\":[true,false,null]}, \"\\n\"] , \"i\":0 }\t",
		`{}`, `null`, `{"list":null,"labels":{},"u8":255,"text":"日本"}`,
	} {
		if !sameDecoding(t, []byte(doc), new(everything)) {
			t.Errorf("did not use the fast decoder for %s", doc)
		}
	}
	for _, doc := range []string{`[1,"a",null,{"b":[]},-2.5e3,true]`, `"\u00e9"`, `12345678901234567890`, `0`, `-0`} {
		if !sameDecoding(t, []byte(doc), new(any)) {
			t.Errorf("did not use the fast decoder for %s", doc)
		}
	}
	// The standard decoder owns every ambiguous or invalid document.
	for _, doc := range []string{
		``, ` `, `{`, `{"i":1.0}`, `{"i":"1"}`, `{"u8":256}`, `{"u8":-1}`, `{"TEXT":"x"}`, `{"Te_xt":"x"}`, `{"i":1,"i":2}`, `{"i":01}`,
		`{"i":1,}`, `[1,]`, `{"text":"` + "\xff" + `"}`, `{"text":"` + "\n" + `"}`, `{"text":"\x"}`, `{"text":"\`, `{"i":1}{}`, `{"i":1} x`,
		`{"unknown":"\q"}`, `{"unknown":tru}`, `{"when":"never"}`, `{"created_at":12}`, `{"f32":1e50}`, `{"labels":{"a":1}}`,
		strings.Repeat("[", 5000), `{"nodes":` + strings.Repeat("[", 100) + strings.Repeat("]", 100) + `}`,
	} {
		for _, dst := range []any{new(everything), new(any), new(tree), new(map[string]any), new([]int)} {
			sameDecoding(t, []byte(doc), dst)
		}
	}
	filled := base{ID: 4}
	if Decode([]byte(`{}`), &filled) || filled.ID != 4 {
		t.Error("replaced encoding/json's merge into an existing value")
	}
	for _, dst := range []any{nil, everything{}, (*int)(nil), new(func()), new(json.Number)} {
		Decode([]byte(`1`), dst)
	}
}

func FuzzDecode(f *testing.F) {
	for _, s := range []string{`{"id":1,"text":"a\u00e9","list":["x"],"items":[{"id":3}]}`, `{"a":[1,2.5e-3,{"b":null}]}`, `{"name":"x","left":{"nodes":[]}}`, `"\ud83c\udf32"`, `{"I":3,"i-8":2}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, dst := range []any{new(everything), new(any), new(tree), new(map[string]string), new([]float32)} {
			sameDecoding(t, data, dst)
		}
		var v any
		if json.Unmarshal(data, &v) == nil {
			want, err := json.Marshal(v)
			if got, ok := Append(nil, v); ok && (err != nil || string(got) != string(want)) {
				t.Fatalf("got %s want %s", got, want)
			}
		}
		s := string(data)
		want, _ := json.Marshal(s)
		if got, ok := Append(nil, s); ok && string(got) != string(want) {
			t.Fatalf("got %s want %s", got, want)
		}
	})
}

type line struct {
	SKU      string  `json:"sku"`
	Name     string  `json:"name"`
	Quantity int     `json:"quantity"`
	Price    float64 `json:"price"`
	InStock  bool    `json:"in_stock"`
}

func catalog(n int) []line {
	list := make([]line, n)
	for i := range list {
		list[i] = line{"sku-1042", "Western red cedar board, 2x4", i, 19.95 + float64(i), true}
	}
	return list
}

func BenchmarkJSON(b *testing.B) {
	list := catalog(100)
	data, _ := json.Marshal(list)
	small := struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}{"42", "ready"}
	b.Run("list/std", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			json.Marshal(list)
		}
	})
	buf := make([]byte, 0, 1<<16)
	b.Run("list/fast", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			Append(buf, list)
		}
	})
	b.Run("small/std", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			json.Marshal(small)
		}
	})
	b.Run("small/fast", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			Append(buf, small)
		}
	})
	b.Run("decode/std", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var v []line
			json.Unmarshal(data, &v)
		}
	})
	b.Run("decode/fast", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var v []line
			if !Decode(data, &v) {
				b.Fatal()
			}
		}
	})
}

func TestNumbersMatchStandard(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	check := func(f float64) {
		t.Helper()
		want, err := json.Marshal(f)
		if err != nil {
			return
		}
		got, ok := Append(nil, f)
		if !ok || string(got) != string(want) {
			t.Fatalf("encoded %b as %s (%t), want %s", f, got, ok, want)
		}
		var a, b float64
		if err := json.Unmarshal(want, &a); err != nil {
			t.Fatal(err)
		}
		if !Decode(want, &b) || math.Float64bits(a) != math.Float64bits(b) {
			t.Fatalf("decoded %s as %b, want %b", want, b, a)
		}
	}
	for _, f := range []float64{0, math.Copysign(0, -1), 0.1, 0.0001, 0.00001, 1e-7, 1e11, 99999999999.9999, 100000000000.0001,
		0.30000000000000004, 9007199254740993, 5e-324, math.MaxFloat64, 1e21, 123456789.12345} {
		check(f)
		check(-f)
		check(math.Nextafter(f, 1e300))
	}
	for range 200_000 {
		check(math.Float64frombits(rng.Uint64()))
		n := float64(rng.Int64N(1e15)) / math.Pow10(rng.IntN(9))
		check(n)
		check(math.Nextafter(n, 0))
	}
	for range 200_000 {
		doc := strconv.FormatInt(rng.Int64N(1e16)-5e15, 10) + "." + strconv.Itoa(rng.IntN(1e6))
		var a, b float64
		if json.Unmarshal([]byte(doc), &a) != nil || !Decode([]byte(doc), &b) || math.Float64bits(a) != math.Float64bits(b) {
			t.Fatalf("decoded %s as %v, want %v", doc, b, a)
		}
	}
}
