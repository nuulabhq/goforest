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
	plan := bindPlanFor(reqT)
	if plan.hasBodyExtractor() && !isStandardBind(bind) {
		panic(fmt.Sprintf("forest: request type %v cannot combine BodyExtractor with HandleJSON/StrictJSON", reqT))
	}
	return typedRouteHandler{
		req: reqT,
		res: resT,
		fn: func(ctx *Ctx) error {
			defer runRequestCleanups(ctx)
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
			if err := validateBoundRequest(plan, &req, validate); err != nil {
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
			return writeTypedResponse(ctx, status, res)
		},
	}
}

func isStandardBind(bind func(*Ctx, any) error) bool {
	return reflect.ValueOf(bind).Pointer() == reflect.ValueOf(bindRequest).Pointer()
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
			return writeTypedResponse(ctx, http.StatusOK, res)
		},
	}
}

// HandleVoid wraps a typed handler that accepts Req and returns only an error
// (defaults to 204 No Content on nil error unless the handler wrote a response).
func HandleVoid[Req any](fn func(ctx *Ctx, req Req) error) RouteHandler {
	reqT := TypeOf[Req]()
	plan := bindPlanFor(reqT)
	return typedRouteHandler{
		req: reqT,
		fn: func(ctx *Ctx) error {
			defer runRequestCleanups(ctx)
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
			if err := validateBoundRequest(plan, &req, Validate); err != nil {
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
		if elem.IsNil() {
			return nil
		}
		elem = elem.Elem()
	}
	if elem.Kind() == reflect.Struct {
		return bindStructTags(ctx, elem)
	}
	return nil
}

// bindRequest decodes the configured request body consumer (when present and
// applicable), runs composable RequestExtractors, and populates path, query,
// header, and cookie tagged fields into dst.
func bindRequest(ctx *Ctx, dst any) error {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return nil
	}
	elem := rv.Elem()
	plan := bindPlanFor(elem.Type())
	if plan.topExtractor {
		return invokeExtractor(ctx, elem)
	}
	if elem.Kind() == reflect.Pointer {
		if elem.IsNil() {
			elem.Set(reflect.New(elem.Type().Elem()))
		}
		elem = elem.Elem()
	}
	if elem.Kind() != reflect.Struct {
		return nil
	}

	// Explicit BodyExtractor: run parameter tags and non-body extractors first so
	// auth/header/path checks fail before reading the request body.
	if plan.hasBodyExtractor() {
		if err := plan.bind(ctx, elem); err != nil {
			return err
		}
		return plan.bindBody(ctx, elem)
	}

	// Implicit JSON body: decode JSON first, then bind path/query/header/cookie
	// tags and non-body extractors so parameter bindings always take precedence.
	if plan.json && ctx.hasBody() && ctx.Method() != http.MethodGet && ctx.Method() != http.MethodHead {
		if ctx.contentLength() != 0 || strings.Contains(ctx.Header("Content-Type"), "application/json") {
			if err := ctx.decodeBody(dst); err != nil && !errors.Is(err, io.EOF) {
				return BadRequest("invalid JSON body: %v", err)
			}
		}
	}

	return plan.bind(ctx, elem)
}

// bindPlan lists the tagged fields, composable extractors, and body ownership
// of a request type. Struct metadata is computed once per type.
type bindPlan struct {
	topExtractor          bool
	topConsumesBody       bool
	topContractValidator  bool
	json                  bool // has implicit JSON body fields
	fields                []bindField
	bodyField             *bindField // at most one explicit BodyExtractor field (direct or embedded)
	bodyConsumers         []string
	contractFields        []contractFieldRef
	validatableExtractors [][]int
}

type contractFieldRef struct {
	index  []int
	prefix string // ValidationErrors prefix emitted by Validate(outer), e.g. "Upload.Value"
}

type bindField struct {
	index        int
	embedded     *bindPlan
	kind         bindKind
	name, preset string // preset is a query/cookie parameter's default
}

type bindKind uint8

const (
	bindPath bindKind = iota
	bindQuery
	bindHeader
	bindCookie
	bindExtractor
	bindBodyExtractor
)

var bindPlans sync.Map // reflect.Type -> *bindPlan

func (p *bindPlan) hasBodyExtractor() bool {
	return p.topConsumesBody || p.bodyField != nil
}

func (p *bindPlan) hasSpecialValidation() bool {
	return p.topContractValidator || len(p.contractFields) > 0 || len(p.validatableExtractors) > 0
}

func bindPlanFor(rt reflect.Type) *bindPlan {
	if rt == nil {
		return &bindPlan{}
	}
	if p, ok := bindPlans.Load(rt); ok {
		return p.(*bindPlan)
	}
	plan := buildBindPlan(rt, nil)
	if len(plan.bodyConsumers) > 1 {
		panic(fmt.Sprintf(
			"forest: request type %v has multiple body consumers (%s); only one body consumer is allowed per route (tag non-body fields with path/query/header/cookie or json:\"-\")",
			rt, strings.Join(plan.bodyConsumers, ", "),
		))
	}
	p, _ := bindPlans.LoadOrStore(rt, plan)
	return p.(*bindPlan)
}

func buildBindPlan(rt reflect.Type, visiting map[reflect.Type]bool) *bindPlan {
	plan := &bindPlan{}
	if rt == nil {
		return plan
	}
	if isRequestExtractorType(rt) {
		// Embedding promotes the extraction method to the entire request.
		// Silently treating the outer DTO as that extractor drops its other
		// bindings, including required path and header fields.
		if t := derefType(rt); t.Kind() == reflect.Struct && t.NumField() > 1 {
			for i := range t.NumField() {
				if f := t.Field(i); f.Anonymous && isRequestExtractorType(f.Type) {
					panic(fmt.Sprintf("forest: give the embedded extractor %s in %v a field name so sibling fields are bound", f.Name, rt))
				}
			}
		}
		plan.topExtractor = true
		plan.topConsumesBody = isBodyExtractorType(rt)
		plan.topContractValidator = isContractValidatorType(rt)
		if plan.topConsumesBody {
			plan.bodyConsumers = append(plan.bodyConsumers, rt.String())
		}
		// Eagerly validate form/multipart struct tags on Form[T] / Multipart[T].
		validateWrapperTargetTags(rt)
		return plan
	}
	base := derefType(rt)
	if base == nil || base.Kind() != reflect.Struct || base == timeType {
		return plan
	}
	if visiting == nil {
		visiting = make(map[reflect.Type]bool)
	}
	if visiting[base] {
		return plan
	}
	visiting[base] = true
	defer delete(visiting, base)

	var firstJSONField string
	for i := range base.NumField() {
		sf := base.Field(i)
		if !sf.IsExported() {
			continue
		}

		// 1. Field implementing RequestExtractor (named or embedded, value or pointer).
		if isRequestExtractorType(sf.Type) {
			validateWrapperTargetTags(sf.Type)
			if isBodyExtractorType(sf.Type) {
				bf := bindField{index: i, kind: bindBodyExtractor, name: sf.Name}
				if plan.bodyField == nil {
					cp := bf
					plan.bodyField = &cp
				}
				plan.bodyConsumers = append(plan.bodyConsumers, sf.Name)
			} else {
				plan.fields = append(plan.fields, bindField{index: i, kind: bindExtractor, name: sf.Name})
			}
			if isContractValidatorType(sf.Type) {
				prefix := fieldDisplayName(sf) + ".Value"
				if sf.Anonymous {
					prefix = "Value"
				}
				plan.contractFields = append(plan.contractFields, contractFieldRef{
					index:  []int{i},
					prefix: prefix,
				})
			} else if isValidatableType(sf.Type) {
				plan.validatableExtractors = append(plan.validatableExtractors, []int{i})
			}
			continue
		}

		// 2. Anonymous embedded struct (not a RequestExtractor and not time.Time).
		if sf.Anonymous && sf.Type.Kind() == reflect.Struct && sf.Type != timeType {
			sub := buildBindPlan(sf.Type, visiting)
			if len(sub.fields) > 0 {
				plan.fields = append(plan.fields, bindField{index: i, embedded: sub})
			}
			if sub.bodyField != nil {
				if plan.bodyField == nil {
					plan.bodyField = &bindField{index: i, embedded: sub, kind: bindBodyExtractor, name: sf.Name}
				}
			}
			if sub.json && firstJSONField == "" {
				firstJSONField = sf.Name
			}
			plan.bodyConsumers = append(plan.bodyConsumers, sub.bodyConsumers...)
			for _, cf := range sub.contractFields {
				idx := append([]int{i}, cf.index...)
				plan.contractFields = append(plan.contractFields, contractFieldRef{
					index:  idx,
					prefix: cf.prefix,
				})
			}
			for _, ve := range sub.validatableExtractors {
				plan.validatableExtractors = append(plan.validatableExtractors, append([]int{i}, ve...))
			}
			continue
		}

		// 3. Tagged parameter fields (path, query, header, cookie).
		f := bindField{index: i}
		tagged := func(tag string) bool {
			f.name = sf.Tag.Get(tag)
			return f.name != "" && f.name != "-"
		}
		switch {
		case tagged("path"):
			f.kind = bindPath
			plan.fields = append(plan.fields, f)
		case tagged("query"):
			f.kind, f.preset = bindQuery, sf.Tag.Get("default")
			plan.fields = append(plan.fields, f)
		case tagged("header"):
			f.kind = bindHeader
			plan.fields = append(plan.fields, f)
		case tagged("cookie"):
			f.kind, f.preset = bindCookie, sf.Tag.Get("default")
			plan.fields = append(plan.fields, f)
		default:
			if sf.Tag.Get("json") != "-" {
				if firstJSONField == "" {
					firstJSONField = sf.Name
				}
			}
		}
	}

	if firstJSONField != "" {
		plan.json = true
		// Only append one JSON consumer entry if not already accounted for by an embedded struct.
		hasJSONConsumer := false
		for _, c := range plan.bodyConsumers {
			if strings.HasPrefix(c, "JSON field ") {
				hasJSONConsumer = true
				break
			}
		}
		if !hasJSONConsumer {
			plan.bodyConsumers = append(plan.bodyConsumers, fmt.Sprintf("JSON field %q", firstJSONField))
		}
	}
	return plan
}

func validateWrapperTargetTags(rt reflect.Type) {
	base := derefType(rt)
	if base == nil || base.Kind() != reflect.Struct {
		return
	}
	if !isContractValidatorType(rt) {
		return
	}
	// Form[T] and Multipart[T] have a single exported field Value of type T.
	if vf, ok := base.FieldByName("Value"); ok && vf.Type.Kind() == reflect.Struct {
		name := base.Name()
		if strings.HasPrefix(name, "Form[") || strings.HasPrefix(name, "Multipart[") {
			_ = formPlanFor(vf.Type)
		}
	}
}

func isRequestExtractorType(rt reflect.Type) bool {
	if rt == nil {
		return false
	}
	if rt.Implements(requestExtractorType) {
		return true
	}
	if rt.Kind() != reflect.Pointer && reflect.PointerTo(rt).Implements(requestExtractorType) {
		return true
	}
	return false
}

func isBodyExtractorType(rt reflect.Type) bool {
	if rt == nil {
		return false
	}
	if rt.Implements(bodyExtractorType) {
		if rt.Kind() == reflect.Pointer {
			return reflect.New(rt.Elem()).Interface().(BodyExtractor).ConsumesBody()
		}
		return reflect.Zero(rt).Interface().(BodyExtractor).ConsumesBody()
	}
	if rt.Kind() != reflect.Pointer && reflect.PointerTo(rt).Implements(bodyExtractorType) {
		return reflect.New(rt).Interface().(BodyExtractor).ConsumesBody()
	}
	return false
}

func isContractValidatorType(rt reflect.Type) bool {
	if rt == nil {
		return false
	}
	if rt.Implements(contractValidatorType) {
		return true
	}
	return rt.Kind() != reflect.Pointer && reflect.PointerTo(rt).Implements(contractValidatorType)
}

func isValidatableType(rt reflect.Type) bool {
	if rt == nil {
		return false
	}
	if rt.Implements(validatableType) {
		return true
	}
	return rt.Kind() != reflect.Pointer && reflect.PointerTo(rt).Implements(validatableType)
}

func invokeExtractor(ctx *Ctx, target reflect.Value) error {
	if target.Kind() == reflect.Pointer {
		if target.IsNil() {
			target.Set(reflect.New(target.Type().Elem()))
		}
		if ex, ok := target.Interface().(RequestExtractor); ok {
			return ex.ExtractRequest(ctx)
		}
		return nil
	}
	if target.CanAddr() {
		if ex, ok := target.Addr().Interface().(RequestExtractor); ok {
			return ex.ExtractRequest(ctx)
		}
	}
	if ex, ok := target.Interface().(RequestExtractor); ok {
		return ex.ExtractRequest(ctx)
	}
	return nil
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
		// A prior JSON decode can populate exported fields even when the
		// declared source is absent. Never inherit those values from the body.
		elem.Field(f.index).SetZero()
		if f.kind == bindExtractor {
			if err := invokeExtractor(ctx, elem.Field(f.index)); err != nil {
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
		case bindCookie:
			if ck, err := ctx.Cookie(f.name); err == nil && ck != nil {
				raw, found = ck.Value, true
			} else if f.preset != "" {
				raw, found = f.preset, true
			}
			source = "cookie"
		}
		if !found {
			continue
		}
		if err := setExtendedFieldFromString(elem.Field(f.index), raw); err != nil {
			if f.kind != bindHeader && f.kind != bindCookie {
				source += " parameter"
			}
			return BadRequest("invalid %s %s: %v", source, f.name, err)
		}
	}
	return nil
}

func (p *bindPlan) bindBody(ctx *Ctx, elem reflect.Value) error {
	if p.bodyField == nil {
		return nil
	}
	if p.bodyField.embedded != nil {
		return p.bodyField.embedded.bindBody(ctx, elem.Field(p.bodyField.index))
	}
	return invokeExtractor(ctx, elem.Field(p.bodyField.index))
}

func validateBoundRequest(plan *bindPlan, dst any, validate func(any) error) error {
	if !plan.hasSpecialValidation() {
		return validate(dst)
	}
	if plan.topContractValidator {
		rv := reflect.ValueOf(dst)
		if rv.Kind() == reflect.Pointer && !rv.IsNil() {
			if cv, ok := rv.Interface().(contractValidator); ok {
				return cv.validateContract()
			}
			if rv.Elem().Kind() == reflect.Pointer && !rv.Elem().IsNil() {
				if cv, ok := rv.Elem().Interface().(contractValidator); ok {
					return cv.validateContract()
				}
			}
		}
	}

	var combined ValidationErrors
	if err := validate(dst); err != nil {
		ve, ok := err.(ValidationErrors)
		if !ok {
			return err
		}
		for _, fe := range ve {
			if matchesContractPrefix(fe.Field, plan.contractFields) {
				continue
			}
			combined = append(combined, fe)
		}
	}

	elem := reflect.ValueOf(dst)
	for elem.Kind() == reflect.Pointer {
		if elem.IsNil() {
			break
		}
		elem = elem.Elem()
	}
	if elem.IsValid() && elem.Kind() == reflect.Struct {
		for _, cf := range plan.contractFields {
			fv := fieldByIndexExisting(elem, cf.index)
			if !fv.IsValid() {
				continue
			}
			var cv contractValidator
			if fv.Kind() == reflect.Pointer {
				if fv.IsNil() {
					continue
				}
				cv, _ = fv.Interface().(contractValidator)
			} else if fv.CanAddr() {
				cv, _ = fv.Addr().Interface().(contractValidator)
			}
			if cv == nil {
				continue
			}
			if err := cv.validateContract(); err != nil {
				if ve, ok := err.(ValidationErrors); ok {
					combined = append(combined, ve...)
				} else {
					return err
				}
			}
		}
		for _, idx := range plan.validatableExtractors {
			fv := fieldByIndexExisting(elem, idx)
			if !fv.IsValid() {
				continue
			}
			var val Validatable
			if fv.Kind() == reflect.Pointer {
				if fv.IsNil() {
					continue
				}
				val, _ = fv.Interface().(Validatable)
			} else if fv.CanAddr() {
				val, _ = fv.Addr().Interface().(Validatable)
			}
			if val == nil {
				continue
			}
			if err := val.Validate(); err != nil {
				if ve, ok := err.(ValidationErrors); ok {
					combined = append(combined, ve...)
				} else {
					combined = append(combined, FieldError{Field: "_", Rule: "custom", Message: err.Error()})
				}
			}
		}
	}

	if len(combined) > 0 {
		return combined
	}
	return nil
}

func matchesContractPrefix(field string, refs []contractFieldRef) bool {
	for _, ref := range refs {
		if field == ref.prefix || strings.HasPrefix(field, ref.prefix+".") || strings.HasPrefix(field, ref.prefix+"[") {
			return true
		}
	}
	return false
}

func fieldByIndexExisting(v reflect.Value, index []int) reflect.Value {
	for _, i := range index {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return reflect.Value{}
			}
			v = v.Elem()
		}
		v = v.Field(i)
	}
	return v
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
