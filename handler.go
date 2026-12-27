package forest

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
)

type typedRouteHandler struct {
	fn  HandlerFunc
	req reflect.Type
	res reflect.Type
}

func (t typedRouteHandler) toHandlerFunc() HandlerFunc { return t.fn }
func (t typedRouteHandler) reqType() reflect.Type      { return t.req }
func (t typedRouteHandler) resType() reflect.Type      { return t.res }

// Handle wraps a typed NestJS/Fastify-style handler func(*Ctx, Req) (Res, error).
// Use [HandleJSON] to require exactly one non-null JSON value and return
// HTTP 400 for both binding and validation failures.
//
// It automatically:
//  1. Binds path:"...", query:"...", header:"...", and JSON body fields into Req
//  2. Runs active Pipes on the bound Req
//  3. Validates Req via `validate:"..."` struct tags and Validatable.Validate()
//  4. Invokes fn(ctx, req)
//  5. Writes Res as JSON (201 Created for POST, 200 OK otherwise) unless already written
//  6. Registers Req and Res types for automatic OpenAPI 3.1 schema generation
func Handle[Req any, Res any](fn func(ctx *Ctx, req Req) (Res, error)) RouteHandler {
	return handle(fn, bindRequest, Validate)
}

// HandleJSON is like [Handle] for routes that require exactly one non-null
// JSON value. It rejects empty bodies, malformed JSON and trailing data.
// Unknown object fields follow the usual encoding/json rules. Use [StrictJSON]
// to reject unknown or duplicate keys.
// It reads the entire body. Use [BodyLimit] to cap its size.
//
// Guards run before decoding. Forest binds path, query and header fields,
// runs pipes, then calls [Validate]. Binding and validation failures return
// HTTP 400 (bad_request), with field details for validation failures.
// Success defaults to HTTP 201 for POST and 200 otherwise.
func HandleJSON[Req any, Res any](fn func(ctx *Ctx, req Req) (Res, error)) RouteHandler {
	return handle(fn, bindJSONRequest, validateJSON)
}

func handle[Req any, Res any](
	fn func(*Ctx, Req) (Res, error),
	bind func(*Ctx, any) error,
	validate func(any) error,
) RouteHandler {
	reqT := TypeOf[Req]()
	resT := TypeOf[Res]()
	return typedRouteHandler{
		req: reqT,
		res: resT,
		fn: func(ctx *Ctx) error {
			var req Req
			if err := bind(ctx, &req); err != nil {
				return err
			}
			// Run registered pipes
			var val any = req
			for _, p := range ctx.pipes() {
				var err error
				val, err = p.Transform(ctx, val)
				if err != nil {
					return err
				}
			}
			if typed, ok := val.(Req); ok {
				req = typed
			}
			if err := validate(&req); err != nil {
				return err
			}

			res, err := fn(ctx, req)
			if err != nil {
				return err
			}
			if ctx.Written() {
				return nil
			}
			status := http.StatusOK
			if ctx.Method() == http.MethodPost {
				status = http.StatusCreated
			}
			return ctx.JSON(status, res)
		},
	}
}

// HandleNoBody wraps a typed handler that takes no DTO input: func(*Ctx) (Res, error).
func HandleNoBody[Res any](fn func(ctx *Ctx) (Res, error)) RouteHandler {
	resT := TypeOf[Res]()
	return typedRouteHandler{
		res: resT,
		fn: func(ctx *Ctx) error {
			res, err := fn(ctx)
			if err != nil {
				return err
			}
			if ctx.Written() {
				return nil
			}
			return ctx.JSON(http.StatusOK, res)
		},
	}
}

// HandleVoid wraps a typed handler that accepts Req and returns only an error
// (defaults to 204 No Content on nil error unless the handler wrote a response).
func HandleVoid[Req any](fn func(ctx *Ctx, req Req) error) RouteHandler {
	reqT := TypeOf[Req]()
	return typedRouteHandler{
		req: reqT,
		fn: func(ctx *Ctx) error {
			var req Req
			if err := bindRequest(ctx, &req); err != nil {
				return err
			}
			var val any = req
			for _, p := range ctx.pipes() {
				var err error
				val, err = p.Transform(ctx, val)
				if err != nil {
					return err
				}
			}
			if typed, ok := val.(Req); ok {
				req = typed
			}
			if err := Validate(&req); err != nil {
				return err
			}
			if err := fn(ctx, req); err != nil {
				return err
			}
			if !ctx.Written() {
				return ctx.NoContent()
			}
			return nil
		},
	}
}

func bindJSONRequest(ctx *Ctx, dst any) error {
	if err := ctx.decodeJSONStrict(dst); err != nil {
		return err
	}
	return bindJSONParams(ctx, dst)
}

func bindJSONParams(ctx *Ctx, dst any) error {
	elem := reflect.ValueOf(dst)
	for elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}
	if elem.Kind() == reflect.Struct {
		return bindStructTags(ctx, elem)
	}
	return nil
}

// bindRequest decodes JSON body (when present and applicable) and populates
// path, query, and header tagged fields into dst.
func bindRequest(ctx *Ctx, dst any) error {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return nil
	}
	elem := rv.Elem()
	if elem.Kind() != reflect.Struct {
		return nil
	}

	// Decode JSON body if the request has a body and the struct has JSON-bindable fields.
	if bindPlanFor(elem.Type()).json && ctx.hasBody() && ctx.Method() != http.MethodGet && ctx.Method() != http.MethodHead {
		if ctx.contentLength() != 0 || strings.Contains(ctx.Header("Content-Type"), "application/json") {
			if err := ctx.decodeBody(dst); err != nil && !errors.Is(err, io.EOF) {
				return BadRequest("invalid JSON body: %v", err)
			}
		}
	}

	// Bind path, query, and header fields
	return bindStructTags(ctx, elem)
}

func hasJSONFields(rt reflect.Type) bool {
	for i := 0; i < rt.NumField(); i++ {
		sf := rt.Field(i)
		if !sf.IsExported() {
			continue
		}
		if sf.Tag.Get("path") != "" || sf.Tag.Get("query") != "" || sf.Tag.Get("header") != "" {
			continue
		}
		if sf.Tag.Get("json") == "-" {
			continue
		}
		return true
	}
	return false
}

// bindPlan lists the tagged fields of a request type. Struct tags never
// change, so they are read once per type instead of once per request.
type bindPlan struct {
	json   bool // has fields that come from the body
	fields []bindField
}

type bindField struct {
	index        int
	embedded     *bindPlan
	kind         bindKind
	name, preset string // preset is a query parameter's default
}

type bindKind uint8

const (
	bindPath bindKind = iota
	bindQuery
	bindHeader
)

var bindPlans sync.Map // reflect.Type -> *bindPlan

func bindPlanFor(rt reflect.Type) *bindPlan {
	if p, ok := bindPlans.Load(rt); ok {
		return p.(*bindPlan)
	}
	plan := &bindPlan{json: hasJSONFields(rt)}
	for i := range rt.NumField() {
		sf := rt.Field(i)
		if !sf.IsExported() {
			continue
		}
		if sf.Anonymous && sf.Type.Kind() == reflect.Struct {
			if sub := bindPlanFor(sf.Type); len(sub.fields) > 0 {
				plan.fields = append(plan.fields, bindField{index: i, embedded: sub})
			}
			continue
		}
		f := bindField{index: i}
		tagged := func(tag string) bool {
			f.name = sf.Tag.Get(tag)
			return f.name != "" && f.name != "-"
		}
		switch {
		case tagged("path"):
			f.kind = bindPath
		case tagged("query"):
			f.kind, f.preset = bindQuery, sf.Tag.Get("default")
		case tagged("header"):
			f.kind = bindHeader
		default:
			continue
		}
		plan.fields = append(plan.fields, f)
	}
	p, _ := bindPlans.LoadOrStore(rt, plan)
	return p.(*bindPlan)
}

func bindStructTags(ctx *Ctx, elem reflect.Value) error {
	return bindPlanFor(elem.Type()).bind(ctx, elem)
}

func (p *bindPlan) bind(ctx *Ctx, elem reflect.Value) error {
	for i := range p.fields {
		f := &p.fields[i]
		if f.embedded != nil {
			if err := f.embedded.bind(ctx, elem.Field(f.index)); err != nil {
				return err
			}
			continue
		}
		var raw, source string
		found := false
		switch f.kind {
		case bindPath:
			raw = ctx.Param(f.name)
			found, source = raw != "", "path"
		case bindQuery:
			raw, found = lookupQuery(ctx.rawQuery(), f.name)
			if !found && f.preset != "" {
				raw, found = f.preset, true
			}
			source = "query"
		case bindHeader:
			raw = ctx.Header(f.name)
			found, source = raw != "", "header"
		}
		if !found {
			continue
		}
		if err := setFieldFromString(elem.Field(f.index), raw); err != nil {
			if f.kind != bindHeader {
				source += " parameter"
			}
			return BadRequest("invalid %s %s: %v", source, f.name, err)
		}
	}
	return nil
}

func setFieldFromString(fv reflect.Value, raw string) error {
	if fv.Kind() == reflect.Pointer {
		ptr := reflect.New(fv.Type().Elem())
		if err := setFieldFromString(ptr.Elem(), raw); err != nil {
			return err
		}
		fv.Set(ptr)
		return nil
	}
	switch fv.Kind() {
	case reflect.String:
		fv.SetString(raw)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(raw, 10, fv.Type().Bits())
		if err != nil {
			return err
		}
		fv.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(raw, 10, fv.Type().Bits())
		if err != nil {
			return err
		}
		fv.SetUint(n)
	case reflect.Float32, reflect.Float64:
		n, err := strconv.ParseFloat(raw, fv.Type().Bits())
		if err != nil {
			return err
		}
		fv.SetFloat(n)
	case reflect.Bool:
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return err
		}
		fv.SetBool(b)
	case reflect.Slice:
		if fv.Type().Elem().Kind() == reflect.String {
			parts := strings.Split(raw, ",")
			out := make([]string, 0, len(parts))
			for _, p := range parts {
				if trimmed := strings.TrimSpace(p); trimmed != "" {
					out = append(out, trimmed)
				}
			}
			fv.Set(reflect.ValueOf(out))
			return nil
		}
		return fmt.Errorf("unsupported slice element type %v", fv.Type().Elem())
	default:
		return fmt.Errorf("unsupported field type %v", fv.Type())
	}
	return nil
}
