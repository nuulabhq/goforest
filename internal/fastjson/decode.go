package fastjson

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"math/bits"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	const arenaSize = 384
	if len(raw) == 0 {
		return ""
	}
	if len(raw) > arenaSize/8 {
		return string(raw)
	}
	n := len(d.arena)
	if cap(d.arena)-n < len(raw) {
		// String values are only part of the remaining JSON bytes.
		est := len(raw) + (len(d.data)-d.i)/2
		n, d.arena = 0, make([]byte, 0, min(arenaSize, est))
	}
	d.arena = append(d.arena, raw...)
	return text(d.arena[n:])
}

type ptrDecoder struct {
	dec    decodeFunc
	isZero func(unsafe.Pointer) bool
}

var (
	decoders    sync.Map // reflect.Type -> decodeFunc; nil means unsupported
	ptrDecoders sync.Map // reflect.Type (*T) -> *ptrDecoder; nil means unsupported
)

// The compiled functions take a pointer, so the cursor would otherwise
// escape to a fresh heap allocation for each request.
var cursors = sync.Pool{New: func() any { return new(decoder) }}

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

func ptrDecoderFor(t reflect.Type) *ptrDecoder {
	if v, ok := ptrDecoders.Load(t); ok {
		return v.(*ptrDecoder)
	}
	var pd *ptrDecoder
	if t.Kind() == reflect.Pointer && !customJSON(t) {
		et := t.Elem()
		if f := decoderFor(et); f != nil {
			pd = &ptrDecoder{dec: f, isZero: buildIsZero(et)}
		}
	}
	v, _ := ptrDecoders.LoadOrStore(t, pd)
	return v.(*ptrDecoder)
}

type zeroField struct {
	offset uintptr
	kind   reflect.Kind
}

// buildIsZero returns a reflection-free zero check for common structs.
// It matches reflect.Value.IsZero exactly, including unexported fields.
func buildIsZero(t reflect.Type) func(unsafe.Pointer) bool {
	if t.Kind() != reflect.Struct {
		return nil
	}
	var fields []zeroField
	if !collectZeroFields(&fields, t, 0, 0) {
		return nil
	}
	return func(p unsafe.Pointer) bool {
		for i := range fields {
			f := &fields[i]
			fp := unsafe.Add(p, f.offset)
			switch f.kind {
			case reflect.String:
				if len(*(*string)(fp)) != 0 {
					return false
				}
			case reflect.Slice:
				if (*sliceHeader)(fp).data != nil {
					return false
				}
			case reflect.Int:
				if *(*int)(fp) != 0 {
					return false
				}
			case reflect.Int64:
				if *(*int64)(fp) != 0 {
					return false
				}
			case reflect.Float64:
				if math.Float64bits(*(*float64)(fp)) != 0 {
					return false
				}
			case reflect.Bool:
				if *(*bool)(fp) {
					return false
				}
			case reflect.Pointer, reflect.UnsafePointer, reflect.Map, reflect.Chan, reflect.Func:
				if *(*unsafe.Pointer)(fp) != nil {
					return false
				}
			case reflect.Int32:
				if *(*int32)(fp) != 0 {
					return false
				}
			case reflect.Int16:
				if *(*int16)(fp) != 0 {
					return false
				}
			case reflect.Int8:
				if *(*int8)(fp) != 0 {
					return false
				}
			case reflect.Uint:
				if *(*uint)(fp) != 0 {
					return false
				}
			case reflect.Uint64:
				if *(*uint64)(fp) != 0 {
					return false
				}
			case reflect.Uint32:
				if *(*uint32)(fp) != 0 {
					return false
				}
			case reflect.Uint16:
				if *(*uint16)(fp) != 0 {
					return false
				}
			case reflect.Uint8:
				if *(*uint8)(fp) != 0 {
					return false
				}
			case reflect.Uintptr:
				if *(*uintptr)(fp) != 0 {
					return false
				}
			case reflect.Float32:
				if math.Float32bits(*(*float32)(fp)) != 0 {
					return false
				}
			}
		}
		return true
	}
}

func collectZeroFields(out *[]zeroField, t reflect.Type, base uintptr, depth int) bool {
	if depth > 8 {
		return false
	}
	for i := range t.NumField() {
		sf := t.Field(i)
		k := sf.Type.Kind()
		switch k {
		case reflect.Struct:
			if !collectZeroFields(out, sf.Type, base+sf.Offset, depth+1) {
				return false
			}
		case reflect.String, reflect.Slice, reflect.Bool,
			reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
			reflect.Float32, reflect.Float64,
			reflect.Pointer, reflect.UnsafePointer, reflect.Map, reflect.Chan, reflect.Func:
			*out = append(*out, zeroField{offset: base + sf.Offset, kind: k})
		default:
			return false
		}
	}
	return true
}

// Decode parses data, which must hold exactly one JSON value, into the zero
// value dst points to. The result matches [json.Unmarshal]. It copies
// everything it keeps from data. On false, dst is zero again, and the caller
// must use encoding/json to produce the value or the error.
func Decode(data []byte, dst any) bool {
	if dst == nil {
		return false
	}
	rv := reflect.ValueOf(dst)
	pd := ptrDecoderFor(rv.Type())
	if pd == nil || rv.IsNil() {
		return false
	}
	p := rv.UnsafePointer()
	// Existing contents follow encoding/json's merge rules.
	if pd.isZero != nil {
		if !pd.isZero(p) {
			return false
		}
	} else if !rv.Elem().IsZero() {
		return false
	}
	d := cursors.Get().(*decoder)
	d.data = data
	d.skipSpace()
	ok := pd.dec(d, p)
	if ok {
		d.skipSpace()
		ok = d.i == len(data)
	}
	// Returned strings may still refer to the arena. Reuse only the
	// cursor, never the arena or the input buffer.
	*d = decoder{}
	cursors.Put(d)
	if !ok {
		rv.Elem().SetZero()
	}
	return ok
}

type decodeCompiler struct {
	seen map[reflect.Type]*decodeFunc
}

// compile returns a codec for a nested type. Types without a fast codec use
// encoding/json for just their part of the document.
func (c *decodeCompiler) compile(t reflect.Type) decodeFunc {
	if f, ok := c.seen[t]; ok {
		if *f != nil {
			return *f
		}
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
			f, ok := d.float64Fast()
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

type sliceHeader struct {
	data unsafe.Pointer
	len  int
	cap  int
}

// emptySliceBase backs non-nil zero-length slices decoded from "[]".
// Because cap is 0, any append allocates a fresh backing array.
var emptySliceBase byte

var sliceBuckets = [...]int{1, 2, 4, 6, 8, 10, 12, 16, 20, 24, 32, 40, 48, 64}

type sliceScratch struct {
	sv   reflect.Value  // addressable []T with len == cap == scratchCap
	base unsafe.Pointer // sv.UnsafePointer()
}

// A custom decoder can keep its receiver, including a field inside a slice
// element. Its address must never point into reusable scratch storage. Only
// embedded storage needs checking here. Pointers and slices allocate separately.
func retainsReceiver(t reflect.Type) bool {
	if customJSON(reflect.PointerTo(t)) {
		return true
	}
	switch t.Kind() {
	case reflect.Struct:
		for i := range t.NumField() {
			if retainsReceiver(t.Field(i).Type) {
				return true
			}
		}
	case reflect.Array:
		return retainsReceiver(t.Elem())
	}
	return false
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

	decodeGrowing := func(d *decoder, p unsafe.Pointer, list reflect.Value, n, capLen, start int) bool {
		base := list.UnsafePointer()
		for {
			if n == capLen {
				// Assume the remaining elements look like the ones so far.
				more := (len(d.data)-d.i)/((d.i-start)/n+1) + 1
				newCap := n + min(max(more, n), 7*n)
				bigger := reflect.MakeSlice(t, newCap, newCap)
				reflect.Copy(bigger, list)
				list = bigger
				base = list.UnsafePointer()
				capLen = newCap
			}
			if !elem(d, unsafe.Add(base, uintptr(n)*size)) {
				return false
			}
			n++
			d.skipSpace()
			if d.leave(']') {
				*(*sliceHeader)(p) = sliceHeader{data: base, len: n, cap: capLen}
				return true
			}
			if !d.comma() {
				return false
			}
		}
	}

	if size == 0 || size > 512 || retainsReceiver(et) {
		return func(d *decoder, p unsafe.Pointer) bool {
			if d.null() {
				return true
			}
			if !d.enter('[') {
				return false
			}
			if d.leave(']') {
				*(*sliceHeader)(p) = sliceHeader{data: unsafe.Pointer(&emptySliceBase), len: 0, cap: 0}
				return true
			}
			return decodeGrowing(d, p, reflect.MakeSlice(t, 4, 4), 0, 4, d.i)
		}, true
	}

	scratchCap := min(64, max(8, 2048/int(size)))
	var scratchPool = sync.Pool{
		New: func() any {
			v := reflect.New(t).Elem()
			v.Set(reflect.MakeSlice(t, scratchCap, scratchCap))
			return &sliceScratch{sv: v, base: v.UnsafePointer()}
		},
	}
	var arrTypes [len(sliceBuckets)]atomic.Pointer[reflect.Type]
	arrayTypeFor := func(bi int) reflect.Type {
		if tp := arrTypes[bi].Load(); tp != nil {
			return *tp
		}
		at := reflect.ArrayOf(sliceBuckets[bi], et)
		arrTypes[bi].CompareAndSwap(nil, &at)
		return *arrTypes[bi].Load()
	}

	return func(d *decoder, p unsafe.Pointer) bool {
		if d.null() {
			return true
		}
		if !d.enter('[') {
			return false
		}
		if d.leave(']') {
			*(*sliceHeader)(p) = sliceHeader{data: unsafe.Pointer(&emptySliceBase), len: 0, cap: 0}
			return true
		}
		sc := scratchPool.Get().(*sliceScratch)
		start := d.i
		for n := 0; ; {
			if !elem(d, unsafe.Add(sc.base, uintptr(n)*size)) {
				sc.sv.SetLen(n + 1)
				sc.sv.Clear()
				sc.sv.SetLen(scratchCap)
				scratchPool.Put(sc)
				return false
			}
			n++
			d.skipSpace()
			if d.leave(']') {
				bi := 0
				for sliceBuckets[bi] < n {
					bi++
				}
				dstArr := reflect.New(arrayTypeFor(bi))
				sc.sv.SetLen(n)
				reflect.Copy(dstArr.Elem(), sc.sv)
				sc.sv.Clear()
				sc.sv.SetLen(scratchCap)
				scratchPool.Put(sc)
				*(*sliceHeader)(p) = sliceHeader{data: dstArr.UnsafePointer(), len: n, cap: sliceBuckets[bi]}
				return true
			}
			if !d.comma() {
				sc.sv.SetLen(n)
				sc.sv.Clear()
				sc.sv.SetLen(scratchCap)
				scratchPool.Put(sc)
				return false
			}
			if n == scratchCap {
				more := (len(d.data)-d.i)/((d.i-start)/n+1) + 1
				newCap := n + min(max(more, n), 7*n)
				list := reflect.MakeSlice(t, newCap, newCap)
				reflect.Copy(list, sc.sv)
				sc.sv.Clear()
				scratchPool.Put(sc)
				return decodeGrowing(d, p, list, n, newCap, start)
			}
		}
	}, true
}

type decodeField struct {
	name       string
	keyTok     string // `"name":`
	offset     uintptr
	kind       reflect.Kind
	dec        decodeFunc
	word, mask uint64 // short key token packed for a single bounded read
}

func (f *decodeField) matches(data []byte) bool {
	if f.mask != 0 && len(data) >= 8 {
		return binary.LittleEndian.Uint64(data)&f.mask == f.word
	}
	return len(data) >= len(f.keyTok) && string(data[:len(f.keyTok)]) == f.keyTok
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
	// A top-level record with a single string has nothing else to store in
	// the arena. An exact copy avoids allocating space for trailing numbers.
	flat, stringCount := true, 0
	for i, f := range list {
		fields[i] = decodeField{
			name:   f.name,
			keyTok: `"` + f.name + `":`,
			offset: f.offset,
			dec:    c.compile(f.typ),
		}
		if tok := fields[i].keyTok; len(tok) <= 8 {
			var word [8]byte
			copy(word[:], tok)
			fields[i].word = binary.LittleEndian.Uint64(word[:])
			fields[i].mask = ^uint64(0) >> ((8 - len(tok)) * 8)
		}
		if f.typ != numberType && !customJSON(reflect.PointerTo(f.typ)) {
			switch k := f.typ.Kind(); k {
			case reflect.String, reflect.Int, reflect.Int64, reflect.Float64, reflect.Bool:
				fields[i].kind = k
			}
		}
		switch fields[i].kind {
		case reflect.Invalid:
			flat = false // Nested data may contain more strings.
		case reflect.String:
			stringCount++
		}
		folded[fold(f.name)] = true
		if index != nil {
			index[f.name] = i
		}
	}
	singleString := flat && stringCount == 1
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
			found := -1
			var key []byte
			if next < len(fields) {
				f := &fields[next]
				if f.matches(d.data[d.i:]) {
					d.i += len(f.keyTok)
					d.skipSpace()
					found = next
				}
			}
			if found < 0 {
				var ok bool
				key, ok = d.key()
				if !ok || !d.colon() {
					return false
				}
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
				switch f.kind {
				case reflect.String:
					if d.i < len(d.data) && d.data[d.i] == '"' {
						s, ok := d.readString(singleString && d.depth == 1)
						if !ok {
							return false
						}
						*(*string)(v) = s
					} else if !d.null() {
						return false
					}
				case reflect.Int:
					n, ok := d.parseFastInt(maxFastIntDigits)
					if ok {
						*(*int)(v) = int(n)
					} else if !decodeInt[int](d, v) {
						return false
					}
				case reflect.Int64:
					n, ok := d.parseFastInt(18)
					if ok {
						*(*int64)(v) = n
					} else if !decodeInt[int64](d, v) {
						return false
					}
				case reflect.Float64:
					fv, ok := d.float64Fast()
					if ok {
						*(*float64)(v) = fv
					} else if !d.null() {
						return false
					}
				case reflect.Bool:
					if d.literal("true") {
						*(*bool)(v) = true
					} else if !d.literal("false") && !d.null() {
						return false
					}
				default:
					if !f.dec(d, v) {
						return false
					}
				}
			}
			d.skipSpace()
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

func (d *decoder) skipSpace() {
	if d.i < len(d.data) && d.data[d.i] <= ' ' {
		d.space()
	}
}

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
	d.skipSpace()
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

func specialDecode(w uint64) uint64 {
	return w&highs | (w-ones*0x20)&^w&highs | hasByte(w, '"') | hasByte(w, '\\')
}

// quoted consumes a string token and returns its contents without quotes.
func (d *decoder) quoted() (raw []byte, escaped, ascii, ok bool) {
	if d.i >= len(d.data) || d.data[d.i] != '"' {
		return nil, false, false, false
	}
	data := d.data
	start := d.i + 1
	ascii = true
	i := start
	for i < len(data) {
		if data[i] != '"' && len(data)-i >= 8 {
			mask := specialDecode(binary.LittleEndian.Uint64(data[i:]))
			if mask == 0 {
				i += 8
				continue
			}
			// Borrow can only flag extra bytes after the first match.
			i += bits.TrailingZeros64(mask) / 8
		} else if textByte[data[i]] {
			i++
			continue
		}
		c := data[i]
		switch {
		case c == '"':
			d.i = i + 1
			raw = data[start:i]
			return raw, escaped, ascii, ascii || utf8.Valid(raw)
		case c == '\\':
			escaped = true
			i += 2 // the escaped byte cannot end the string
			if i > len(data) {
				return nil, false, false, false
			}
		case c < ' ':
			return nil, false, false, false
		default:
			ascii = false
			i++
		}
	}
	return nil, false, false, false
}

var textByte = func() (t [256]bool) {
	for c := ' '; c < utf8.RuneSelf; c++ {
		t[c] = c != '"' && c != '\\'
	}
	return
}()

// key returns an object key without copying it.
func (d *decoder) key() ([]byte, bool) {
	raw, escaped, ascii, ok := d.quoted()
	if !ok || escaped || !ascii {
		return nil, false
	}
	return raw, true
}

func (d *decoder) string() (string, bool) { return d.readString(false) }

func (d *decoder) readString(single bool) (string, bool) {
	start := d.i
	raw, escaped, _, ok := d.quoted()
	if !ok {
		return "", false
	}
	if !escaped {
		if single {
			return string(raw), true
		}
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

const maxFastIntDigits = 9 + 9*int(^uint(0)>>63) // 18 on 64-bit, 9 on 32-bit

var pow10 = [16]float64{
	1, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7,
	1e8, 1e9, 1e10, 1e11, 1e12, 1e13, 1e14, 1e15,
}

func (d *decoder) parseFastInt(maxDigits int) (int64, bool) {
	data, i := d.data, d.i
	if i >= len(data) {
		return 0, false
	}
	negative := data[i] == '-'
	if negative {
		i++
		if i >= len(data) {
			return 0, false
		}
	}
	if data[i]-'0' > 9 {
		return 0, false
	}
	n := int64(data[i] - '0')
	i++
	if n != 0 {
		end := min(len(data), i+maxDigits-1)
		for i < end {
			digit := data[i] - '0'
			if digit > 9 {
				break
			}
			n = n*10 + int64(digit)
			i++
		}
	}
	if i < len(data) {
		next := data[i]
		if next-'0' <= 9 || next == '.' || next|0x20 == 'e' {
			return 0, false
		}
	}
	if negative {
		n = -n
	}
	d.i = i
	return n, true
}

// float64Fast parses common decimal numbers in one pass with exact rounding.
// Numbers with >15 digits or an exponent fall back to d.float(64).
func (d *decoder) float64Fast() (float64, bool) {
	data, i := d.data, d.i
	if i >= len(data) {
		return 0, false
	}
	neg := false
	if data[i] == '-' {
		neg = true
		i++
		if i >= len(data) {
			return 0, false
		}
	}
	c := data[i]
	var n uint64
	digits := 0
	if c == '0' {
		i++
		if i < len(data) && data[i]-'0' <= 9 {
			return 0, false
		}
	} else if c >= '1' && c <= '9' {
		n = uint64(c - '0')
		digits = 1
		i++
		for i < len(data) {
			d1 := data[i] - '0'
			if d1 > 9 {
				break
			}
			n = n*10 + uint64(d1)
			digits++
			i++
			if digits > 15 {
				return d.float(64)
			}
		}
	} else {
		return 0, false
	}
	frac := 0
	if i < len(data) && data[i] == '.' {
		i++
		fstart := i
		for i < len(data) {
			d1 := data[i] - '0'
			if d1 > 9 {
				break
			}
			n = n*10 + uint64(d1)
			digits++
			frac++
			i++
			if digits > 15 {
				return d.float(64)
			}
		}
		if i == fstart {
			return 0, false
		}
	}
	if i < len(data) && data[i]|0x20 == 'e' {
		return d.float(64)
	}
	d.i = i
	f := float64(n)
	if frac > 0 {
		f /= pow10[frac]
	}
	if neg {
		f = -f
	}
	return f, true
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
	if err != nil {
		d.i = start
		return 0, false
	}
	return f, true
}

// shortDecimal converts up to 15 digits without an exponent. The digits and
// the power of ten are both exact, so one division rounds correctly.
func shortDecimal(raw []byte) (float64, bool) {
	if len(raw) > 16 {
		return 0, false
	}
	n, scale, digits := int64(0), int64(1), raw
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
		n = n*10 + int64(c-'0')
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
		raw, escaped, _, ok := d.quoted()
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
			_, escaped, _, ok := d.quoted()
			// Let encoding/json validate escapes in ignored keys too.
			return ok && !escaped && d.colon() && d.skip()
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
