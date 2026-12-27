package forest

import (
	"fmt"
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
)

// Validatable can be implemented by any DTO struct for custom validation rules.
type Validatable interface {
	Validate() error
}

var uuidRegex = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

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
	run := validations.Get().(*validation)
	run.value(reflect.ValueOf(v))
	errs := run.errs
	*run = validation{path: run.path[:0]}
	validations.Put(run)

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

type validationRule struct {
	name, param string
	limit       float64
	allowed     []string
	pattern     *regexp.Regexp
}

type validationField struct {
	index     int
	name      string
	anonymous bool
	nested    bool
	required  bool
	rules     []validationRule
}

// Cache immutable metadata by Go type, never by request values. Nested types
// are looked up only when visited, so self-referential DTOs can be compiled.
var validationCache sync.Map // map[reflect.Type][]validationField

func validationFields(t reflect.Type) []validationField {
	if fields, ok := validationCache.Load(t); ok {
		return fields.([]validationField)
	}
	var fields []validationField
	for i := range t.NumField() {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}
		f := validationField{index: i, anonymous: sf.Anonymous}
		switch sf.Type.Kind() {
		case reflect.Struct:
			f.nested = sf.Type != reflect.TypeFor[time.Time]()
		case reflect.Pointer:
			f.nested = true
		case reflect.Slice:
			kind := sf.Type.Elem().Kind()
			f.nested = kind == reflect.Pointer || kind == reflect.Struct
		}
		tag := sf.Tag.Get("validate")
		if tag != "" && tag != "-" {
			f.parseRules(tag)
		}
		if !f.nested && !f.required && len(f.rules) == 0 {
			continue
		}
		f.name = fieldDisplayName(sf)
		fields = append(fields, f)
	}
	actual, _ := validationCache.LoadOrStore(t, fields)
	return actual.([]validationField)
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
		case "min", "max", "gt", "gte", "lt", "lte":
			limit, err := strconv.ParseFloat(param, 64)
			if err != nil {
				continue
			}
			r.limit = limit
		case "oneof":
			r.allowed = strings.Fields(param)
		case "pattern":
			if param == "" {
				continue
			}
			re, err := regexp.Compile(param)
			if err != nil {
				continue
			}
			r.pattern = re
		}
		f.rules = append(f.rules, r)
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
	fields := validationFields(rv.Type())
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
		for i := range rv.Len() {
			elem := rv.Index(i)
			for elem.Kind() == reflect.Pointer && !elem.IsNil() {
				elem = elem.Elem()
			}
			if elem.Kind() == reflect.Struct {
				v.push("", i)
				v.value(elem)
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
		switch r.name {
		case "min", "max":
			v.checkMinMax(r, val)
		case "gt", "gte", "lt", "lte":
			v.checkCompare(r, val)
		case "oneof":
			var str string
			if val.Type() == reflect.TypeFor[string]() {
				str = val.String()
			} else {
				str = fmt.Sprint(val.Interface())
			}
			if !slices.Contains(r.allowed, str) {
				v.fail("oneof", "must be one of [%s]", strings.Join(r.allowed, ", "))
			}
		case "email":
			if val.Kind() == reflect.String && !plainEmail(val.String()) {
				addr, err := mail.ParseAddress(val.String())
				if err != nil || !strings.Contains(addr.Address, "@") || !strings.Contains(strings.SplitN(addr.Address, "@", 2)[1], ".") {
					v.fail("email", "must be a valid email address")
				}
			}
		case "url":
			if val.Kind() == reflect.String {
				u, err := url.ParseRequestURI(val.String())
				if err != nil || u.Scheme == "" || u.Host == "" {
					v.fail("url", "must be a valid URL")
				}
			}
		case "uuid":
			if val.Kind() == reflect.String && !uuidRegex.MatchString(val.String()) {
				v.fail("uuid", "must be a valid UUID")
			}
		case "alpha":
			if val.Kind() == reflect.String {
				for _, ch := range val.String() {
					if !unicode.IsLetter(ch) {
						v.fail("alpha", "must contain only letters")
						break
					}
				}
			}
		case "alphanum":
			if val.Kind() == reflect.String {
				for _, ch := range val.String() {
					if !unicode.IsLetter(ch) && !unicode.IsDigit(ch) {
						v.fail("alphanum", "must contain only letters and digits")
						break
					}
				}
			}
		case "pattern":
			if val.Kind() == reflect.String && !r.pattern.MatchString(val.String()) {
				v.fail("pattern", "does not match required pattern")
			}
		}
	}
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
		return strings.TrimSpace(rv.String()) == ""
	default:
		return rv.IsZero()
	}
}

func (v *validation) checkMinMax(r *validationRule, val reflect.Value) {
	rule, limit, param := r.name, r.limit, r.param
	isMin := rule == "min"
	switch val.Kind() {
	case reflect.String:
		n := lengthNear(val.String(), limit)
		if isMin && n < limit {
			v.fail(rule, "must be at least %s characters", param)
		} else if !isMin && n > limit {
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

// lengthNear returns the number of characters in s, or a value on the same side
// of limit when the byte length decides it. A character takes one to four bytes.
func lengthNear(s string, limit float64) float64 {
	n := float64(len(s))
	switch {
	case n < limit:
		return n
	case n/4 > limit:
		return n / 4
	}
	return float64(utf8.RuneCountInString(s))
}

func (v *validation) checkCompare(r *validationRule, val reflect.Value) {
	op, limit, param := r.name, r.limit, r.param
	num, ok := asFloat(val)
	if !ok {
		return
	}
	failed := false
	switch op {
	case "gt":
		failed = !(num > limit)
	case "gte":
		failed = !(num >= limit)
	case "lt":
		failed = !(num < limit)
	case "lte":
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
