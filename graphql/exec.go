package graphql

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/trace"
)

// Request is a standard GraphQL-over-HTTP JSON request payload.
type Request struct {
	Query         string         `json:"query"`
	OperationName string         `json:"operationName,omitempty"`
	Variables     map[string]any `json:"variables,omitempty"`
	Extensions    map[string]any `json:"extensions,omitempty"`
}

// Response is a spec-compliant GraphQL response envelope.
type Response struct {
	Data       any            `json:"data,omitempty"`
	Errors     []*Error       `json:"errors,omitempty"`
	Extensions map[string]any `json:"extensions,omitempty"`

	// Internal HTTP metadata (not serialized in JSON body).
	OperationType string        `json:"-"`
	CacheMaxAge   time.Duration `json:"-"`
	CacheScope    CacheScope    `json:"-"`
	HTTPStatus    int           `json:"-"`
}

// Error is a structured GraphQL error with path, locations, and extensions.
type Error struct {
	Message    string         `json:"message"`
	Locations  []Location     `json:"locations,omitempty"`
	Path       []any          `json:"path,omitempty"`
	Extensions map[string]any `json:"extensions,omitempty"`
}

func (e *Error) Error() string { return e.Message }

func mergeVariables(op *OperationDef, supplied map[string]any) map[string]any {
	vars := make(map[string]any, len(supplied))
	for k, v := range supplied {
		vars[k] = v
	}
	for _, vd := range op.VariableDefs {
		if _, exists := vars[vd.Name]; !exists && vd.DefaultValue.Kind != ValNull {
			vars[vd.Name] = evalValue(vd.DefaultValue, vars)
		}
	}
	return vars
}

// Execute parses, validates security guardrails, runs Plugins/Middleware/Directives,
// and executes a GraphQL request against Schema.
func (s *Schema) Execute(ctx *forest.Ctx, req Request) *Response {
	s.mu.RLock()
	plugins := append([]Plugin(nil), s.plugins...)
	s.mu.RUnlock()

	finalize := func(resp *Response) *Response {
		if len(resp.Errors) > 0 {
			for _, pl := range plugins {
				pl.OnError(ctx, resp.Errors)
			}
		}
		for _, pl := range plugins {
			pl.WillSendResponse(ctx, resp)
		}
		return resp
	}

	for _, pl := range plugins {
		if err := pl.OnRequest(ctx, &req); err != nil {
			he := forest.AsHTTPError(err)
			return finalize(&Response{
				HTTPStatus: he.Status,
				Errors:     []*Error{{Message: he.Message, Extensions: map[string]any{"code": strings.ToUpper(he.Code), "status": he.Status}}},
			})
		}
	}

	if strings.TrimSpace(req.Query) == "" {
		return finalize(&Response{
			HTTPStatus: 400,
			Errors:     []*Error{{Message: "graphql: query is required", Extensions: map[string]any{"code": "BAD_REQUEST", "status": 400}}},
		})
	}
	doc, err := Parse(req.Query)
	if err != nil {
		return finalize(&Response{
			HTTPStatus: 400,
			Errors:     []*Error{{Message: err.Error(), Extensions: map[string]any{"code": "GRAPHQL_PARSE_FAILED", "status": 400}}},
		})
	}
	for _, pl := range plugins {
		pl.OnParse(ctx, doc)
	}

	op, err := selectOperation(doc, req.OperationName)
	if err != nil {
		return finalize(&Response{
			HTTPStatus: 400,
			Errors:     []*Error{{Message: err.Error(), Extensions: map[string]any{"code": "BAD_REQUEST", "status": 400}}},
		})
	}

	vars := mergeVariables(op, req.Variables)

	// Enforce depth, complexity, alias, and introspection security guardrails before running resolvers
	secErr := s.validateOperation(doc, op, vars)
	for _, pl := range plugins {
		pl.OnValidate(ctx, op, secErr)
	}
	if secErr != nil {
		status := 400
		if st, ok := secErr.Extensions["status"].(int); ok && st > 0 {
			status = st
		}
		return finalize(&Response{HTTPStatus: status, OperationType: op.Type, Errors: []*Error{secErr}})
	}

	for _, pl := range plugins {
		pl.OnExecute(ctx, op)
	}

	// Record Forest trace span when ctx is available
	var sp *trace.Span
	if ctx != nil {
		opLabel := op.Type
		if op.Name != "" {
			opLabel += " " + op.Name
		}
		var reqCtx = ctx.Context()
		reqCtx, sp = trace.Start(reqCtx, trace.KindInternal, "graphql."+opLabel,
			trace.WithAttrs(map[string]any{
				"graphql.operation.type": op.Type,
				"graphql.operation.name": op.Name,
			}),
		)
		ctx.WithContext(reqCtx)
	}

	ex := &executor{
		schema:     s,
		doc:        doc,
		vars:       vars,
		ctx:        ctx,
		cacheScope: CachePublic,
	}

	rootType := "Query"
	var rootFields map[string]*fieldDef
	s.mu.RLock()
	switch op.Type {
	case "query":
		rootFields = s.queries
	case "mutation":
		rootType = "Mutation"
		rootFields = s.mutations
	default:
		s.mu.RUnlock()
		res := &Response{Errors: []*Error{{Message: fmt.Sprintf("graphql: operation type %q not supported", op.Type)}}}
		sp.End(fmt.Errorf("unsupported operation %s", op.Type))
		return res
	}
	s.mu.RUnlock()

	fields := ex.collectFields(rootType, op.Selections)
	data := make(map[string]any, len(fields))

	for _, f := range fields {
		respKey := f.Name
		if f.Alias != "" {
			respKey = f.Alias
		}
		path := []any{respKey}

		// Built-in GraphQL Introspection fields
		switch f.Name {
		case "__typename":
			data[respKey] = rootType
			continue
		case "__schema":
			intro := s.buildIntrospectionSchema()
			data[respKey] = ex.resolveValue(intro, "__Schema", f.Selections, path)
			continue
		case "__type":
			args := ex.evalArgs(f.Arguments)
			typeName, _ := args["name"].(string)
			intro := s.buildIntrospectionTypeByName(typeName)
			data[respKey] = ex.resolveValue(intro, "__Type", f.Selections, path)
			continue
		}

		fd, ok := rootFields[f.Name]
		if !ok {
			ex.addError(fmt.Sprintf("cannot query field %q on type %q", f.Name, rootType), f.Loc, path, "FIELD_NOT_FOUND")
			continue
		}
		if err := ex.checkGuards(fd.guards); err != nil {
			ex.addHTTPError(err, f.Loc, path)
			data[respKey] = nil
			continue
		}
		ex.recordFieldPolicy(rootType, fd)

		args := ex.evalArgs(f.Arguments)
		val, err := ex.invokeFieldWithChain(rootType, f, fd, args, path, func() (any, error) {
			return fd.invoke(ctx, nil, args)
		})
		if err != nil {
			ex.addHTTPError(err, f.Loc, path)
			data[respKey] = nil
			continue
		}
		data[respKey] = ex.resolveValue(val, gqlTypeName(val), f.Selections, path)
	}

	resp := &Response{
		Data:          data,
		Errors:        ex.errors,
		OperationType: op.Type,
		HTTPStatus:    200,
	}
	if op.Type == "query" && len(ex.errors) == 0 && ex.hasCacheHint {
		resp.CacheMaxAge = ex.cacheMaxAge
		resp.CacheScope = ex.cacheScope
	}
	if len(ex.errors) > 0 {
		resp.HTTPStatus = deriveHTTPStatus(ex.errors)
		sp.End(ex.errors[0])
	} else {
		sp.End(nil)
	}
	return finalize(resp)
}

func deriveHTTPStatus(errs []*Error) int {
	for _, e := range errs {
		if e.Extensions != nil {
			if st, ok := e.Extensions["status"].(int); ok && st >= 400 {
				return st
			}
		}
	}
	return 400
}

type executor struct {
	schema       *Schema
	doc          *Document
	vars         map[string]any
	ctx          *forest.Ctx
	mu           sync.Mutex
	errors       []*Error
	hasCacheHint bool
	cacheMaxAge  time.Duration
	cacheScope   CacheScope
}

func (e *executor) recordFieldPolicy(typeName string, fd *fieldDef) {
	if fd == nil {
		return
	}
	if fd.deprecated {
		e.schema.mu.RLock()
		hook := e.schema.security.OnDeprecatedField
		e.schema.mu.RUnlock()
		if hook != nil {
			hook(e.ctx, typeName, fd.name, fd.deprecationReason)
		}
	}
	if fd.cacheMaxAge > 0 {
		e.mu.Lock()
		if !e.hasCacheHint || fd.cacheMaxAge < e.cacheMaxAge {
			e.cacheMaxAge = fd.cacheMaxAge
		}
		e.hasCacheHint = true
		if fd.cacheScope == CachePrivate {
			e.cacheScope = CachePrivate
		}
		e.mu.Unlock()
	}
}

// invokeFieldWithChain wraps a field resolution with global + per-field FieldMiddleware
// and any registered custom query directives (@upper, @mask, etc.).
func (e *executor) invokeFieldWithChain(
	parentType string,
	f *FieldSel,
	fd *fieldDef,
	args map[string]any,
	path []any,
	leaf func() (any, error),
) (any, error) {
	fn := leaf

	// 1. Apply custom field directives (innermost around leaf)
	e.schema.mu.RLock()
	customDirs := e.schema.directives
	globalMW := e.schema.fieldMiddleware
	e.schema.mu.RUnlock()

	if len(f.Directives) > 0 && len(customDirs) > 0 {
		for i := len(f.Directives) - 1; i >= 0; i-- {
			d := f.Directives[i]
			if d.Name == "include" || d.Name == "skip" {
				continue
			}
			if dirFn, ok := customDirs[d.Name]; ok {
				dirArgs := e.evalArgs(d.Arguments)
				next := fn
				fn = func() (any, error) {
					return dirFn(e.ctx, dirArgs, next)
				}
			}
		}
	}

	// 2. Apply per-field & global FieldMiddleware
	var allMW []FieldMiddleware
	if len(globalMW) > 0 {
		allMW = append(allMW, globalMW...)
	}
	if fd != nil && len(fd.middleware) > 0 {
		allMW = append(allMW, fd.middleware...)
	}
	if len(allMW) > 0 {
		info := FieldInfo{
			ParentType: parentType,
			FieldName:  f.Name,
			Path:       path,
			Args:       args,
		}
		for i := len(allMW) - 1; i >= 0; i-- {
			mw := allMW[i]
			next := fn
			fn = func() (any, error) {
				return mw(e.ctx, info, next)
			}
		}
	}

	return fn()
}

func (e *executor) addError(msg string, loc Location, path []any, code string) {
	ge := &Error{Message: msg, Path: append([]any(nil), path...)}
	if loc.Line > 0 {
		ge.Locations = []Location{loc}
	}
	if code != "" {
		ge.Extensions = map[string]any{"code": code}
	}
	e.mu.Lock()
	e.errors = append(e.errors, ge)
	e.mu.Unlock()
}

func (e *executor) addHTTPError(err error, loc Location, path []any) {
	he := forest.AsHTTPError(err)
	ge := &Error{
		Message: err.Error(),
		Path:    append([]any(nil), path...),
		Extensions: map[string]any{
			"code":   strings.ToUpper(he.Code),
			"status": he.Status,
		},
	}
	if he.Details != nil {
		ge.Extensions["details"] = he.Details
	}
	if loc.Line > 0 {
		ge.Locations = []Location{loc}
	}
	e.mu.Lock()
	e.errors = append(e.errors, ge)
	e.mu.Unlock()
}

func (e *executor) checkGuards(guards []forest.Guard) error {
	if len(guards) == 0 || e.ctx == nil {
		return nil
	}
	for _, g := range guards {
		ok, err := g.CanActivate(e.ctx)
		if err != nil {
			return err
		}
		if !ok {
			return forest.Forbidden("forbidden")
		}
	}
	return nil
}

func (e *executor) evalArgs(raw map[string]Value) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		out[k] = evalValue(v, e.vars)
	}
	return out
}

func (e *executor) shouldInclude(dirs []*Directive) bool {
	for _, d := range dirs {
		switch d.Name {
		case "skip":
			if v, ok := d.Arguments["if"]; ok {
				if b, _ := evalValue(v, e.vars).(bool); b {
					return false
				}
			}
		case "include":
			if v, ok := d.Arguments["if"]; ok {
				if b, _ := evalValue(v, e.vars).(bool); !b {
					return false
				}
			}
		}
	}
	return true
}

func (e *executor) collectFields(typeName string, sels []Selection) []*FieldSel {
	var out []*FieldSel
	for _, sel := range sels {
		switch s := sel.(type) {
		case *FieldSel:
			if !e.shouldInclude(s.Directives) {
				continue
			}
			out = append(out, s)
		case *InlineFragment:
			if !e.shouldInclude(s.Directives) {
				continue
			}
			if s.TypeCondition != "" && typeName != "" && s.TypeCondition != typeName {
				continue
			}
			out = append(out, e.collectFields(typeName, s.Selections)...)
		case *FragmentSpread:
			if !e.shouldInclude(s.Directives) {
				continue
			}
			frag, ok := e.doc.Fragments[s.Name]
			if !ok {
				e.addError(fmt.Sprintf("unknown fragment %q", s.Name), s.Loc, nil, "FRAGMENT_NOT_FOUND")
				continue
			}
			if frag.TypeCondition != "" && typeName != "" && frag.TypeCondition != typeName {
				continue
			}
			out = append(out, e.collectFields(typeName, frag.Selections)...)
		}
	}
	return out
}

func (e *executor) resolveValue(val any, typeName string, sels []Selection, path []any) any {
	if val == nil {
		return nil
	}
	rv := reflect.ValueOf(val)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}

	// Custom Scalar serialization takes precedence before struct/slice reflection
	e.schema.mu.RLock()
	scDef := e.schema.scalarsByType[rv.Type()]
	e.schema.mu.RUnlock()
	if scDef != nil && scDef.Serialize != nil {
		serialized, err := scDef.Serialize(rv.Interface())
		if err != nil {
			e.addHTTPError(err, Location{}, path)
			return nil
		}
		return serialized
	}

	// time.Time formats as RFC3339 scalar
	if rv.Type() == reflect.TypeOf(time.Time{}) {
		return rv.Interface().(time.Time).Format(time.RFC3339Nano)
	}

	// Slice / Array: resolve elements concurrently when element type has FieldResolvers
	// so request-scoped DataLoaders coalesce sibling keys into a single batch query.
	if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			return rv.Interface()
		}
		n := rv.Len()
		out := make([]any, n)
		elemT := rv.Type().Elem()
		for elemT.Kind() == reflect.Pointer {
			elemT = elemT.Elem()
		}
		e.schema.mu.RLock()
		hasFieldResolvers := elemT.Kind() == reflect.Struct && len(e.schema.fieldResolvers[elemT]) > 0
		e.schema.mu.RUnlock()

		if n > 1 && len(sels) > 0 && hasFieldResolvers {
			var wg sync.WaitGroup
			wg.Add(n)
			for i := 0; i < n; i++ {
				elem := rv.Index(i).Interface()
				elemPath := append(append([]any(nil), path...), i)
				go func(idx int, v any, p []any) {
					defer wg.Done()
					out[idx] = e.resolveValue(v, gqlTypeName(v), sels, p)
				}(i, elem, elemPath)
			}
			wg.Wait()
			return out
		}
		for i := 0; i < n; i++ {
			elem := rv.Index(i).Interface()
			out[i] = e.resolveValue(elem, gqlTypeName(elem), sels, append(append([]any(nil), path...), i))
		}
		return out
	}

	// No sub-selection: return scalar or raw value directly
	if len(sels) == 0 {
		return rv.Interface()
	}

	// Map projection (used for introspection objects and map[string]any)
	if rv.Kind() == reflect.Map && rv.Type().Key().Kind() == reflect.String {
		fields := e.collectFields(typeName, sels)
		out := make(map[string]any, len(fields))
		for _, f := range fields {
			respKey := f.Name
			if f.Alias != "" {
				respKey = f.Alias
			}
			if f.Name == "__typename" {
				out[respKey] = typeName
				continue
			}
			mv := rv.MapIndex(reflect.ValueOf(f.Name))
			if !mv.IsValid() {
				out[respKey] = nil
				continue
			}
			subVal := mv.Interface()
			out[respKey] = e.resolveValue(subVal, gqlTypeName(subVal), f.Selections, append(path, respKey))
		}
		return out
	}

	// Struct projection + FieldResolver invocation
	if rv.Kind() == reflect.Struct {
		st := rv.Type()
		if typeName == "" {
			typeName = st.Name()
		}
		fields := e.collectFields(typeName, sels)
		out := make(map[string]any, len(fields))

		e.schema.mu.RLock()
		resolvers := e.schema.fieldResolvers[st]
		e.schema.mu.RUnlock()

		for _, f := range fields {
			respKey := f.Name
			if f.Alias != "" {
				respKey = f.Alias
			}
			fieldPath := append(append([]any(nil), path...), respKey)

			if f.Name == "__typename" {
				out[respKey] = typeName
				continue
			}

			// 1. Custom FieldResolver takes precedence
			if resolvers != nil {
				if fd, ok := resolvers[f.Name]; ok {
					if err := e.checkGuards(fd.guards); err != nil {
						e.addHTTPError(err, f.Loc, fieldPath)
						out[respKey] = nil
						continue
					}
					e.recordFieldPolicy(typeName, fd)
					args := e.evalArgs(f.Arguments)
					res, err := e.invokeFieldWithChain(typeName, f, fd, args, fieldPath, func() (any, error) {
						return fd.invoke(e.ctx, rv.Interface(), args)
					})
					if err != nil {
						e.addHTTPError(err, f.Loc, fieldPath)
						out[respKey] = nil
						continue
					}
					out[respKey] = e.resolveValue(res, gqlTypeName(res), f.Selections, fieldPath)
					continue
				}
			}

			// 2. Direct struct field match (supports embedded structs, json/graphql tags, FieldMiddleware & Directives)
			fv, found := findStructField(rv, f.Name)
			if !found {
				e.addError(fmt.Sprintf("cannot query field %q on type %q", f.Name, typeName), f.Loc, fieldPath, "FIELD_NOT_FOUND")
				continue
			}
			subVal, err := e.invokeFieldWithChain(typeName, f, nil, nil, fieldPath, func() (any, error) {
				return fv.Interface(), nil
			})
			if err != nil {
				e.addHTTPError(err, f.Loc, fieldPath)
				out[respKey] = nil
				continue
			}
			out[respKey] = e.resolveValue(subVal, gqlTypeName(subVal), f.Selections, fieldPath)
		}
		return out
	}

	return rv.Interface()
}

func findStructField(rv reflect.Value, name string) (reflect.Value, bool) {
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		sf := rt.Field(i)
		if !sf.IsExported() {
			continue
		}
		if sf.Anonymous && derefType(sf.Type).Kind() == reflect.Struct && !isTimeType(sf.Type) {
			fv := rv.Field(i)
			if fv.Kind() == reflect.Pointer {
				if fv.IsNil() {
					continue
				}
				fv = fv.Elem()
			}
			if sub, ok := findStructField(fv, name); ok {
				return sub, true
			}
			continue
		}
		if gqlFieldName(sf) == name || strings.EqualFold(sf.Name, name) {
			return rv.Field(i), true
		}
	}
	return reflect.Value{}, false
}

func gqlTypeName(v any) string {
	if v == nil {
		return ""
	}
	t := derefType(reflect.TypeOf(v))
	if t == nil {
		return ""
	}
	if t.Kind() == reflect.Struct {
		return t.Name()
	}
	return ""
}

func selectOperation(doc *Document, name string) (*OperationDef, error) {
	if name == "" {
		if len(doc.Operations) == 1 {
			return doc.Operations[0], nil
		}
		return nil, fmt.Errorf("graphql: operationName required when document contains multiple operations")
	}
	for _, op := range doc.Operations {
		if op.Name == name {
			return op, nil
		}
	}
	return nil, fmt.Errorf("graphql: operation %q not found", name)
}

func evalValue(v Value, vars map[string]any) any {
	switch v.Kind {
	case ValNull:
		return nil
	case ValVariable:
		name, _ := v.Raw.(string)
		return vars[name]
	case ValList:
		items, _ := v.Raw.([]Value)
		out := make([]any, len(items))
		for i, item := range items {
			out[i] = evalValue(item, vars)
		}
		return out
	case ValObject:
		obj, _ := v.Raw.(map[string]Value)
		out := make(map[string]any, len(obj))
		for k, val := range obj {
			out[k] = evalValue(val, vars)
		}
		return out
	default:
		return v.Raw
	}
}

/* ───────────────────────── GraphQL Introspection ───────────────────────── */

func (s *Schema) buildIntrospectionSchema() map[string]any {
	types := s.buildAllIntrospectionTypes()
	out := map[string]any{
		"queryType":        map[string]any{"name": "Query"},
		"mutationType":     nil,
		"subscriptionType": nil,
		"types":            types,
		"directives":       []any{},
	}
	s.mu.RLock()
	hasMut := len(s.mutations) > 0
	hasSub := len(s.subscriptions) > 0
	s.mu.RUnlock()
	if hasMut {
		out["mutationType"] = map[string]any{"name": "Mutation"}
	}
	if hasSub {
		out["subscriptionType"] = map[string]any{"name": "Subscription"}
	}
	return out
}

func (s *Schema) buildIntrospectionTypeByName(name string) any {
	for _, t := range s.buildAllIntrospectionTypes() {
		if m, ok := t.(map[string]any); ok && m["name"] == name {
			return m
		}
	}
	return nil
}

func (s *Schema) buildAllIntrospectionTypes() []any {
	s.mu.RLock()
	defer s.mu.RUnlock()

	typeMap := map[string]map[string]any{
		"String":  {"kind": "SCALAR", "name": "String", "description": "UTF-8 character sequence"},
		"Int":     {"kind": "SCALAR", "name": "Int", "description": "Signed 32/64-bit integer"},
		"Float":   {"kind": "SCALAR", "name": "Float", "description": "Signed double-precision floating-point"},
		"Boolean": {"kind": "SCALAR", "name": "Boolean", "description": "true or false"},
		"ID":      {"kind": "SCALAR", "name": "ID", "description": "Unique identifier"},
		"Time":    {"kind": "SCALAR", "name": "Time", "description": "RFC3339 timestamp"},
	}

	var registerStruct func(t reflect.Type, isInput bool)
	registerStruct = func(t reflect.Type, isInput bool) {
		for t != nil && (t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
			t = t.Elem()
		}
		if t == nil || t.Kind() != reflect.Struct || isTimeType(t) || t == reflect.TypeOf(NoArgs{}) || t.Name() == "" {
			return
		}
		name := t.Name()
		kind := "OBJECT"
		if isInput {
			kind = "INPUT_OBJECT"
			if !strings.HasSuffix(name, "Input") {
				name += "Input"
			}
		}
		if _, exists := typeMap[name]; exists {
			return
		}
		entry := map[string]any{"kind": kind, "name": name}
		typeMap[name] = entry

		var fields []any
		var inputFields []any
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			if !sf.IsExported() || gqlFieldName(sf) == "-" {
				continue
			}
			registerStruct(sf.Type, isInput)
			fObj := map[string]any{
				"name": gqlFieldName(sf),
				"type": introspectTypeRef(sf.Type, isInput),
				"args": []any{},
			}
			if isInput {
				inputFields = append(inputFields, fObj)
			} else {
				fields = append(fields, fObj)
			}
		}
		if !isInput {
			if extra, ok := s.fieldResolvers[t]; ok {
				for _, fn := range sortedFieldKeys(extra) {
					fd := extra[fn]
					registerStruct(fd.resType, false)
					fields = append(fields, introspectFieldDef(fd, registerStruct))
				}
			}
			entry["fields"] = fields
		} else {
			entry["inputFields"] = inputFields
		}
	}

	qFields := make([]any, 0, len(s.queries))
	for _, name := range sortedFieldKeys(s.queries) {
		fd := s.queries[name]
		registerStruct(fd.resType, false)
		qFields = append(qFields, introspectFieldDef(fd, registerStruct))
	}
	typeMap["Query"] = map[string]any{"kind": "OBJECT", "name": "Query", "fields": qFields}

	if len(s.mutations) > 0 {
		mFields := make([]any, 0, len(s.mutations))
		for _, name := range sortedFieldKeys(s.mutations) {
			fd := s.mutations[name]
			registerStruct(fd.resType, false)
			mFields = append(mFields, introspectFieldDef(fd, registerStruct))
		}
		typeMap["Mutation"] = map[string]any{"kind": "OBJECT", "name": "Mutation", "fields": mFields}
	}

	if len(s.subscriptions) > 0 {
		subNames := make([]string, 0, len(s.subscriptions))
		for k := range s.subscriptions {
			subNames = append(subNames, k)
		}
		sort.Strings(subNames)
		subFields := make([]any, 0, len(subNames))
		for _, name := range subNames {
			sd := s.subscriptions[name]
			registerStruct(sd.resType, false)
			subFields = append(subFields, introspectFieldDef(&sd.fieldDef, registerStruct))
		}
		typeMap["Subscription"] = map[string]any{"kind": "OBJECT", "name": "Subscription", "fields": subFields}
	}

	for _, sc := range s.scalars {
		typeMap[sc.Name] = map[string]any{"kind": "SCALAR", "name": sc.Name, "description": sc.Description}
	}
	for _, ed := range s.enums {
		vals := make([]any, len(ed.Values))
		for i, v := range ed.Values {
			vals[i] = map[string]any{"name": v.Name, "description": v.Description, "isDeprecated": v.Deprecated}
		}
		typeMap[ed.Name] = map[string]any{"kind": "ENUM", "name": ed.Name, "description": ed.Description, "enumValues": vals}
	}
	for _, id := range s.interfaces {
		poss := make([]any, 0, len(id.Implementors))
		for _, imp := range id.Implementors {
			registerStruct(imp, false)
			poss = append(poss, map[string]any{"kind": "OBJECT", "name": imp.Name()})
		}
		flds := make([]any, len(id.Fields))
		for i, f := range id.Fields {
			flds[i] = map[string]any{"name": f.Name, "args": []any{}, "type": map[string]any{"kind": "SCALAR", "name": strings.TrimSuffix(f.Type, "!")}}
		}
		typeMap[id.Name] = map[string]any{"kind": "INTERFACE", "name": id.Name, "fields": flds, "possibleTypes": poss}
	}
	for _, u := range s.unions {
		poss := make([]any, 0, len(u.Members))
		for _, mem := range u.Members {
			registerStruct(mem, false)
			poss = append(poss, map[string]any{"kind": "OBJECT", "name": mem.Name()})
		}
		typeMap[u.Name] = map[string]any{"kind": "UNION", "name": u.Name, "possibleTypes": poss}
	}

	names := make([]string, 0, len(typeMap))
	for k := range typeMap {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]any, 0, len(names))
	for _, n := range names {
		out = append(out, typeMap[n])
	}
	return out
}

func introspectFieldDef(fd *fieldDef, register func(reflect.Type, bool)) map[string]any {
	args := make([]any, 0, len(fd.args))
	for _, a := range fd.args {
		register(a.Type, true)
		args = append(args, map[string]any{
			"name":        a.Name,
			"description": a.Description,
			"type":        introspectTypeRef(a.Type, true),
		})
	}
	out := map[string]any{
		"name":         fd.name,
		"description":  fd.description,
		"args":         args,
		"type":         introspectTypeRef(fd.resType, false),
		"isDeprecated": fd.deprecated,
	}
	if fd.deprecated && fd.deprecationReason != "" {
		out["deprecationReason"] = fd.deprecationReason
	} else {
		out["deprecationReason"] = nil
	}
	return out
}

func introspectTypeRef(t reflect.Type, isInput bool) map[string]any {
	if t == nil {
		return map[string]any{"kind": "SCALAR", "name": "String"}
	}
	nullable := false
	if t.Kind() == reflect.Pointer {
		nullable = true
		t = t.Elem()
	}
	var inner map[string]any
	switch {
	case isTimeType(t):
		inner = map[string]any{"kind": "SCALAR", "name": "Time"}
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
		inner = map[string]any{"kind": "LIST", "ofType": introspectTypeRef(t.Elem(), isInput)}
	case t.Kind() == reflect.Struct:
		name := t.Name()
		kind := "OBJECT"
		if isInput {
			kind = "INPUT_OBJECT"
			if !strings.HasSuffix(name, "Input") {
				name += "Input"
			}
		}
		inner = map[string]any{"kind": kind, "name": name}
	default:
		scalar := "String"
		switch t.Kind() {
		case reflect.Bool:
			scalar = "Boolean"
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			scalar = "Int"
		case reflect.Float32, reflect.Float64:
			scalar = "Float"
		}
		inner = map[string]any{"kind": "SCALAR", "name": scalar}
	}
	if !nullable {
		return map[string]any{"kind": "NON_NULL", "ofType": inner}
	}
	return inner
}
