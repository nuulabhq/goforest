package fastjson

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
	"unsafe"
)

type decodeFunc func(d *decoder, p unsafe.Pointer) bool

type decoder struct {
	data  []byte
	i     int
	depth int
	arena []byte // backs short strings
}

// keep copies a string out of the document. Short strings share one small
// allocation, so a retained value pins at most arenaSize bytes.
func (d *decoder) keep(raw []byte) string {
	const arenaSize = 256
	if len(raw) == 0 {
		return ""
	}
	if len(raw) > arenaSize/8 {
		return string(raw)
	}
	n := len(d.arena)
	if cap(d.arena)-n < len(raw) {
		// The rest of the document bounds what later strings can need.
		n, d.arena = 0, make([]byte, 0, min(arenaSize, len(raw)+len(d.data)-d.i))
	}
	d.arena = append(d.arena, raw...)
	return text(d.arena[n:])
}

var decoders sync.Map // reflect.Type -> decodeFunc; nil means unsupported

func decoderFor(t reflect.Type) decodeFunc {
	if v, ok := decoders.Load(t); ok {
		return v.(decodeFunc)
	}
	c := &decodeCompiler{seen: map[reflect.Type]*decodeFunc{}}
	slot := new(decodeFunc)
	c.seen[t] = slot
	f, ok := c.build(t)
	if !ok {
		f = nil
	}
	*slot = f
	v, _ := decoders.LoadOrStore(t, f)
	return v.(decodeFunc)
}

// Decode parses data, which must hold exactly one JSON value, into the zero
// value dst points to. The result matches [json.Unmarshal]. It copies
// everything it keeps from data. On false, dst is zero again, and the caller
// must use encoding/json to produce the value or the error.
func Decode(data []byte, dst any) bool {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() || customJSON(rv.Type()) {
		return false
	}
	elem := rv.Elem()
	// Existing contents follow encoding/json's merge rules.
	if !elem.IsZero() {
		return false
	}
	f := decoderFor(elem.Type())
	if f == nil {
		return false
	}
	d := decoder{data: data}
	d.space()
	if f(&d, rv.UnsafePointer()) {
		d.space()
		if d.i == len(data) {
			return true
		}
	}
	elem.SetZero()
	return false
}

type decodeCompiler struct {
	seen map[reflect.Type]*decodeFunc
}

// compile returns a codec for a nested type. Types without a fast codec use
// encoding/json for just their part of the document.
func (c *decodeCompiler) compile(t reflect.Type) decodeFunc {
	if f, ok := c.seen[t]; ok {
		// A recursive type resolves its codec after compilation finishes.
		return func(d *decoder, p unsafe.Pointer) bool { return (*f)(d, p) }
	}
	slot := new(decodeFunc)
	c.seen[t] = slot
	f, ok := c.build(t)
	if !ok {
		f = decodeStandard(t)
	}
	*slot = f
	return f
}

func (c *decodeCompiler) build(t reflect.Type) (decodeFunc, bool) {
	if t == timeType {
		return decodeTime, true
	}
	if t == numberType || t.Kind() != reflect.Interface && customJSON(reflect.PointerTo(t)) {
		return decodeStandard(t), true
	}
	switch t.Kind() {
	case reflect.Bool:
		return decodeBool, true
	case reflect.Int:
		return decodeInt[int], true
	case reflect.Int8:
		return decodeInt[int8], true
	case reflect.Int16:
		return decodeInt[int16], true
	case reflect.Int32:
		return decodeInt[int32], true
	case reflect.Int64:
		return decodeInt[int64], true
	case reflect.Uint:
		return decodeUint[uint], true
	case reflect.Uint8:
		return decodeUint[uint8], true
	case reflect.Uint16:
		return decodeUint[uint16], true
	case reflect.Uint32:
		return decodeUint[uint32], true
	case reflect.Uint64:
		return decodeUint[uint64], true
	case reflect.Float32:
		return func(d *decoder, p unsafe.Pointer) bool {
			f, ok := d.float(32)
			*(*float32)(p) = float32(f)
			return ok || d.null()
		}, true
	case reflect.Float64:
		return func(d *decoder, p unsafe.Pointer) bool {
			f, ok := d.float(64)
			*(*float64)(p) = f
			return ok || d.null()
		}, true
	case reflect.String:
		return func(d *decoder, p unsafe.Pointer) bool {
			s, ok := d.string()
			*(*string)(p) = s
			return ok || d.null()
		}, true
	case reflect.Interface:
		if t != anyType {
			return nil, false
		}
		return func(d *decoder, p unsafe.Pointer) bool {
			v, ok := d.any()
			*(*any)(p) = v
			return ok
		}, true
	case reflect.Pointer:
		et := t.Elem()
		elem := c.compile(et)
		return func(d *decoder, p unsafe.Pointer) bool {
			if d.null() {
				return true
			}
			v := reflect.New(et).UnsafePointer()
			*(*unsafe.Pointer)(p) = v
			return elem(d, v)
		}, true
	case reflect.Slice:
		return c.buildSlice(t)
	case reflect.Map:
		if t.Key() == stringType && t.Elem() == anyType {
			return decodeMap[any](func(d *decoder) (any, bool) { return d.any() }), true
		}
		if t.Key() == stringType && t.Elem() == stringType {
			return decodeMap[string](func(d *decoder) (string, bool) {
				s, ok := d.string()
				return s, ok || d.null()
			}), true
		}
		return decodeStandard(t), true
	case reflect.Struct:
		return c.buildStruct(t)
	}
	return nil, false
}

// decodeStandard isolates one nested value and gives it to encoding/json.
func decodeStandard(t reflect.Type) decodeFunc {
	return func(d *decoder, p unsafe.Pointer) bool {
		start := d.i
		// null has different rules for each kind of custom unmarshaler.
		if d.null() || !d.skip() {
			return false
		}
		return json.Unmarshal(d.data[start:d.i], reflect.NewAt(t, p).Interface()) == nil
	}
}

func decodeTime(d *decoder, p unsafe.Pointer) bool {
	if d.null() {
		return true
	}
	start := d.i
	return d.skip() && (*time.Time)(p).UnmarshalJSON(d.data[start:d.i]) == nil
}

func decodeMap[V any](value func(*decoder) (V, bool)) decodeFunc {
	return func(d *decoder, p unsafe.Pointer) bool {
		if d.null() {
			return true
		}
		m := map[string]V{}
		*(*map[string]V)(p) = m
		return d.object(func(d *decoder) bool {
			k, ok := d.string()
			if !ok || !d.colon() {
				return false
			}
			if _, dup := m[k]; dup {
				return false
			}
			v, ok := value(d)
			m[k] = v
			return ok
		})
	}
}

func (c *decodeCompiler) buildSlice(t reflect.Type) (decodeFunc, bool) {
	et := t.Elem()
	if et.Kind() == reflect.Uint8 {
		if customJSON(reflect.PointerTo(et)) {
			return nil, false
		}
		return func(d *decoder, p unsafe.Pointer) bool {
			if d.null() {
				return true
			}
			s, ok := d.string()
			// encoding/json has its own leniency for embedded newlines.
			if !ok || strings.ContainsAny(s, "\r\n") {
				return false
			}
			data, err := base64.StdEncoding.DecodeString(s)
			if data == nil {
				data = []byte{}
			}
			*(*[]byte)(p) = data
			return err == nil
		}, true
	}
	elem := c.compile(et)
	size := et.Size()
	return func(d *decoder, p unsafe.Pointer) bool {
		if d.null() {
			return true
		}
		if !d.enter('[') {
			return false
		}
		dst := reflect.NewAt(t, p).Elem()
		if d.leave(']') {
			dst.Set(reflect.MakeSlice(t, 0, 0))
			return true
		}
		list, start := reflect.MakeSlice(t, 4, 4), d.i
		for n := 0; ; {
			if n == list.Len() {
				// Assume the remaining elements look like the ones so far.
				more := (len(d.data)-d.i)/((d.i-start)/n+1) + 1
				size := n + min(max(more, n), 7*n)
				bigger := reflect.MakeSlice(t, size, size)
				reflect.Copy(bigger, list)
				list = bigger
			}
			if !elem(d, unsafe.Add(list.UnsafePointer(), uintptr(n)*size)) {
				return false
			}
			n++
			d.space()
			if d.leave(']') {
				dst.Set(list.Slice(0, n))
				return true
			}
			if !d.comma() {
				return false
			}
		}
	}, true
}

type decodeField struct {
	name   string
	offset uintptr
	kind   reflect.Kind
	dec    decodeFunc
}

func (c *decodeCompiler) buildStruct(t reflect.Type) (decodeFunc, bool) {
	list, ok := structFields(t)
	if !ok || len(list) > 64 {
		return nil, false
	}
	fields := make([]decodeField, len(list))
	var index map[string]int
	folded := make(map[string]bool, len(list))
	if len(list) > 8 {
		index = make(map[string]int, len(list))
	}
	for i, f := range list {
		fields[i] = decodeField{name: f.name, offset: f.offset, dec: c.compile(f.typ)}
		if f.typ.Kind() == reflect.String && !customJSON(reflect.PointerTo(f.typ)) {
			fields[i].kind = reflect.String
		}
		folded[fold(f.name)] = true
		if index != nil {
			index[f.name] = i
		}
	}
	return func(d *decoder, p unsafe.Pointer) bool {
		if d.null() {
			return true
		}
		if !d.enter('{') {
			return false
		}
		if d.leave('}') {
			return true
		}
		var seen uint64
		// Clients usually send fields in declaration order.
		for next := 0; ; {
			key, ok := d.key()
			if !ok || !d.colon() {
				return false
			}
			found := -1
			if next < len(fields) && fields[next].name == string(key) {
				found = next
			} else if index != nil {
				if i, ok := index[string(key)]; ok {
					found = i
				}
			} else {
				for i := range fields {
					if fields[i].name == string(key) {
						found = i
						break
					}
				}
			}
			if found < 0 {
				// A case variant still names a field in encoding/json.
				if folded[fold(string(key))] || !d.skip() {
					return false
				}
			} else {
				if seen&(1<<found) != 0 {
					return false
				}
				seen |= 1 << found
				next = found + 1
				f := &fields[found]
				v := unsafe.Add(p, f.offset)
				if f.kind == reflect.String && d.i < len(d.data) && d.data[d.i] == '"' {
					s, ok := d.string()
					if !ok {
						return false
					}
					*(*string)(v) = s
				} else if !f.dec(d, v) {
					return false
				}
			}
			d.space()
			if d.leave('}') {
				return true
			}
			if !d.comma() {
				return false
			}
		}
	}, true
}

// fold is at least as permissive as encoding/json for ASCII names. A false
// match only costs a trip through the standard decoder.
func fold(s string) string { return strings.ToLower(dashes.Replace(s)) }

var dashes = strings.NewReplacer("_", "", "-", "")

func (d *decoder) space() {
	for d.i < len(d.data) {
		switch d.data[d.i] {
		case ' ', '\t', '\r', '\n':
			d.i++
		default:
			return
		}
	}
}

// enter and leave handle container delimiters and the nesting limit.
func (d *decoder) enter(c byte) bool {
	if d.i >= len(d.data) || d.data[d.i] != c || d.depth >= maxDepth {
		return false
	}
	d.i++
	d.depth++
	d.space()
	return true
}

func (d *decoder) leave(c byte) bool {
	if d.i >= len(d.data) || d.data[d.i] != c {
		return false
	}
	d.i++
	d.depth--
	return true
}

func (d *decoder) punct(c byte) bool {
	if d.i >= len(d.data) || d.data[d.i] != c {
		return false
	}
	d.i++
	if d.i < len(d.data) && d.data[d.i] <= ' ' {
		d.space()
	}
	return true
}

func (d *decoder) comma() bool { return d.punct(',') }

func (d *decoder) colon() bool {
	if d.i < len(d.data) && d.data[d.i] <= ' ' {
		d.space()
	}
	return d.punct(':')
}

func (d *decoder) literal(s string) bool {
	if len(d.data)-d.i < len(s) || string(d.data[d.i:d.i+len(s)]) != s {
		return false
	}
	d.i += len(s)
	return true
}

func (d *decoder) null() bool {
	return d.i < len(d.data) && d.data[d.i] == 'n' && d.literal("null")
}

// quoted consumes a string token and returns its contents without quotes.
func (d *decoder) quoted() (raw []byte, escaped, ok bool) {
	if d.i >= len(d.data) || d.data[d.i] != '"' {
		return nil, false, false
	}
	data := d.data
	start := d.i + 1
	ascii := true
	for i := start; i < len(data); i++ {
		c := data[i]
		if textByte[c] {
			continue
		}
		switch {
		case c == '"':
			d.i = i + 1
			raw = data[start:i]
			return raw, escaped, ascii || utf8.Valid(raw)
		case c == '\\':
			escaped = true
			i++ // the escaped byte cannot end the string
		case c < ' ':
			return nil, false, false
		default:
			ascii = false
		}
	}
	return nil, false, false
}

var textByte = func() (t [256]bool) {
	for c := ' '; c < utf8.RuneSelf; c++ {
		t[c] = c != '"' && c != '\\'
	}
	return
}()

// key returns an object key without copying it.
func (d *decoder) key() ([]byte, bool) {
	raw, escaped, ok := d.quoted()
	if !ok || escaped {
		return nil, false
	}
	for _, c := range raw {
		if c >= utf8.RuneSelf {
			return nil, false // Unicode case folding
		}
	}
	return raw, true
}

func (d *decoder) string() (string, bool) {
	start := d.i
	raw, escaped, ok := d.quoted()
	if !ok {
		return "", false
	}
	if !escaped {
		return d.keep(raw), true
	}
	buf := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c != '\\' {
			buf = append(buf, c)
			continue
		}
		i++
		switch raw[i] {
		case '"', '\\', '/':
			buf = append(buf, raw[i])
		case 'b':
			buf = append(buf, '\b')
		case 'f':
			buf = append(buf, '\f')
		case 'n':
			buf = append(buf, '\n')
		case 'r':
			buf = append(buf, '\r')
		case 't':
			buf = append(buf, '\t')
		default:
			// Surrogates and invalid escapes belong to encoding/json.
			var s string
			err := json.Unmarshal(d.data[start:d.i], &s)
			return s, err == nil
		}
	}
	return unsafe.String(unsafe.SliceData(buf), len(buf)), true
}

// number consumes a token which follows the JSON grammar.
func (d *decoder) number() (raw []byte, integer, ok bool) {
	data, i := d.data, d.i
	digits := func() bool {
		start := i
		for i < len(data) && data[i]-'0' <= 9 {
			i++
		}
		return i > start
	}
	if i < len(data) && data[i] == '-' {
		i++
	}
	if i < len(data) && data[i] == '0' {
		i++
	} else if !digits() {
		return nil, false, false
	}
	integer = true
	if i < len(data) && data[i] == '.' {
		i++
		integer = false
		if !digits() {
			return nil, false, false
		}
	}
	if i < len(data) && data[i]|0x20 == 'e' {
		i++
		integer = false
		if i < len(data) && (data[i] == '+' || data[i] == '-') {
			i++
		}
		if !digits() {
			return nil, false, false
		}
	}
	raw = data[d.i:i]
	d.i = i
	return raw, integer, true
}

func text(b []byte) string { return unsafe.String(unsafe.SliceData(b), len(b)) }

func (d *decoder) float(bits int) (float64, bool) {
	start := d.i
	raw, integer, ok := d.number()
	if !ok {
		d.i = start
		return 0, false
	}
	// Small integers are exact in both formats.
	if integer && len(raw) <= 7 && raw[0] != '-' {
		n := 0
		for _, c := range raw {
			n = n*10 + int(c-'0')
		}
		return float64(n), true
	}
	if f, ok := shortDecimal(raw); ok && bits == 64 {
		return f, true
	}
	f, err := strconv.ParseFloat(text(raw), bits)
	return f, err == nil
}

// shortDecimal converts up to 15 digits without an exponent. The digits and
// the power of ten are both exact, so one division rounds correctly.
func shortDecimal(raw []byte) (float64, bool) {
	if len(raw) > 16 {
		return 0, false
	}
	n, scale, digits := 0, 1, raw
	if raw[0] == '-' {
		digits = raw[1:]
	}
	point := false
	for _, c := range digits {
		switch {
		case c == '.':
			point = true
			continue
		case c > '9':
			return 0, false
		case point:
			scale *= 10
		}
		n = n*10 + int(c-'0')
	}
	f := float64(n) / float64(scale)
	if raw[0] == '-' {
		f = -f
	}
	return f, true
}

func decodeInt[T int | int8 | int16 | int32 | int64](d *decoder, p unsafe.Pointer) bool {
	if d.null() {
		return true
	}
	raw, integer, ok := d.number()
	if !ok || !integer {
		return false
	}
	n, err := strconv.ParseInt(text(raw), 10, int(unsafe.Sizeof(T(0)))*8)
	*(*T)(p) = T(n)
	return err == nil
}

func decodeUint[T uint | uint8 | uint16 | uint32 | uint64](d *decoder, p unsafe.Pointer) bool {
	if d.null() {
		return true
	}
	raw, integer, ok := d.number()
	if !ok || !integer {
		return false
	}
	n, err := strconv.ParseUint(text(raw), 10, int(unsafe.Sizeof(T(0)))*8)
	*(*T)(p) = T(n)
	return err == nil
}

func decodeBool(d *decoder, p unsafe.Pointer) bool {
	if d.literal("true") {
		*(*bool)(p) = true
		return true
	}
	return d.literal("false") || d.null()
}

func (d *decoder) object(member func(*decoder) bool) bool {
	if !d.enter('{') {
		return false
	}
	if d.leave('}') {
		return true
	}
	for {
		if !member(d) {
			return false
		}
		d.space()
		if d.leave('}') {
			return true
		}
		if !d.comma() {
			return false
		}
	}
}

func (d *decoder) any() (any, bool) {
	if d.i >= len(d.data) {
		return nil, false
	}
	switch d.data[d.i] {
	case 'n':
		return nil, d.literal("null")
	case 't':
		return true, d.literal("true")
	case 'f':
		return false, d.literal("false")
	case '"':
		return d.string()
	case '{':
		m := map[string]any{}
		return m, d.object(func(d *decoder) bool {
			k, ok := d.string()
			if !ok || !d.colon() {
				return false
			}
			if _, dup := m[k]; dup {
				return false
			}
			v, ok := d.any()
			m[k] = v
			return ok
		})
	case '[':
		if !d.enter('[') {
			return nil, false
		}
		list := []any{}
		if d.leave(']') {
			return list, true
		}
		for {
			v, ok := d.any()
			if !ok {
				return nil, false
			}
			list = append(list, v)
			d.space()
			if d.leave(']') {
				return list, true
			}
			if !d.comma() {
				return nil, false
			}
		}
	}
	return d.float(64)
}

// skip validates and discards one value.
func (d *decoder) skip() bool {
	if d.i >= len(d.data) {
		return false
	}
	switch d.data[d.i] {
	case 'n':
		return d.literal("null")
	case 't':
		return d.literal("true")
	case 'f':
		return d.literal("false")
	case '"':
		raw, escaped, ok := d.quoted()
		if !ok || !escaped {
			return ok
		}
		for i := 0; i < len(raw); i++ {
			if raw[i] == '\\' {
				i++
				if strings.IndexByte(`"\/bfnrt`, raw[i]) < 0 {
					return false
				}
			}
		}
		return true
	case '{':
		return d.object(func(d *decoder) bool {
			// Duplicate names in ignored objects follow the standard rules.
			_, _, ok := d.quoted()
			return ok && d.colon() && d.skip()
		})
	case '[':
		if !d.enter('[') {
			return false
		}
		if d.leave(']') {
			return true
		}
		for d.skip() {
			d.space()
			if d.leave(']') {
				return true
			}
			if !d.comma() {
				return false
			}
		}
		return false
	}
	_, _, ok := d.number()
	return ok
}
