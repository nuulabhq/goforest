package forest

import (
	"fmt"
	"math"
	"net/mail"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
	"unsafe"
)

// Validatable can be implemented by any DTO struct for custom validation rules.
type Validatable interface {
	Validate() error
}

var (
	validatableType = reflect.TypeFor[Validatable]()
	timeType        = reflect.TypeFor[time.Time]()
	stringType      = reflect.TypeFor[string]()
)

// Validate inspects struct `validate:"..."` tags and calls Validate() if the
// value implements Validatable. Returns ValidationErrors on failure.
//
// Supported rules:
//   - required
//   - min=N, max=N (string length, slice/map length, or numeric value)
//   - gt=N, gte=N, lt=N, lte=N
//   - oneof=a b c
//   - email, url, uuid, alpha, alphanum, pattern=regexp
func Validate(v any) error {
	if v == nil {
		return nil
	}
	rv := reflect.ValueOf(v)
	entry := validatorFor(rv.Type())
	if entry.fast {
		if entry.sv != nil && !rv.IsNil() && !entry.sv.valid(rv.UnsafePointer()) {
			return validateSlow(v, rv, entry.validatable)
		}
		if !entry.validatable {
			return nil
		}
		return validateCustom(v, nil)
	}
	return validateSlow(v, rv, entry.validatable)
}

func validateSlow(v any, rv reflect.Value, hasCustom bool) error {
	run := validations.Get().(*validation)
	run.value(rv)
	errs := run.errs
	*run = validation{path: run.path[:0]}
	validations.Put(run)

	if hasCustom {
		return validateCustom(v, errs)
	}
	if len(errs) > 0 {
		return errs
	}
	return nil
}

func validateCustom(v any, errs ValidationErrors) error {
	if validatable, ok := v.(Validatable); ok {
		if err := validatable.Validate(); err != nil {
			if ve, ok := err.(ValidationErrors); ok {
				errs = append(errs, ve...)
			} else {
				errs = append(errs, FieldError{
					Field:   "_",
					Rule:    "custom",
					Message: err.Error(),
				})
			}
		}
	}
	if len(errs) > 0 {
		return errs
	}
	return nil
}

type ruleKind uint8

const (
	ruleUnknown ruleKind = iota
	ruleMin
	ruleMax
	ruleGT
	ruleGTE
	ruleLT
	ruleLTE
	ruleOneOf
	ruleEmail
	ruleURL
	ruleUUID
	ruleAlpha
	ruleAlphanum
	rulePattern
)

type validationRule struct {
	kind        ruleKind
	name, param string
	limit       float64
	allowed     []string
	pattern     *regexp.Regexp
}

type nestedKind uint8

const (
	nestedNone nestedKind = iota
	nestedStruct
	nestedStructPtr
	nestedStructSlice
	nestedStructPtrSlice
	nestedOther
)

type validationField struct {
	index      int
	offset     uintptr
	name       string
	kind       reflect.Kind
	exactStr   bool
	anonymous  bool
	nested     bool
	nestedKind nestedKind
	elemSize   uintptr
	nestedSV   *structValidator
	direct     bool
	required   bool
	rules      []validationRule
}

type fastKind uint8

const (
	fastGeneric fastKind = iota
	fastStringBounds
	fastIntBounds
	fastFloat64Bounds
	fastStructOnly
	fastStructSliceBounds
)

const (
	flagRequired uint8 = 1 << iota
	flagHasLo
	flagLoExcl
	flagHasHi
	flagHiExcl
)

type fastField struct {
	offset   uintptr
	kind     fastKind
	flags    uint8
	minBytes int // ceil(lo) for fastStringBounds when lo > 0
	lo       float64
	hi       float64
	elemSize uintptr
	nestedSV *structValidator
}

type structValidator struct {
	fields     []validationField
	fastFields []fastField
	allFast    bool
}

type rootValidator struct {
	sv          *structValidator
	fast        bool // true when rv is a pointer to a struct (or non-struct with no tag rules)
	validatable bool
}

// Cache immutable metadata by Go type, never by request values. Recursive DTOs
// are wired within a single build before publication into the cache.
var (
	validationCache sync.Map // map[reflect.Type]*structValidator
	rootCache       sync.Map // map[reflect.Type]rootValidator
)

func validatorFor(t reflect.Type) rootValidator {
	if v, ok := rootCache.Load(t); ok {
		return v.(rootValidator)
	}
	rv := rootValidator{validatable: t.Implements(validatableType)}
	switch t.Kind() {
	case reflect.Pointer:
		et := t.Elem()
		if et.Kind() == reflect.Struct {
			sv := structValidatorFor(et)
			if len(sv.fields) > 0 {
				rv.sv = sv
			}
			rv.fast = true
		} else if et.Kind() != reflect.Pointer && et.Kind() != reflect.Interface {
			rv.fast = true
		}
	case reflect.Struct:
		// Keep value-passed structs on validateSlow (non-addressable in reflect.Value).
	default:
		if t.Kind() != reflect.Interface {
			rv.fast = true
		}
	}
	actual, _ := rootCache.LoadOrStore(t, rv)
	return actual.(rootValidator)
}

func structValidatorFor(t reflect.Type) *structValidator {
	if v, ok := validationCache.Load(t); ok {
		return v.(*structValidator)
	}
	seen := map[reflect.Type]*structValidator{}
	done := map[reflect.Type]bool{}
	sv := buildStructValidator(t, seen, done)
	actual, _ := validationCache.LoadOrStore(t, sv)
	return actual.(*structValidator)
}

func buildStructValidator(t reflect.Type, seen map[reflect.Type]*structValidator, done map[reflect.Type]bool) *structValidator {
	if sv, ok := seen[t]; ok {
		return sv
	}
	if v, ok := validationCache.Load(t); ok {
		return v.(*structValidator)
	}
	sv := &structValidator{}
	seen[t] = sv
	var fields []validationField
	for i := range t.NumField() {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}
		f := validationField{
			index:     i,
			offset:    sf.Offset,
			kind:      sf.Type.Kind(),
			exactStr:  sf.Type == stringType,
			anonymous: sf.Anonymous,
		}
		var target reflect.Type
		switch f.kind {
		case reflect.Struct:
			if sf.Type != timeType {
				f.nested = true
				f.nestedKind = nestedStruct
				target = sf.Type
				f.nestedSV = buildStructValidator(target, seen, done)
			}
		case reflect.Pointer:
			f.nested = true
			et := sf.Type.Elem()
			if et.Kind() == reflect.Struct && et != timeType {
				f.nestedKind = nestedStructPtr
				target = et
				f.nestedSV = buildStructValidator(target, seen, done)
			} else if et.Kind() == reflect.Pointer || et.Kind() == reflect.Slice || et.Kind() == reflect.Struct {
				f.nestedKind = nestedOther
			}
		case reflect.Slice:
			et := sf.Type.Elem()
			switch et.Kind() {
			case reflect.Struct:
				f.nested = true
				if et != timeType {
					f.nestedKind = nestedStructSlice
					f.elemSize = et.Size()
					target = et
					f.nestedSV = buildStructValidator(target, seen, done)
				}
			case reflect.Pointer:
				f.nested = true
				if et.Elem().Kind() == reflect.Struct && et.Elem() != timeType {
					f.nestedKind = nestedStructPtrSlice
					f.elemSize = et.Size()
					target = et.Elem()
					f.nestedSV = buildStructValidator(target, seen, done)
				} else {
					f.nestedKind = nestedOther
				}
			}
		}
		tag := sf.Tag.Get("validate")
		if tag != "" && tag != "-" {
			f.parseRules(tag)
		}
		if !f.nested && !f.required && len(f.rules) == 0 {
			continue
		}
		if !f.required && len(f.rules) == 0 && target != nil && done[target] && len(f.nestedSV.fields) == 0 {
			continue
		}
		f.direct = canValidateDirect(&f)
		f.name = fieldDisplayName(sf)
		fields = append(fields, f)
	}
	sv.fields = fields
	sv.buildFast()
	done[t] = true
	return sv
}

func (sv *structValidator) buildFast() {
	if len(sv.fields) == 0 {
		sv.allFast = true
		return
	}
	fast := make([]fastField, len(sv.fields))
	allFast := true
	for i := range sv.fields {
		f := &sv.fields[i]
		ff := fastField{offset: f.offset, elemSize: f.elemSize, nestedSV: f.nestedSV}
		if f.required {
			ff.flags |= flagRequired
		}
		if !f.direct {
			allFast = false
			fast[i] = ff
			continue
		}
		if !f.required && len(f.rules) == 0 && f.nestedKind == nestedStruct {
			ff.kind = fastStructOnly
			fast[i] = ff
			continue
		}
		boundsOK := true
		for j := range f.rules {
			r := &f.rules[j]
			if math.IsNaN(r.limit) {
				boundsOK = false
				break
			}
			switch r.kind {
			case ruleMin, ruleGTE:
				if ff.flags&flagHasLo == 0 || r.limit > ff.lo {
					ff.lo = r.limit
					ff.flags = (ff.flags | flagHasLo) &^ flagLoExcl
				}
			case ruleGT:
				if ff.flags&flagHasLo == 0 || r.limit > ff.lo || (r.limit == ff.lo && ff.flags&flagLoExcl == 0) {
					ff.lo = r.limit
					ff.flags |= flagHasLo | flagLoExcl
				}
			case ruleMax, ruleLTE:
				if ff.flags&flagHasHi == 0 || r.limit < ff.hi {
					ff.hi = r.limit
					ff.flags = (ff.flags | flagHasHi) &^ flagHiExcl
				}
			case ruleLT:
				if ff.flags&flagHasHi == 0 || r.limit < ff.hi || (r.limit == ff.hi && ff.flags&flagHiExcl == 0) {
					ff.hi = r.limit
					ff.flags |= flagHasHi | flagHiExcl
				}
			default:
				boundsOK = false
			}
			if !boundsOK {
				break
			}
		}
		if boundsOK {
			switch {
			case f.kind == reflect.String && f.nestedKind == nestedNone:
				// Only min/max apply to strings in validate.go; gt/gte/lt/lte are no-ops on strings.
				hasCompare := false
				for j := range f.rules {
					if k := f.rules[j].kind; k != ruleMin && k != ruleMax {
						hasCompare = true
						break
					}
				}
				if !hasCompare && (ff.flags&flagHasLo == 0 || ff.lo < 1e9) {
					ff.kind = fastStringBounds
					if ff.flags&flagHasLo != 0 && ff.lo > 0 {
						ff.minBytes = int(math.Ceil(ff.lo))
					}
				}
			case f.kind == reflect.Int && f.nestedKind == nestedNone:
				ff.kind = fastIntBounds
			case f.kind == reflect.Float64 && f.nestedKind == nestedNone:
				ff.kind = fastFloat64Bounds
			case f.kind == reflect.Slice && f.nestedKind == nestedStructSlice:
				ff.kind = fastStructSliceBounds
			}
		}
		fast[i] = ff
	}
	sv.fastFields = fast
	sv.allFast = allFast
}

func canValidateDirect(f *validationField) bool {
	if f.nestedKind == nestedOther {
		return false
	}
	if !f.required && len(f.rules) == 0 {
		return true
	}
	switch f.kind {
	case reflect.String:
		for i := range f.rules {
			if f.rules[i].kind == ruleOneOf && !f.exactStr {
				return false
			}
		}
		return true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		for i := range f.rules {
			if f.rules[i].kind == ruleOneOf {
				return false
			}
		}
		return true
	case reflect.Slice:
		for i := range f.rules {
			k := f.rules[i].kind
			if k != ruleMin && k != ruleMax {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func (f *validationField) parseRules(tag string) {
	for raw := range strings.SplitSeq(tag, ",") {
		rule := strings.TrimSpace(raw)
		switch rule {
		case "required":
			f.required = true
			continue
		case "", "omitempty":
			continue
		}
		name, param, _ := strings.Cut(rule, "=")
		r := validationRule{name: name, param: param}
		switch name {
		case "min":
			limit, err := strconv.ParseFloat(param, 64)
			if err != nil {
				continue
			}
			r.kind, r.limit = ruleMin, limit
		case "max":
			limit, err := strconv.ParseFloat(param, 64)
			if err != nil {
				continue
			}
			r.kind, r.limit = ruleMax, limit
		case "gt":
			limit, err := strconv.ParseFloat(param, 64)
			if err != nil {
				continue
			}
			r.kind, r.limit = ruleGT, limit
		case "gte":
			limit, err := strconv.ParseFloat(param, 64)
			if err != nil {
				continue
			}
			r.kind, r.limit = ruleGTE, limit
		case "lt":
			limit, err := strconv.ParseFloat(param, 64)
			if err != nil {
				continue
			}
			r.kind, r.limit = ruleLT, limit
		case "lte":
			limit, err := strconv.ParseFloat(param, 64)
			if err != nil {
				continue
			}
			r.kind, r.limit = ruleLTE, limit
		case "oneof":
			r.kind, r.allowed = ruleOneOf, strings.Fields(param)
		case "email":
			r.kind = ruleEmail
		case "url":
			r.kind = ruleURL
		case "uuid":
			r.kind = ruleUUID
		case "alpha":
			r.kind = ruleAlpha
		case "alphanum":
			r.kind = ruleAlphanum
		case "pattern":
			if param == "" {
				continue
			}
			re, err := regexp.Compile(param)
			if err != nil {
				continue
			}
			r.kind, r.pattern = rulePattern, re
		}
		f.rules = append(f.rules, r)
	}
}

type rawSliceHeader struct {
	data unsafe.Pointer
	len  int
	cap  int
}

func (sv *structValidator) valid(p unsafe.Pointer) bool {
	if !sv.allFast {
		return false
	}
	fast := sv.fastFields
	for i := range fast {
		ff := &fast[i]
		fp := unsafe.Add(p, ff.offset)
		switch ff.kind {
		case fastStringBounds:
			s := *(*string)(fp)
			if len(s) == 0 {
				if ff.flags&flagRequired != 0 {
					return false
				}
				continue
			}
			if s[0] <= ' ' || s[0] >= utf8.RuneSelf {
				if isBlank(s) {
					if ff.flags&flagRequired != 0 {
						return false
					}
					continue
				}
			}
			if ff.flags&flagHasLo != 0 {
				if len(s) < ff.minBytes {
					return false
				}
				if ff.minBytes > 0 && len(s) < ff.minBytes*4 {
					ascii := true
					for k := range ff.minBytes {
						if s[k] >= utf8.RuneSelf {
							ascii = false
							break
						}
					}
					if !ascii && float64(utf8.RuneCountInString(s)) < ff.lo {
						return false
					}
				}
			}
			if ff.flags&flagHasHi != 0 && float64(len(s)) > ff.hi {
				if runeCountAbove(s, ff.hi) {
					return false
				}
			}
		case fastIntBounds:
			v := *(*int)(fp)
			if v == 0 {
				if ff.flags&flagRequired != 0 {
					return false
				}
				continue
			}
			num := float64(v)
			if ff.flags&flagHasLo != 0 {
				if ff.flags&flagLoExcl != 0 {
					if !(num > ff.lo) {
						return false
					}
				} else if num < ff.lo {
					return false
				}
			}
			if ff.flags&flagHasHi != 0 {
				if ff.flags&flagHiExcl != 0 {
					if !(num < ff.hi) {
						return false
					}
				} else if num > ff.hi {
					return false
				}
			}
		case fastFloat64Bounds:
			num := *(*float64)(fp)
			if num == 0 {
				if ff.flags&flagRequired != 0 {
					return false
				}
				continue
			}
			if num != num {
				return false
			}
			if ff.flags&flagHasLo != 0 {
				if ff.flags&flagLoExcl != 0 {
					if !(num > ff.lo) {
						return false
					}
				} else if num < ff.lo {
					return false
				}
			}
			if ff.flags&flagHasHi != 0 {
				if ff.flags&flagHiExcl != 0 {
					if !(num < ff.hi) {
						return false
					}
				} else if num > ff.hi {
					return false
				}
			}
		case fastStructOnly:
			if len(ff.nestedSV.fields) != 0 && !ff.nestedSV.valid(fp) {
				return false
			}
		case fastStructSliceBounds:
			h := (*rawSliceHeader)(fp)
			if h.len == 0 {
				if ff.flags&flagRequired != 0 {
					return false
				}
				continue
			}
			fn := float64(h.len)
			if ff.flags&flagHasLo != 0 && fn < ff.lo {
				return false
			}
			if ff.flags&flagHasHi != 0 && fn > ff.hi {
				return false
			}
			if len(ff.nestedSV.fields) != 0 {
				for j := range h.len {
					if !ff.nestedSV.valid(unsafe.Add(h.data, uintptr(j)*ff.elemSize)) {
						return false
					}
				}
			}
		default:
			f := &sv.fields[i]
			if f.required || len(f.rules) != 0 {
				if !f.validValue(fp) {
					return false
				}
			}
			switch f.nestedKind {
			case nestedStruct:
				if len(f.nestedSV.fields) != 0 && !f.nestedSV.valid(fp) {
					return false
				}
			case nestedStructPtr:
				if ptr := *(*unsafe.Pointer)(fp); ptr != nil && len(f.nestedSV.fields) != 0 {
					if !f.nestedSV.valid(ptr) {
						return false
					}
				}
			case nestedStructSlice:
				if len(f.nestedSV.fields) != 0 {
					h := (*rawSliceHeader)(fp)
					for j := range h.len {
						if !f.nestedSV.valid(unsafe.Add(h.data, uintptr(j)*f.elemSize)) {
							return false
						}
					}
				}
			case nestedStructPtrSlice:
				if len(f.nestedSV.fields) != 0 {
					h := (*rawSliceHeader)(fp)
					for j := range h.len {
						if ptr := *(*unsafe.Pointer)(unsafe.Add(h.data, uintptr(j)*f.elemSize)); ptr != nil {
							if !f.nestedSV.valid(ptr) {
								return false
							}
						}
					}
				}
			}
		}
	}
	return true
}

func (f *validationField) validValue(fp unsafe.Pointer) bool {
	switch f.kind {
	case reflect.String:
		s := *(*string)(fp)
		if isBlank(s) {
			return !f.required
		}
		for i := range f.rules {
			r := &f.rules[i]
			switch r.kind {
			case ruleMin:
				if runeCountBelow(s, r.limit) {
					return false
				}
			case ruleMax:
				if runeCountAbove(s, r.limit) {
					return false
				}
			case ruleOneOf:
				if !slices.Contains(r.allowed, s) {
					return false
				}
			case ruleEmail:
				if !validEmail(s) {
					return false
				}
			case ruleURL:
				if !validURL(s) {
					return false
				}
			case ruleUUID:
				if !validUUID(s) {
					return false
				}
			case ruleAlpha:
				if !validAlpha(s) {
					return false
				}
			case ruleAlphanum:
				if !validAlphanum(s) {
					return false
				}
			case rulePattern:
				if !r.pattern.MatchString(s) {
					return false
				}
			}
		}
		return true
	case reflect.Slice:
		n := (*rawSliceHeader)(fp).len
		if n == 0 {
			return !f.required
		}
		fn := float64(n)
		for i := range f.rules {
			r := &f.rules[i]
			switch r.kind {
			case ruleMin:
				if fn < r.limit {
					return false
				}
			case ruleMax:
				if fn > r.limit {
					return false
				}
			}
		}
		return true
	default:
		var num float64
		var zero bool
		switch f.kind {
		case reflect.Int:
			v := *(*int)(fp)
			zero, num = v == 0, float64(v)
		case reflect.Int64:
			v := *(*int64)(fp)
			zero, num = v == 0, float64(v)
		case reflect.Float64:
			v := *(*float64)(fp)
			zero, num = v == 0, v
		case reflect.Int32:
			v := *(*int32)(fp)
			zero, num = v == 0, float64(v)
		case reflect.Int16:
			v := *(*int16)(fp)
			zero, num = v == 0, float64(v)
		case reflect.Int8:
			v := *(*int8)(fp)
			zero, num = v == 0, float64(v)
		case reflect.Uint:
			v := *(*uint)(fp)
			zero, num = v == 0, float64(v)
		case reflect.Uint64:
			v := *(*uint64)(fp)
			zero, num = v == 0, float64(v)
		case reflect.Uint32:
			v := *(*uint32)(fp)
			zero, num = v == 0, float64(v)
		case reflect.Uint16:
			v := *(*uint16)(fp)
			zero, num = v == 0, float64(v)
		case reflect.Uint8:
			v := *(*uint8)(fp)
			zero, num = v == 0, float64(v)
		case reflect.Float32:
			v := *(*float32)(fp)
			zero, num = v == 0, float64(v)
		default:
			return false
		}
		if zero {
			return !f.required
		}
		for i := range f.rules {
			r := &f.rules[i]
			switch r.kind {
			case ruleMin:
				if num < r.limit {
					return false
				}
			case ruleMax:
				if num > r.limit {
					return false
				}
			case ruleGT:
				if !(num > r.limit) {
					return false
				}
			case ruleGTE:
				if !(num >= r.limit) {
					return false
				}
			case ruleLT:
				if !(num < r.limit) {
					return false
				}
			case ruleLTE:
				if !(num <= r.limit) {
					return false
				}
			}
		}
		return true
	}
}

// validation walks one value. Valid requests never need the names of their
// fields, so path is formatted only for an error.
type validation struct {
	errs ValidationErrors
	path []pathStep
}

// pathStep is a field, or an index into the preceding field if name is empty.
type pathStep struct {
	name  string
	index int
}

var validations = sync.Pool{New: func() any { return &validation{path: make([]pathStep, 0, 8)} }}

func (v *validation) push(name string, index int) { v.path = append(v.path, pathStep{name, index}) }
func (v *validation) pop()                        { v.path = v.path[:len(v.path)-1] }

func (v *validation) fail(rule, format string, args ...any) {
	var b strings.Builder
	for i, step := range v.path {
		if step.name == "" {
			fmt.Fprintf(&b, "[%d]", step.index)
			continue
		}
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(step.name)
	}
	name := b.String()
	v.errs = append(v.errs, FieldError{Field: name, Rule: rule, Message: name + " " + fmt.Sprintf(format, args...)})
}

func (v *validation) value(rv reflect.Value) {
	if !rv.IsValid() {
		return
	}
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return
	}
	v.fields(rv, structValidatorFor(rv.Type()).fields)
}

func (v *validation) fields(rv reflect.Value, fields []validationField) {
	for i := range fields {
		f := &fields[i]
		fv := rv.Field(f.index)
		v.push(f.name, 0)
		if f.required || len(f.rules) != 0 {
			v.apply(f, fv)
		}
		if f.nested {
			v.nested(f, fv)
		}
		v.pop()
	}
}

// nested checks structs and slices of structs, except time.Time.
func (v *validation) nested(f *validationField, rv reflect.Value) {
	for rv.Kind() == reflect.Pointer && !rv.IsNil() {
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.Struct:
		if f.anonymous {
			v.pop()
			v.value(rv)
			v.push(f.name, 0)
			return
		}
		v.value(rv)
	case reflect.Slice:
		// All non-nil elements in a slice of structs or pointers to
		// structs share the same metadata. Resolve it once per slice.
		var fields []validationField
		for i := range rv.Len() {
			elem := rv.Index(i)
			for elem.Kind() == reflect.Pointer && !elem.IsNil() {
				elem = elem.Elem()
			}
			if elem.Kind() == reflect.Struct {
				if fields == nil {
					fields = structValidatorFor(elem.Type()).fields
					if len(fields) == 0 {
						return
					}
				}
				v.push("", i)
				v.fields(elem, fields)
				v.pop()
			}
		}
	}
}

func fieldDisplayName(sf reflect.StructField) string {
	for _, key := range []string{"json", "query", "path", "header"} {
		if tag := sf.Tag.Get(key); tag != "" && tag != "-" {
			name, _, _ := strings.Cut(tag, ",")
			if name != "" {
				return name
			}
		}
	}
	return sf.Name
}

func (v *validation) apply(f *validationField, fv reflect.Value) {
	if isZeroValue(fv) {
		if f.required {
			v.fail("required", "is required")
		}
		return
	}

	// Dereference pointer for rule checks
	val := fv
	for val.Kind() == reflect.Pointer {
		if val.IsNil() {
			return
		}
		val = val.Elem()
	}

	for i := range f.rules {
		r := &f.rules[i]
		switch r.kind {
		case ruleMin, ruleMax:
			v.checkMinMax(r, val)
		case ruleGT, ruleGTE, ruleLT, ruleLTE:
			v.checkCompare(r, val)
		case ruleOneOf:
			var str string
			if val.Type() == stringType {
				str = val.String()
			} else {
				str = fmt.Sprint(val.Interface())
			}
			if !slices.Contains(r.allowed, str) {
				v.fail("oneof", "must be one of [%s]", strings.Join(r.allowed, ", "))
			}
		case ruleEmail:
			if val.Kind() == reflect.String && !validEmail(val.String()) {
				v.fail("email", "must be a valid email address")
			}
		case ruleURL:
			if val.Kind() == reflect.String && !validURL(val.String()) {
				v.fail("url", "must be a valid URL")
			}
		case ruleUUID:
			if val.Kind() == reflect.String && !validUUID(val.String()) {
				v.fail("uuid", "must be a valid UUID")
			}
		case ruleAlpha:
			if val.Kind() == reflect.String && !validAlpha(val.String()) {
				v.fail("alpha", "must contain only letters")
			}
		case ruleAlphanum:
			if val.Kind() == reflect.String && !validAlphanum(val.String()) {
				v.fail("alphanum", "must contain only letters and digits")
			}
		case rulePattern:
			if val.Kind() == reflect.String && !r.pattern.MatchString(val.String()) {
				v.fail("pattern", "does not match required pattern")
			}
		}
	}
}

func validEmail(s string) bool {
	if plainEmail(s) {
		return true
	}
	addr, err := mail.ParseAddress(s)
	if err != nil {
		return false
	}
	_, domain, ok := strings.Cut(addr.Address, "@")
	return ok && strings.Contains(domain, ".")
}

func validURL(s string) bool {
	u, err := url.ParseRequestURI(s)
	return err == nil && u.Scheme != "" && u.Host != ""
}

func validUUID(s string) bool {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	for i := range 36 {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func validAlpha(s string) bool {
	for _, ch := range s {
		if !unicode.IsLetter(ch) {
			return false
		}
	}
	return true
}

func validAlphanum(s string) bool {
	for _, ch := range s {
		if !unicode.IsLetter(ch) && !unicode.IsDigit(ch) {
			return false
		}
	}
	return true
}

// isBlank reports whether strings.TrimSpace(s) == "" without scanning typical
// non-blank strings past their first byte.
func isBlank(s string) bool {
	if len(s) == 0 {
		return true
	}
	if s[0] > ' ' && s[0] < utf8.RuneSelf {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if c >= utf8.RuneSelf {
			return strings.TrimSpace(s[i:]) == ""
		}
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' && c != '\v' && c != '\f' {
			return false
		}
	}
	return true
}

// plainEmail accepts the usual form of an address: letters, digits and a few
// marks, separated by single dots, with a dotted domain. net/mail accepts all
// of these. It decides about every other string.
func plainEmail(s string) bool {
	dots, start, domain := 0, 0, false
	for i := range len(s) {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-':
		case c == '_' || c == '+':
			if domain {
				return false
			}
		case c == '.' && i > start:
			dots, start = dots+1, i+1
		case c == '@' && i > start && !domain:
			dots, start, domain = 0, i+1, true
		default:
			return false
		}
	}
	return domain && dots > 0 && start < len(s)
}

func isZeroValue(rv reflect.Value) bool {
	if !rv.IsValid() {
		return true
	}
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface:
		return rv.IsNil()
	case reflect.Slice, reflect.Map:
		return rv.Len() == 0
	case reflect.String:
		return isBlank(rv.String())
	default:
		return rv.IsZero()
	}
}

func (v *validation) checkMinMax(r *validationRule, val reflect.Value) {
	rule, limit, param := r.name, r.limit, r.param
	isMin := r.kind == ruleMin
	switch val.Kind() {
	case reflect.String:
		if isMin {
			if runeCountBelow(val.String(), limit) {
				v.fail(rule, "must be at least %s characters", param)
			}
		} else if runeCountAbove(val.String(), limit) {
			v.fail(rule, "must be at most %s characters", param)
		}
	case reflect.Slice, reflect.Map, reflect.Array:
		n := float64(val.Len())
		if isMin && n < limit {
			v.fail(rule, "must have at least %s items", param)
		} else if !isMin && n > limit {
			v.fail(rule, "must have at most %s items", param)
		}
	default:
		num, ok := asFloat(val)
		if !ok {
			return
		}
		if isMin && num < limit {
			v.fail(rule, "must be at least %s", param)
		} else if !isMin && num > limit {
			v.fail(rule, "must be at most %s", param)
		}
	}
}

// runeCountBelow reports whether utf8.RuneCountInString(s) < limit.
func runeCountBelow(s string, limit float64) bool {
	if !(limit > 0) {
		return false
	}
	if float64(len(s)) < limit {
		return true
	}
	if float64(len(s))/4 >= limit {
		return false
	}
	need := int(math.Ceil(limit))
	if need <= len(s) {
		ascii := true
		for i := range need {
			if s[i] >= utf8.RuneSelf {
				ascii = false
				break
			}
		}
		if ascii {
			return false
		}
	}
	return float64(utf8.RuneCountInString(s)) < limit
}

// runeCountAbove reports whether utf8.RuneCountInString(s) > limit.
func runeCountAbove(s string, limit float64) bool {
	if !(float64(len(s)) > limit) {
		return false
	}
	if float64(len(s))/4 > limit {
		return true
	}
	return float64(utf8.RuneCountInString(s)) > limit
}

func (v *validation) checkCompare(r *validationRule, val reflect.Value) {
	op, limit, param := r.name, r.limit, r.param
	num, ok := asFloat(val)
	if !ok {
		return
	}
	failed := false
	switch r.kind {
	case ruleGT:
		failed = !(num > limit)
	case ruleGTE:
		failed = !(num >= limit)
	case ruleLT:
		failed = !(num < limit)
	case ruleLTE:
		failed = !(num <= limit)
	}
	if failed {
		v.fail(op, "must satisfy %s %s", op, param)
	}
}

func asFloat(v reflect.Value) (float64, bool) {
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(v.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(v.Uint()), true
	case reflect.Float32, reflect.Float64:
		return v.Float(), true
	default:
		return 0, false
	}
}
