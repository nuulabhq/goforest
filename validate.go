package forest

import (
	"fmt"
	"net/mail"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode"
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
//   - email, url, uuid, alpha, alphanum
func Validate(v any) error {
	if v == nil {
		return nil
	}
	var errs ValidationErrors
	validateValue(reflect.ValueOf(v), "", &errs)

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

func validateValue(rv reflect.Value, prefix string, errs *ValidationErrors) {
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
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		sf := rt.Field(i)
		if !sf.IsExported() {
			continue
		}
		fv := rv.Field(i)
		fieldName := fieldDisplayName(sf)
		if prefix != "" {
			fieldName = prefix + "." + fieldName
		}

		tag := sf.Tag.Get("validate")
		if tag != "" && tag != "-" {
			applyRules(fieldName, fv, tag, errs)
		}

		// Recurse into nested structs and slices of structs (skip time.Time)
		ft := sf.Type
		if ft.PkgPath() == "time" && ft.Name() == "Time" {
			continue
		}
		actual := fv
		for actual.Kind() == reflect.Pointer && !actual.IsNil() {
			actual = actual.Elem()
		}
		switch actual.Kind() {
		case reflect.Struct:
			if sf.Anonymous {
				validateValue(actual, prefix, errs)
			} else {
				validateValue(actual, fieldName, errs)
			}
		case reflect.Slice:
			for idx := 0; idx < actual.Len(); idx++ {
				elem := actual.Index(idx)
				for elem.Kind() == reflect.Pointer && !elem.IsNil() {
					elem = elem.Elem()
				}
				if elem.Kind() == reflect.Struct {
					validateValue(elem, fmt.Sprintf("%s[%d]", fieldName, idx), errs)
				}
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

func applyRules(field string, fv reflect.Value, tag string, errs *ValidationErrors) {
	rules := strings.Split(tag, ",")
	isRequired := false
	for _, r := range rules {
		if strings.TrimSpace(r) == "required" {
			isRequired = true
			break
		}
	}

	if isZeroValue(fv) {
		if isRequired {
			*errs = append(*errs, FieldError{
				Field:   field,
				Rule:    "required",
				Message: fmt.Sprintf("%s is required", field),
			})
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

	for _, raw := range rules {
		rule := strings.TrimSpace(raw)
		if rule == "" || rule == "required" || rule == "omitempty" {
			continue
		}
		name, param, _ := strings.Cut(rule, "=")
		switch name {
		case "min":
			checkMinMax(field, val, param, true, errs)
		case "max":
			checkMinMax(field, val, param, false, errs)
		case "gt":
			checkCompare(field, val, param, "gt", errs)
		case "gte":
			checkCompare(field, val, param, "gte", errs)
		case "lt":
			checkCompare(field, val, param, "lt", errs)
		case "lte":
			checkCompare(field, val, param, "lte", errs)
		case "oneof":
			allowed := strings.Fields(param)
			str := fmt.Sprint(val.Interface())
			found := false
			for _, a := range allowed {
				if str == a {
					found = true
					break
				}
			}
			if !found {
				*errs = append(*errs, FieldError{
					Field:   field,
					Rule:    "oneof",
					Message: fmt.Sprintf("%s must be one of [%s]", field, strings.Join(allowed, ", ")),
				})
			}
		case "email":
			if val.Kind() == reflect.String {
				addr, err := mail.ParseAddress(val.String())
				if err != nil || !strings.Contains(addr.Address, "@") || !strings.Contains(strings.SplitN(addr.Address, "@", 2)[1], ".") {
					*errs = append(*errs, FieldError{
						Field:   field,
						Rule:    "email",
						Message: fmt.Sprintf("%s must be a valid email address", field),
					})
				}
			}
		case "url":
			if val.Kind() == reflect.String {
				u, err := url.ParseRequestURI(val.String())
				if err != nil || u.Scheme == "" || u.Host == "" {
					*errs = append(*errs, FieldError{
						Field:   field,
						Rule:    "url",
						Message: fmt.Sprintf("%s must be a valid URL", field),
					})
				}
			}
		case "uuid":
			if val.Kind() == reflect.String && !uuidRegex.MatchString(val.String()) {
				*errs = append(*errs, FieldError{
					Field:   field,
					Rule:    "uuid",
					Message: fmt.Sprintf("%s must be a valid UUID", field),
				})
			}
		case "alpha":
			if val.Kind() == reflect.String {
				for _, ch := range val.String() {
					if !unicode.IsLetter(ch) {
						*errs = append(*errs, FieldError{
							Field:   field,
							Rule:    "alpha",
							Message: fmt.Sprintf("%s must contain only letters", field),
						})
						break
					}
				}
			}
		case "alphanum":
			if val.Kind() == reflect.String {
				for _, ch := range val.String() {
					if !unicode.IsLetter(ch) && !unicode.IsDigit(ch) {
						*errs = append(*errs, FieldError{
							Field:   field,
							Rule:    "alphanum",
							Message: fmt.Sprintf("%s must contain only letters and digits", field),
						})
						break
					}
				}
			}
		case "pattern":
			if val.Kind() == reflect.String && param != "" {
				if re, err := regexp.Compile(param); err == nil && !re.MatchString(val.String()) {
					*errs = append(*errs, FieldError{
						Field:   field,
						Rule:    "pattern",
						Message: fmt.Sprintf("%s does not match required pattern", field),
					})
				}
			}
		}
	}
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

func checkMinMax(field string, val reflect.Value, param string, isMin bool, errs *ValidationErrors) {
	limit, err := strconv.ParseFloat(param, 64)
	if err != nil {
		return
	}
	rule := "min"
	if !isMin {
		rule = "max"
	}
	switch val.Kind() {
	case reflect.String:
		n := float64(len([]rune(val.String())))
		if isMin && n < limit {
			*errs = append(*errs, FieldError{Field: field, Rule: rule, Message: fmt.Sprintf("%s must be at least %s characters", field, param)})
		} else if !isMin && n > limit {
			*errs = append(*errs, FieldError{Field: field, Rule: rule, Message: fmt.Sprintf("%s must be at most %s characters", field, param)})
		}
	case reflect.Slice, reflect.Map, reflect.Array:
		n := float64(val.Len())
		if isMin && n < limit {
			*errs = append(*errs, FieldError{Field: field, Rule: rule, Message: fmt.Sprintf("%s must have at least %s items", field, param)})
		} else if !isMin && n > limit {
			*errs = append(*errs, FieldError{Field: field, Rule: rule, Message: fmt.Sprintf("%s must have at most %s items", field, param)})
		}
	default:
		num, ok := asFloat(val)
		if !ok {
			return
		}
		if isMin && num < limit {
			*errs = append(*errs, FieldError{Field: field, Rule: rule, Message: fmt.Sprintf("%s must be at least %s", field, param)})
		} else if !isMin && num > limit {
			*errs = append(*errs, FieldError{Field: field, Rule: rule, Message: fmt.Sprintf("%s must be at most %s", field, param)})
		}
	}
}

func checkCompare(field string, val reflect.Value, param, op string, errs *ValidationErrors) {
	limit, err := strconv.ParseFloat(param, 64)
	if err != nil {
		return
	}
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
		*errs = append(*errs, FieldError{
			Field:   field,
			Rule:    op,
			Message: fmt.Sprintf("%s must satisfy %s %s", field, op, param),
		})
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
