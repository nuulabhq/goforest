package fastjson

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"reflect"
	"strconv"
	"time"
	"unicode/utf8"
	"unsafe"
)

type encodeCompiler struct {
	seen    map[reflect.Type]*encodeFunc
	root    reflect.Type
	scalars []encodeField
}

func (c *encodeCompiler) compile(t reflect.Type) (encodeFunc, bool) {
	if f, ok := c.seen[t]; ok {
		if *f != nil {
			return *f, true
		}
		// A recursive type resolves its codec after compilation finishes.
		return func(b []byte, p unsafe.Pointer, depth int) ([]byte, bool) { return (*f)(b, p, depth) }, true
	}
	slot := new(encodeFunc)
	c.seen[t] = slot
	f, ok := c.build(t)
	*slot = f
	return f, ok
}

func (c *encodeCompiler) build(t reflect.Type) (encodeFunc, bool) {
	if t == timeType {
		return encodeTime, true
	}
	if t.Kind() != reflect.Pointer || t.Elem() != timeType {
		if customJSON(t) {
			return encodeStandard(t), true
		}
		// Whether a pointer method applies depends on addressability.
		if t.Kind() != reflect.Pointer && t.Kind() != reflect.Interface && customJSON(reflect.PointerTo(t)) {
			return nil, false
		}
	}
	switch t.Kind() {
	case reflect.Bool:
		return func(b []byte, p unsafe.Pointer, _ int) ([]byte, bool) { return appendBool(b, *(*bool)(p)), true }, true
	case reflect.Int:
		return encodeInt[int], true
	case reflect.Int8:
		return encodeInt[int8], true
	case reflect.Int16:
		return encodeInt[int16], true
	case reflect.Int32:
		return encodeInt[int32], true
	case reflect.Int64:
		return encodeInt[int64], true
	case reflect.Uint:
		return encodeUint[uint], true
	case reflect.Uint8:
		return encodeUint[uint8], true
	case reflect.Uint16:
		return encodeUint[uint16], true
	case reflect.Uint32:
		return encodeUint[uint32], true
	case reflect.Uint64:
		return encodeUint[uint64], true
	case reflect.Uintptr:
		return encodeUint[uintptr], true
	case reflect.Float32:
		return func(b []byte, p unsafe.Pointer, _ int) ([]byte, bool) {
			return appendFloat(b, float64(*(*float32)(p)), 32)
		}, true
	case reflect.Float64:
		return func(b []byte, p unsafe.Pointer, _ int) ([]byte, bool) { return appendFloat(b, *(*float64)(p), 64) }, true
	case reflect.String:
		return func(b []byte, p unsafe.Pointer, _ int) ([]byte, bool) { return appendString(b, *(*string)(p)) }, true
	case reflect.Interface:
		if t != anyType {
			return encodeStandard(t), true
		}
		return func(b []byte, p unsafe.Pointer, depth int) ([]byte, bool) { return appendAny(b, *(*any)(p), depth+1) }, true
	case reflect.Pointer:
		elem, ok := c.compile(t.Elem())
		if !ok {
			return nil, false
		}
		return func(b []byte, p unsafe.Pointer, depth int) ([]byte, bool) {
			if p = *(*unsafe.Pointer)(p); p == nil {
				return append(b, "null"...), true
			}
			if depth > maxDepth {
				return b, false
			}
			return elem(b, p, depth+1)
		}, true
	case reflect.Slice:
		return c.buildSlice(t)
	case reflect.Array:
		elem, ok := c.compile(t.Elem())
		if !ok {
			return nil, false
		}
		n, size := t.Len(), t.Elem().Size()
		return func(b []byte, p unsafe.Pointer, depth int) ([]byte, bool) {
			return encodeList(b, p, n, size, elem, depth)
		}, true
	case reflect.Map:
		if t.Key() == stringType && t.Elem() == anyType {
			return func(b []byte, p unsafe.Pointer, depth int) ([]byte, bool) {
				return appendMap(b, *(*map[string]any)(p), depth+1)
			}, true
		}
		if t.Key() == stringType && t.Elem() == stringType {
			return func(b []byte, p unsafe.Pointer, depth int) ([]byte, bool) {
				return appendMap(b, *(*map[string]string)(p), depth+1)
			}, true
		}
		return encodeStandard(t), true
	case reflect.Struct:
		return c.buildStruct(t)
	}
	return nil, false
}

// encodeStandard hands one nested value to encoding/json. Marshal output is
// already compact and escaped, so it can be spliced into the document.
func encodeStandard(t reflect.Type) encodeFunc {
	return func(b []byte, p unsafe.Pointer, _ int) ([]byte, bool) {
		data, err := json.Marshal(reflect.NewAt(t, p).Elem().Interface())
		return append(b, data...), err == nil
	}
}

func (c *encodeCompiler) buildSlice(t reflect.Type) (encodeFunc, bool) {
	et := t.Elem()
	if et.Kind() == reflect.Uint8 {
		if customJSON(et) || customJSON(reflect.PointerTo(et)) {
			return nil, false
		}
		return func(b []byte, p unsafe.Pointer, _ int) ([]byte, bool) {
			data := *(*[]byte)(p)
			if data == nil {
				return append(b, "null"...), true
			}
			b = append(b, '"')
			b = base64.StdEncoding.AppendEncode(b, data)
			return append(b, '"'), true
		}, true
	}
	elem, ok := c.compile(et)
	if !ok {
		return nil, false
	}
	size := et.Size()
	return func(b []byte, p unsafe.Pointer, depth int) ([]byte, bool) {
		// Only the header is read here. Its layout is the same for every element.
		s := (*[]struct{})(p)
		if *s == nil {
			return append(b, "null"...), true
		}
		return encodeList(b, unsafe.Pointer(unsafe.SliceData(*s)), len(*s), size, elem, depth)
	}, true
}

func encodeList(b []byte, p unsafe.Pointer, n int, size uintptr, elem encodeFunc, depth int) ([]byte, bool) {
	if depth > maxDepth {
		return b, false
	}
	b = append(b, '[')
	for i := range n {
		if i > 0 {
			b = append(b, ',')
		}
		var ok bool
		if b, ok = elem(b, unsafe.Add(p, uintptr(i)*size), depth+1); !ok {
			return b, false
		}
	}
	return append(b, ']'), true
}

type encodeField struct {
	key    string // ,"name": (or {"name": for field 0 when no field has omitempty)
	offset uintptr
	kind   reflect.Kind // common scalar kinds avoid an indirect call
	enc    encodeFunc
	empty  func(unsafe.Pointer) bool // nil unless omitempty
}

// Small structs passed by value need no addressable copy when every field
// is a direct scalar. Larger or nested values use the compiled offset loop.
func directScalars(t reflect.Type, fields []encodeField) bool {
	// Beyond eight fields the per-field reflection cost approaches the
	// cost of copying once and using offsets.
	if len(fields) > 8 || t.NumField() != len(fields) {
		return false
	}
	for i, f := range fields {
		if f.kind == reflect.Invalid || t.Field(i).Anonymous {
			return false
		}
	}
	return true
}

func appendScalars(b []byte, v reflect.Value, fields []encodeField) ([]byte, bool) {
	for i := range fields {
		f := &fields[i]
		b = append(b, f.key...)
		x := v.Field(i)
		ok := true
		switch f.kind {
		case reflect.String:
			b, ok = appendString(b, x.String())
		case reflect.Int, reflect.Int64:
			b = appendInt(b, x.Int())
		case reflect.Float64:
			b, ok = appendFloat(b, x.Float(), 64)
		case reflect.Bool:
			b = appendBool(b, x.Bool())
		default:
			return b, false
		}
		if !ok {
			return b, false
		}
	}
	return append(b, '}'), true
}

func (c *encodeCompiler) buildStruct(t reflect.Type) (encodeFunc, bool) {
	list, ok := structFields(t)
	if !ok {
		return nil, false
	}
	if len(list) == 0 {
		return func(b []byte, _ unsafe.Pointer, depth int) ([]byte, bool) {
			if depth > maxDepth {
				return b, false
			}
			return append(b, "{}"...), true
		}, true
	}
	fields := make([]encodeField, len(list))
	hasOmitEmpty := false
	for i, f := range list {
		enc, ok := c.compile(f.typ)
		if !ok {
			return nil, false
		}
		fields[i] = encodeField{key: `,"` + f.name + `":`, offset: f.offset, enc: enc}
		if !customJSON(f.typ) {
			switch k := f.typ.Kind(); k {
			case reflect.String, reflect.Int, reflect.Int64, reflect.Float64, reflect.Bool:
				fields[i].kind = k
			}
		}
		if f.omitEmpty {
			if ef := emptyFunc(f.typ); ef != nil {
				fields[i].empty = ef
				hasOmitEmpty = true
			}
		}
	}
	if !hasOmitEmpty {
		if c.root == t && directScalars(t, fields) {
			c.scalars = fields
		}
		fields[0].key = `{"` + list[0].name + `":`
		return func(b []byte, p unsafe.Pointer, depth int) ([]byte, bool) {
			if depth > maxDepth {
				return b, false
			}
			for i := range fields {
				f := &fields[i]
				b = append(b, f.key...)
				v := unsafe.Add(p, f.offset)
				ok := true
				switch f.kind {
				case reflect.String:
					b, ok = appendString(b, *(*string)(v))
				case reflect.Int:
					b = appendInt(b, int64(*(*int)(v)))
				case reflect.Int64:
					b = appendInt(b, *(*int64)(v))
				case reflect.Float64:
					b, ok = appendFloat(b, *(*float64)(v), 64)
				case reflect.Bool:
					b = appendBool(b, *(*bool)(v))
				default:
					b, ok = f.enc(b, v, depth+1)
				}
				if !ok {
					return b, false
				}
			}
			return append(b, '}'), true
		}, true
	}
	return func(b []byte, p unsafe.Pointer, depth int) ([]byte, bool) {
		if depth > maxDepth {
			return b, false
		}
		b = append(b, '{')
		first := len(b)
		for i := range fields {
			f := &fields[i]
			v := unsafe.Add(p, f.offset)
			if f.empty != nil && f.empty(v) {
				continue
			}
			key := f.key
			if len(b) == first {
				key = key[1:]
			}
			b = append(b, key...)
			ok := true
			switch f.kind {
			case reflect.String:
				b, ok = appendString(b, *(*string)(v))
			case reflect.Int:
				b = appendInt(b, int64(*(*int)(v)))
			case reflect.Int64:
				b = appendInt(b, *(*int64)(v))
			case reflect.Float64:
				b, ok = appendFloat(b, *(*float64)(v), 64)
			case reflect.Bool:
				b = appendBool(b, *(*bool)(v))
			default:
				b, ok = f.enc(b, v, depth+1)
			}
			if !ok {
				return b, false
			}
		}
		return append(b, '}'), true
	}, true
}

func emptyFunc(t reflect.Type) func(unsafe.Pointer) bool {
	switch t.Kind() {
	case reflect.String:
		return func(p unsafe.Pointer) bool { return *(*string)(p) == "" }
	case reflect.Slice:
		return func(p unsafe.Pointer) bool { return len(*(*[]struct{})(p)) == 0 }
	case reflect.Pointer:
		return func(p unsafe.Pointer) bool { return *(*unsafe.Pointer)(p) == nil }
	case reflect.Struct:
		return nil
	case reflect.Array:
		n := t.Len()
		return func(unsafe.Pointer) bool { return n == 0 }
	case reflect.Map:
		return func(p unsafe.Pointer) bool { return reflect.NewAt(t, p).Elem().Len() == 0 }
	default: // booleans, numbers and interfaces
		return func(p unsafe.Pointer) bool { return reflect.NewAt(t, p).Elem().IsZero() }
	}
}

func encodeInt[T int | int8 | int16 | int32 | int64](b []byte, p unsafe.Pointer, _ int) ([]byte, bool) {
	return appendInt(b, int64(*(*T)(p))), true
}

func encodeUint[T uint | uint8 | uint16 | uint32 | uint64 | uintptr](b []byte, p unsafe.Pointer, _ int) ([]byte, bool) {
	return strconv.AppendUint(b, uint64(*(*T)(p)), 10), true
}

const smallsString = "0001020304050607080910111213141516171819" +
	"2021222324252627282930313233343536373839" +
	"4041424344454647484950515253545556575859" +
	"6061626364656667686970717273747576777879" +
	"8081828384858687888990919293949596979899"

func appendUint(b []byte, u uint64) []byte {
	if u < 10 {
		return append(b, byte('0'+u))
	}
	if u < 100 {
		i := u * 2
		return append(b, smallsString[i], smallsString[i+1])
	}
	if u < 1000 {
		i := (u % 100) * 2
		return append(b, byte('0'+u/100), smallsString[i], smallsString[i+1])
	}
	if u < 10000 {
		hi := (u / 100) * 2
		lo := (u % 100) * 2
		return append(b, smallsString[hi], smallsString[hi+1], smallsString[lo], smallsString[lo+1])
	}
	return strconv.AppendUint(b, u, 10)
}

func appendInt(b []byte, n int64) []byte {
	if uint64(n) < 10000 {
		return appendUint(b, uint64(n))
	}
	return strconv.AppendInt(b, n, 10)
}

func appendBool(b []byte, v bool) []byte {
	if v {
		return append(b, "true"...)
	}
	return append(b, "false"...)
}

// encodeTime matches time.Time.MarshalJSON for the values it accepts.
func encodeTime(b []byte, p unsafe.Pointer, _ int) ([]byte, bool) {
	t := *(*time.Time)(p)
	if y := t.Year(); y < 0 || y > 9999 {
		return b, false
	}
	if _, off := t.Zone(); off <= -24*3600 || off >= 24*3600 {
		return b, false
	}
	b = append(b, '"')
	b = t.AppendFormat(b, time.RFC3339Nano)
	return append(b, '"'), true
}

// appendFloat uses the ECMAScript number format, like encoding/json.
func appendFloat(b []byte, f float64, bits int) ([]byte, bool) {
	abs := math.Abs(f)
	if bits == 64 && abs > 0 && abs < 1e11 {
		// No two decimals of up to 15 digits share a float64. One that gives
		// f back is therefore also the shortest that does.
		if n := math.RoundToEven(abs * 1e4); n/1e4 == abs {
			return appendDecimal(b, f < 0, uint64(n)), true
		}
	}
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return b, false
	}
	format := byte('f')
	if abs != 0 {
		if bits == 64 && (abs < 1e-6 || abs >= 1e21) || bits == 32 && (float32(abs) < 1e-6 || float32(abs) >= 1e21) {
			format = 'e'
		}
	}
	b = strconv.AppendFloat(b, f, format, -1, bits)
	if format == 'e' {
		// Shorten e-09 to e-9.
		if n := len(b); n >= 4 && b[n-4] == 'e' && (b[n-3] == '-' || b[n-3] == '+') && b[n-2] == '0' {
			b[n-2] = b[n-1]
			b = b[:n-1]
		}
	}
	return b, true
}

// appendDecimal writes n/10000 without trailing zeros.
func appendDecimal(b []byte, negative bool, n uint64) []byte {
	if negative {
		b = append(b, '-')
	}
	b = appendUint(b, n/10000)
	rest := n % 10000
	if rest == 0 {
		return b
	}
	hi := rest / 100
	lo := rest % 100
	if lo == 0 {
		i := hi * 2
		if smallsString[i+1] == '0' {
			return append(b, '.', smallsString[i])
		}
		return append(b, '.', smallsString[i], smallsString[i+1])
	}
	ih, il := hi*2, lo*2
	if smallsString[il+1] == '0' {
		return append(b, '.', smallsString[ih], smallsString[ih+1], smallsString[il])
	}
	return append(b, '.', smallsString[ih], smallsString[ih+1], smallsString[il], smallsString[il+1])
}

// plainByte marks ASCII that appears unescaped in HTML-safe JSON.
var plainByte = func() (t [256]bool) {
	for c := ' '; c < utf8.RuneSelf; c++ {
		t[c] = c != '"' && c != '\\' && c != '<' && c != '>' && c != '&'
	}
	return
}()

const (
	ones  = 0x0101010101010101
	highs = 0x8080808080808080
)

func hasByte(w uint64, c byte) uint64 {
	x := w ^ (ones * uint64(c))
	return (x - ones) &^ x & highs
}

// special flags bytes which are not plain. A borrow can flag a plain byte
// above a special one, never the reverse, so zero always means eight plain bytes.
func special(w uint64) uint64 {
	return w&highs | (w-ones*0x20)&^w&highs |
		hasByte(w, '"') | hasByte(w, '\\') | hasByte(w, '<') | hasByte(w, '>') | hasByte(w, '&')
}

func appendString(b []byte, s string) ([]byte, bool) {
	src := unsafe.Slice(unsafe.StringData(s), len(s))
	i := 0
	for len(src)-i >= 8 && special(binary.LittleEndian.Uint64(src[i:])) == 0 {
		i += 8
	}
	for i < len(src) && plainByte[src[i]] {
		i++
	}
	if i == len(src) {
		if cap(b)-len(b) >= len(s)+2 {
			n := len(b)
			b = b[:n+len(s)+2]
			b[n] = '"'
			copy(b[n+1:], s)
			b[n+len(s)+1] = '"'
			return b, true
		}
		b = append(b, '"')
		b = append(b, s...)
		return append(b, '"'), true
	}
	b = append(b, '"')
	start := 0
	for first := true; ; {
		if first {
			first = false
		} else {
			for len(src)-i >= 8 && special(binary.LittleEndian.Uint64(src[i:])) == 0 {
				i += 8
			}
			for i < len(src) && plainByte[src[i]] {
				i++
			}
			if i == len(src) {
				b = append(b, s[start:]...)
				return append(b, '"'), true
			}
		}
		c := src[i]
		if c >= utf8.RuneSelf {
			r, n := utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError && n == 1 {
				return b, false // replacement rules belong to encoding/json
			}
			if r != ' ' && r != ' ' {
				i += n
				continue
			}
			b = append(b, s[start:i]...)
			b = append(b, `\u202`...)
			b = append(b, hex[r&0xf])
			i += n
			start = i
			continue
		}
		b = append(b, s[start:i]...)
		switch c {
		case '"', '\\':
			b = append(b, '\\', c)
		case '\b':
			b = append(b, '\\', 'b')
		case '\f':
			b = append(b, '\\', 'f')
		case '\n':
			b = append(b, '\\', 'n')
		case '\r':
			b = append(b, '\\', 'r')
		case '\t':
			b = append(b, '\\', 't')
		default:
			b = append(b, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
		}
		i++
		start = i
	}
}

const hex = "0123456789abcdef"
