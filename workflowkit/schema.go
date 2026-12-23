package workflowkit

import (
	"encoding/json"
	"fmt"
	"math"
	"net/mail"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Schema is a JSON Schema object (decoded JSON). The kit validates the subset
// that forms need: type (or a list of types), properties, required,
// additionalProperties (bool), items, enum, const, minimum, maximum,
// exclusiveMinimum, exclusiveMaximum, minLength, maxLength, pattern, format
// (email, uri, date-time, date), minItems and maxItems. Other keywords, such
// as title, description, default and the editor hints "x-widget"
// (textarea, code, select, secret) and "x-placeholder", are ignored by
// validation. The same rules are mirrored by the browser package.
type Schema = map[string]any

// SchemaError is one schema violation. Path is a dotted path below the
// validated value ("to", "items[2].name"); "" is the value itself.
type SchemaError struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

func (e SchemaError) Error() string {
	if e.Path == "" {
		return e.Message
	}
	return e.Path + ": " + e.Message
}

// ValidateValue checks v against schema and returns every violation.
func ValidateValue(schema Schema, v any) []SchemaError {
	var errs []SchemaError
	validateValue(schema, normalize(v), "", &errs)
	return errs
}

// normalize turns Go values (ints, structs, typed slices and maps) into
// their decoded-JSON form so validation sees what a JSON client would send.
func normalize(v any) any {
	switch t := v.(type) {
	case nil, string, bool, float64:
		return v
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = normalize(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = normalize(x)
		}
		return out
	case json.RawMessage:
		var out any
		if json.Unmarshal(t, &out) == nil {
			return out
		}
		return string(t)
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(rv.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(rv.Uint())
	case reflect.Float32:
		return rv.Float()
	}
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	if json.Unmarshal(b, &out) != nil {
		return v
	}
	return out
}

// jsonType returns the JSON Schema type name of a normalized value.
func jsonType(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case float64:
		if t == math.Trunc(t) && !math.IsInf(t, 0) {
			return "integer"
		}
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "unknown"
}

// schemaTypes returns the allowed types of a schema ("" entries skipped).
func schemaTypes(s Schema) []string {
	switch t := s["type"].(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, x := range t {
			if str, ok := x.(string); ok {
				out = append(out, str)
			}
		}
		return out
	case []string:
		return t
	}
	return nil
}

func typeAllowed(allowed []string, actual string) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, a := range allowed {
		if a == actual || (a == "number" && actual == "integer") {
			return true
		}
	}
	return false
}

func joinPath(base, key string) string {
	if base == "" {
		return key
	}
	return base + "." + key
}

func validateValue(s Schema, v any, path string, errs *[]SchemaError) {
	if s == nil {
		return
	}
	add := func(format string, args ...any) {
		*errs = append(*errs, SchemaError{Path: path, Message: fmt.Sprintf(format, args...)})
	}
	actual := jsonType(v)
	if types := schemaTypes(s); !typeAllowed(types, actual) {
		add("expected %s, got %s", strings.Join(types, " or "), actual)
		return
	}
	if enum, ok := s["enum"].([]any); ok {
		found := false
		for _, e := range enum {
			if looseEqual(normalize(e), v) {
				found = true
				break
			}
		}
		if !found {
			add("must be one of %s", formatEnum(enum))
		}
	}
	if c, ok := s["const"]; ok && !looseEqual(normalize(c), v) {
		add("must be %v", c)
	}
	switch t := v.(type) {
	case string:
		n := len([]rune(t))
		if min, ok := num(s["minLength"]); ok && float64(n) < min {
			if min == 1 {
				add("is required")
			} else {
				add("must be at least %v characters", min)
			}
		}
		if max, ok := num(s["maxLength"]); ok && float64(n) > max {
			add("must be at most %v characters", max)
		}
		if p, ok := s["pattern"].(string); ok && p != "" {
			if re, err := compilePattern(p); err == nil && !re.MatchString(t) {
				add("does not match pattern %s", p)
			}
		}
		if f, ok := s["format"].(string); ok && t != "" {
			if msg := checkFormat(f, t); msg != "" {
				add("%s", msg)
			}
		}
	case float64:
		if min, ok := num(s["minimum"]); ok && t < min {
			add("must be ≥ %v", min)
		}
		if max, ok := num(s["maximum"]); ok && t > max {
			add("must be ≤ %v", max)
		}
		if min, ok := num(s["exclusiveMinimum"]); ok && t <= min {
			add("must be > %v", min)
		}
		if max, ok := num(s["exclusiveMaximum"]); ok && t >= max {
			add("must be < %v", max)
		}
	case []any:
		if min, ok := num(s["minItems"]); ok && float64(len(t)) < min {
			add("must have at least %v items", min)
		}
		if max, ok := num(s["maxItems"]); ok && float64(len(t)) > max {
			add("must have at most %v items", max)
		}
		if items, ok := s["items"].(map[string]any); ok {
			for i, x := range t {
				validateValue(items, x, fmt.Sprintf("%s[%d]", path, i), errs)
			}
		}
	case map[string]any:
		for _, r := range requiredKeys(s) {
			if x, ok := t[r]; !ok || x == nil {
				*errs = append(*errs, SchemaError{Path: joinPath(path, r), Message: "is required"})
			}
		}
		props, _ := s["properties"].(map[string]any)
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			ps, known := props[k].(map[string]any)
			if !known {
				if ap, ok := s["additionalProperties"].(bool); ok && !ap {
					*errs = append(*errs, SchemaError{Path: joinPath(path, k), Message: "is not allowed"})
				} else if aps, ok := s["additionalProperties"].(map[string]any); ok {
					validateValue(aps, t[k], joinPath(path, k), errs)
				}
				continue
			}
			if t[k] == nil && !typeAllowed(schemaTypes(ps), "null") {
				continue // reported by required, or simply unset
			}
			validateValue(ps, t[k], joinPath(path, k), errs)
		}
	}
}

func requiredKeys(s Schema) []string {
	switch r := s["required"].(type) {
	case []any:
		out := make([]string, 0, len(r))
		for _, x := range r {
			if k, ok := x.(string); ok {
				out = append(out, k)
			}
		}
		return out
	case []string:
		return r
	}
	return nil
}

func formatEnum(enum []any) string {
	parts := make([]string, len(enum))
	for i, e := range enum {
		b, _ := json.Marshal(e)
		parts[i] = string(b)
	}
	return strings.Join(parts, ", ")
}

func num(v any) (float64, bool) {
	switch t := normalize(v).(type) {
	case float64:
		return t, true
	}
	return 0, false
}

var patternCache sync.Map // string → *regexp.Regexp

func compilePattern(p string) (*regexp.Regexp, error) {
	if re, ok := patternCache.Load(p); ok {
		return re.(*regexp.Regexp), nil
	}
	re, err := regexp.Compile(p)
	if err != nil {
		return nil, err
	}
	patternCache.Store(p, re)
	return re, nil
}

func checkFormat(format, s string) string {
	switch format {
	case "email":
		if a, err := mail.ParseAddress(s); err != nil || a.Address != s {
			return "must be an email address"
		}
	case "uri", "url":
		if u, err := url.Parse(s); err != nil || u.Scheme == "" || u.Host == "" {
			return "must be an absolute URL"
		}
	case "date-time":
		if _, err := time.Parse(time.RFC3339, s); err != nil {
			return "must be an RFC 3339 date-time"
		}
	case "date":
		if _, err := time.Parse("2006-01-02", s); err != nil {
			return "must be a date (YYYY-MM-DD)"
		}
	}
	return ""
}

// looseEqual compares decoded JSON values (numbers by value).
func looseEqual(a, b any) bool {
	return reflect.DeepEqual(normalize(a), normalize(b))
}

// checkSchema reports problems in a schema itself (unknown type names, bad
// patterns), so action authors find mistakes at registration.
func checkSchema(s Schema, path string) error {
	if s == nil {
		return nil
	}
	for _, t := range schemaTypes(s) {
		switch t {
		case "string", "number", "integer", "boolean", "object", "array", "null":
		default:
			return fmt.Errorf("%s: unknown type %q", orRoot(path), t)
		}
	}
	if p, ok := s["pattern"].(string); ok {
		if _, err := compilePattern(p); err != nil {
			return fmt.Errorf("%s: bad pattern: %v", orRoot(path), err)
		}
	}
	if props, ok := s["properties"].(map[string]any); ok {
		for k, v := range props {
			ps, ok := v.(map[string]any)
			if !ok {
				return fmt.Errorf("%s: property schema must be an object", joinPath(path, k))
			}
			if err := checkSchema(ps, joinPath(path, k)); err != nil {
				return err
			}
		}
	}
	if items, ok := s["items"].(map[string]any); ok {
		return checkSchema(items, path+"[]")
	}
	return nil
}

func orRoot(p string) string {
	if p == "" {
		return "schema"
	}
	return p
}

// schemaAt returns the sub-schema at a dotted path ("data.user.email",
// "items.0"), or nil when the schema does not describe it.
func schemaAt(s Schema, path []string) Schema {
	cur := s
	for _, seg := range path {
		if cur == nil {
			return nil
		}
		if items, ok := cur["items"].(map[string]any); ok && isIndex(seg) {
			cur = items
			continue
		}
		props, _ := cur["properties"].(map[string]any)
		next, _ := props[seg].(map[string]any)
		if next == nil {
			if ap, ok := cur["additionalProperties"].(map[string]any); ok {
				next = ap
			}
		}
		cur = next
	}
	return cur
}

// schemaTypeName is a short type label for autocomplete ("string", "number",
// "object", "string[]").
func schemaTypeName(s Schema) string {
	types := schemaTypes(s)
	if len(types) == 0 {
		if _, ok := s["properties"]; ok {
			return "object"
		}
		return "any"
	}
	t := types[0]
	if t == "array" {
		if items, ok := s["items"].(map[string]any); ok {
			return schemaTypeName(items) + "[]"
		}
	}
	return t
}
