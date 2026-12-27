// Package fastjson encodes and decodes common Go values with codecs cached by
// type. It is an accelerator for encoding/json, not a replacement. Whenever a
// type, value or document falls outside the subset it handles exactly like
// encoding/json, it reports false and the caller uses the standard library.
package fastjson

import (
	"encoding"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
	"unsafe"
)

// Documents nested deeper than this use encoding/json, which also diagnoses
// pointer cycles.
const maxDepth = 64

var (
	timeType   = reflect.TypeFor[time.Time]()
	numberType = reflect.TypeFor[json.Number]()
	anyType    = reflect.TypeFor[any]()
	stringType = reflect.TypeFor[string]()

	marshaler       = reflect.TypeFor[json.Marshaler]()
	unmarshaler     = reflect.TypeFor[json.Unmarshaler]()
	textMarshaler   = reflect.TypeFor[encoding.TextMarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// customJSON reports whether t's method set takes part in JSON conversion,
// including the encoding/json/v2 interfaces honored by newer Go releases.
func customJSON(t reflect.Type) bool {
	// Most request and response types have no methods. None of the custom
	// codecs below can apply to such a type.
	if t.NumMethod() == 0 {
		return false
	}
	if t == numberType || t.Implements(marshaler) || t.Implements(unmarshaler) ||
		t.Implements(textMarshaler) || t.Implements(textUnmarshaler) {
		return true
	}
	// Constant names let the linker keep discarding unrelated methods.
	if _, ok := t.MethodByName("MarshalJSONTo"); ok {
		return true
	}
	_, ok := t.MethodByName("UnmarshalJSONFrom")
	return ok
}

type structField struct {
	name      string
	typ       reflect.Type
	offset    uintptr
	omitEmpty bool
}

// structFields lists the JSON fields of t in encoding order. It declines
// names or options whose precedence and formatting need the full rules.
func structFields(t reflect.Type) ([]structField, bool) {
	fields, ok := appendFields(nil, t, 0, 0)
	if !ok {
		return nil, false
	}
	seen := make(map[string]bool, len(fields))
	for _, f := range fields {
		if seen[f.name] {
			return nil, false
		}
		seen[f.name] = true
	}
	return fields, true
}

func appendFields(fields []structField, t reflect.Type, base uintptr, depth int) ([]structField, bool) {
	if depth > 8 {
		return nil, false
	}
	for i := range t.NumField() {
		sf := t.Field(i)
		tag := sf.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if sf.Anonymous {
			if name == "" && opts == "" && sf.Type.Kind() == reflect.Struct && !customJSON(reflect.PointerTo(sf.Type)) {
				var ok bool
				if fields, ok = appendFields(fields, sf.Type, base+sf.Offset, depth+1); !ok {
					return nil, false
				}
				continue
			}
			return nil, false
		}
		if !sf.IsExported() {
			continue
		}
		f := structField{name: sf.Name, typ: sf.Type, offset: base + sf.Offset}
		if name != "" {
			if !plainName(name) {
				return nil, false
			}
			f.name = name
		} else if !plainName(f.name) {
			return nil, false
		}
		switch opts {
		case "":
		case "omitempty":
			f.omitEmpty = true
		default:
			return nil, false
		}
		fields = append(fields, f)
	}
	return fields, true
}

// plainName accepts names that need no escaping or Unicode case folding.
func plainName(s string) bool {
	for _, c := range s {
		if c >= utf8.RuneSelf || !unicode.IsLetter(c) && !unicode.IsDigit(c) && c != '_' && c != '-' && c != '.' {
			return false
		}
	}
	return s != ""
}

// A box caches the codec and, when needed, addressable storage for values
// passed through an interface. Small scalar records bypass the pool.
type box struct {
	pool    sync.Pool
	enc     encodeFunc
	scalars []encodeField
}

type encodeFunc func(b []byte, p unsafe.Pointer, depth int) ([]byte, bool)

var encoders sync.Map // reflect.Type -> *box; a nil enc means unsupported

func encoderFor(t reflect.Type) *box {
	if v, ok := encoders.Load(t); ok {
		return v.(*box)
	}
	c := &encodeCompiler{seen: map[reflect.Type]*encodeFunc{}, root: t}
	x := &box{}
	if enc, ok := c.compile(t); ok {
		x.enc = enc
		x.scalars = c.scalars
	}
	x.pool.New = func() any { v := reflect.New(t); return &v }
	v, _ := encoders.LoadOrStore(t, x)
	return v.(*box)
}

// Append appends v exactly as [json.Marshal] encodes it. If ok is false, b may
// hold a partial value past its original length and must be truncated.
func Append(b []byte, v any) (_ []byte, ok bool) {
	return appendAny(b, v, 0)
}

func appendAny(b []byte, v any, depth int) ([]byte, bool) {
	if depth > maxDepth {
		return b, false
	}
	switch v := v.(type) {
	case nil:
		return append(b, "null"...), true
	case string:
		return appendString(b, v)
	case bool:
		return appendBool(b, v), true
	case int:
		return appendInt(b, int64(v)), true
	case int64:
		return appendInt(b, v), true
	case float64:
		return appendFloat(b, v, 64)
	case map[string]any:
		return appendMap(b, v, depth)
	case map[string]string:
		return appendMap(b, v, depth)
	case []any:
		if v == nil {
			return append(b, "null"...), true
		}
		b = append(b, '[')
		for i, e := range v {
			if i > 0 {
				b = append(b, ',')
			}
			var ok bool
			if b, ok = appendAny(b, e, depth+1); !ok {
				return b, false
			}
		}
		return append(b, ']'), true
	}
	rv := reflect.ValueOf(v)
	t := rv.Type()
	if t.Kind() == reflect.Pointer && !customJSON(t) {
		x := encoderFor(t.Elem())
		if x.enc == nil {
			return b, false
		}
		if rv.IsNil() {
			return append(b, "null"...), true
		}
		return x.enc(b, rv.UnsafePointer(), depth+1)
	}
	x := encoderFor(t)
	if x.enc == nil {
		return b, false
	}
	if x.scalars != nil {
		return appendScalars(b, rv, x.scalars)
	}
	tmp := x.pool.Get().(*reflect.Value)
	elem := tmp.Elem()
	elem.Set(rv)
	b, ok := x.enc(b, tmp.UnsafePointer(), depth)
	elem.SetZero() // never retain response data in the pool
	x.pool.Put(tmp)
	return b, ok
}

const smallMapSize = 8

func appendMap[V any](b []byte, m map[string]V, depth int) ([]byte, bool) {
	if m == nil {
		return append(b, "null"...), true
	}
	if len(m) == 0 {
		return append(b, "{}"...), true
	}
	if len(m) <= smallMapSize {
		return appendSmallMap(b, m, depth)
	}
	return appendLargeMap(b, m, depth)
}

func appendLargeMap[V any](b []byte, m map[string]V, depth int) ([]byte, bool) {
	var buf [16]string
	keys := buf[:0]
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for i, k := range keys {
		var ok bool
		if b, ok = appendMember(b, i, k, m[k], depth); !ok {
			return b, false
		}
	}
	return append(b, '}'), true
}

// For a small object, insertion-sort key/value pairs as they arrive to
// preserve JSON key order without looking up every value a second time.
func appendSmallMap[V any](b []byte, m map[string]V, depth int) ([]byte, bool) {
	var pairs [smallMapSize]struct {
		k string
		v V
	}
	n := 0
	for k, v := range m {
		i := n
		for i > 0 && k < pairs[i-1].k {
			pairs[i] = pairs[i-1]
			i--
		}
		pairs[i].k = k
		pairs[i].v = v
		n++
	}
	for i := range n {
		var ok bool
		if b, ok = appendMember(b, i, pairs[i].k, pairs[i].v, depth); !ok {
			return b, false
		}
	}
	return append(b, '}'), true
}

func appendMember[V any](b []byte, i int, k string, v V, depth int) ([]byte, bool) {
	if i == 0 {
		b = append(b, '{')
	} else {
		b = append(b, ',')
	}
	var ok bool
	if b, ok = appendString(b, k); !ok {
		return b, false
	}
	b = append(b, ':')
	if s, ok := any(v).(string); ok {
		return appendString(b, s)
	}
	return appendAny(b, v, depth+1)
}
