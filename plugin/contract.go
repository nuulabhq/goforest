package plugin

import (
	"bytes"
	"encoding"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/nuulabhq/goforest/plugin/manifest"
)

const maxBytes = 1 << 20

// checkType catches stale Go bindings before the module is mounted. Custom
// codecs can change the meaning or shape of otherwise identical primitive
// types, so the portable scalar contract deliberately excludes them.
func checkType(t reflect.Type, fields map[string]manifest.Field) error {
	if t.Kind() != reflect.Struct || customEncoding(t) {
		return fmt.Errorf("expected a plain struct, got %s", t)
	}
	seen := make(map[string]bool, len(fields))
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if !f.IsExported() || tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		spec, ok := fields[name]
		if !ok || seen[name] || f.Anonymous {
			return fmt.Errorf("unexpected, embedded or duplicate field %q", name)
		}
		seen[name] = true
		omit := false
		for opt := range strings.SplitSeq(opts, ",") {
			switch opt {
			case "":
			case "omitempty", "omitzero":
				omit = true
			default:
				return fmt.Errorf("%s has unsupported JSON option %q", name, opt)
			}
		}
		ft := f.Type
		if ft.Kind() == reflect.Pointer {
			if !omit {
				return fmt.Errorf("%s: optional pointers need omitempty", name)
			}
			ft = ft.Elem()
		}
		if omit && !spec.Optional || customEncoding(ft) || scalarType(ft) != spec.Type {
			return fmt.Errorf("%s must match declared %s type and optionality", name, spec.Type)
		}
	}
	if len(seen) != len(fields) {
		return fmt.Errorf("missing declared fields on %s", t)
	}
	return nil
}

func customEncoding(t reflect.Type) bool {
	pt := reflect.PointerTo(t)
	return t == reflect.TypeFor[json.Number]() ||
		pt.Implements(reflect.TypeFor[json.Marshaler]()) ||
		pt.Implements(reflect.TypeFor[json.Unmarshaler]()) ||
		pt.Implements(reflect.TypeFor[encoding.TextMarshaler]()) ||
		pt.Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
}

func scalarType(t reflect.Type) string {
	switch t.Kind() {
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer"
	case reflect.Float32, reflect.Float64:
		return "number"
	}
	return ""
}

// Validate before binding. Go's JSON decoder by itself folds key case,
// overwrites duplicate fields and accepts null as a primitive zero value.
func validObject(raw json.RawMessage, fields map[string]manifest.Field) bool {
	if len(raw) > maxBytes || !utf8.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if first, err := d.Token(); err != nil || first != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool, len(fields))
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		f, known := fields[name]
		if err != nil || !ok || !known || seen[name] {
			return false
		}
		seen[name] = true
		v, err := d.Token()
		if err != nil || !validScalar(v, f.Type) {
			return false
		}
	}
	if last, err := d.Token(); err != nil || last != json.Delim('}') {
		return false
	}
	if _, err := d.Token(); err != io.EOF {
		return false
	}
	for k, f := range fields {
		if !f.Optional && !seen[k] {
			return false
		}
	}
	return true
}

func validScalar(v any, kind string) bool {
	switch v := v.(type) {
	case string:
		return kind == "string"
	case bool:
		return kind == "boolean"
	case json.Number:
		if kind == "integer" {
			// Keep integer identifiers exact across browser clients.
			n, err := v.Int64()
			return err == nil && n > -(1<<53) && n < 1<<53
		}
		_, err := v.Float64()
		return kind == "number" && err == nil
	}
	return false
}
