package forest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"unicode/utf8"
)

// StrictJSON works like [HandleJSON] and rejects duplicate keys, invalid UTF-8,
// unknown struct fields and case variants of field names. Use json:"-" for
// fields bound from path, query or header parameters. Maps, interface values
// and custom JSON unmarshallers define their own key spaces. Requests may
// contain one non-null JSON value up to 1 MiB and 128 levels of nesting.
// Oversized bodies yield 413. Use [BodyLimit] for a smaller limit.
func StrictJSON[Req any, Res any](fn func(*Ctx, Req) (Res, error)) RouteHandler {
	return strictJSONRoute{handle(fn, bindStrictJSON, validateJSON)}
}

type strictJSONRoute struct{ RouteHandler }

func bindStrictJSON(c *Ctx, dst any) error {
	if c.Request().Body == nil {
		return BadRequest("request body is empty")
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Response(), c.Request().Body, 1<<20))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			return NewHTTPError(http.StatusRequestEntityTooLarge, "body_too_large", "request body too large")
		}
		return BadRequest("cannot read JSON body").WithCause(err)
	}
	if !utf8.Valid(body) {
		return BadRequest("invalid UTF-8 in JSON body")
	}
	// Check keys before Go's decoder can silently case-fold or merge them.
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := checkJSONValue(dec, reflect.TypeOf(dst), 0); err != nil {
		return BadRequest("invalid JSON body").WithCause(err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return BadRequest("expected exactly one JSON value")
	}
	if err := unmarshalJSON(body, dst); err != nil {
		return BadRequest("invalid JSON body").WithCause(err)
	}
	return bindJSONParams(c, dst)
}

// checkJSONValue validates one JSON subtree without first converting numbers
// to float64 or losing duplicate keys in a map. nil type means an open schema.
func checkJSONValue(dec *json.Decoder, typ reflect.Type, depth int) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if depth == 0 && tok == nil {
		return errors.New("expected non-null JSON")
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	if depth >= 128 {
		return errors.New("JSON nesting limit exceeded")
	}
	for typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ != nil && reflect.PointerTo(typ).Implements(reflect.TypeFor[json.Unmarshaler]()) {
		typ = nil
	}

	var element reflect.Type
	var fields map[string]reflect.StructField
	if typ != nil {
		switch typ.Kind() {
		case reflect.Struct:
			fields = strictJSONFields(typ)
		case reflect.Map, reflect.Array, reflect.Slice:
			element = typ.Elem()
		}
	}
	var seen map[string]bool
	if delim == '{' {
		seen = make(map[string]bool)
	}
	for dec.More() {
		child := element
		if delim == '{' {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || seen[name] {
				return errors.New("invalid or duplicate object key")
			}
			seen[name] = true
			if fields != nil {
				child = fields[name].Type
				if child == nil {
					return errors.New("unknown object key")
				}
			}
		}
		if err := checkJSONValue(dec, child, depth+1); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

var strictFieldCache sync.Map // map[reflect.Type]map[string]reflect.StructField

func strictJSONFields(t reflect.Type) map[string]reflect.StructField {
	if fields, ok := strictFieldCache.Load(t); ok {
		return fields.(map[string]reflect.StructField)
	}
	// Prefer shallow fields and explicit JSON names at equal depth. A tie
	// is ambiguous and must be rejected. Traverse embedded structs only.
	type priority struct {
		depth  int
		tagged bool
	}
	fields := make(map[string]reflect.StructField)
	priorities := make(map[string]priority)
	stack := make(map[reflect.Type]bool)
	var walk func(reflect.Type, int)
	walk = func(t reflect.Type, depth int) {
		if stack[t] {
			return
		}
		stack[t] = true
		defer delete(stack, t)
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.Tag.Get("json") == "-" {
				continue
			}
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			ft := f.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if f.Anonymous && name == "" && ft.Kind() == reflect.Struct {
				walk(ft, depth+1)
				continue
			}
			if !f.IsExported() {
				continue
			}
			p := priority{depth, name != ""}
			if name == "" {
				name = f.Name
			}
			if prev, ok := priorities[name]; ok {
				if p == prev {
					fields[name] = reflect.StructField{}
					continue
				}
				if depth > prev.depth || depth == prev.depth && prev.tagged {
					continue
				}
			}
			priorities[name] = p
			fields[name] = f
			for _, tag := range []string{"path", "query", "header"} {
				if key := f.Tag.Get(tag); key != "" && key != "-" {
					fields[name] = reflect.StructField{}
				}
			}
		}
	}
	walk(t, 0)
	strictFieldCache.Store(t, fields)
	return fields
}
