package forest

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// OpenAPIConfig configures Forest's automatic OpenAPI 3.1 specification and docs UI.
type OpenAPIConfig struct {
	Title           string
	Version         string
	Description     string
	SpecPath        string // default "/openapi.json"
	DocsPath        string // default "/docs"
	SecuritySchemes map[string]map[string]any
}

// OpenAPISpec generates an OpenAPI 3.1.0 JSON document from all registered routes
// and their typed DTO schemas.
func (a *App) OpenAPISpec() map[string]any {
	title := a.name
	if title == "" {
		title = "Forest API"
	}
	ver := a.version
	if ver == "" {
		ver = "0.1.0"
	}
	desc := ""
	if a.openAPICfg != nil {
		if a.openAPICfg.Title != "" {
			title = a.openAPICfg.Title
		}
		if a.openAPICfg.Version != "" {
			ver = a.openAPICfg.Version
		}
		desc = a.openAPICfg.Description
	}

	paths := make(map[string]map[string]any)
	schemas := make(map[string]any)

	names := make(map[string]int)
	for _, entry := range a.tree.routes {
		if entry.info.Name != "" {
			names[entry.info.Name]++
		}
	}
	for _, entry := range a.tree.routes {
		info := entry.info
		if info.Path == "/openapi.json" || info.Path == "/docs" {
			continue
		}
		oaPath := toOpenAPIPath(info.Path)
		if paths[oaPath] == nil {
			paths[oaPath] = make(map[string]any)
		}

		op := map[string]any{
			"responses": buildResponses(info, schemas),
		}
		if info.Name != "" {
			op["x-forest-route"] = info.Name
			if names[info.Name] == 1 {
				op["operationId"] = info.Name
			}
		}
		if len(info.Constraints) > 0 {
			op["x-forest-constraints"] = maps.Clone(info.Constraints)
		}
		if info.Summary != "" {
			op["summary"] = info.Summary
		} else {
			op["summary"] = fmt.Sprintf("%s %s", info.Method, info.Path)
		}
		if info.Description != "" {
			op["description"] = info.Description
		}
		if len(info.Tags) > 0 {
			op["tags"] = info.Tags
		} else if info.Module != "" {
			op["tags"] = []string{info.Module}
		}
		if info.Deprecated {
			op["deprecated"] = true
		}

		params, reqBody := buildRequestSpec(info, schemas, entry.strictJSON)
		if len(params) > 0 {
			op["parameters"] = params
		}
		if reqBody != nil {
			op["requestBody"] = reqBody
		}
		if len(info.Security) > 0 {
			sec := make([]map[string][]string, 0, len(info.Security))
			for _, s := range info.Security {
				sec = append(sec, map[string][]string{s: {}})
			}
			op["security"] = sec
		} else if info.GuardCount > 0 {
			op["security"] = []map[string][]string{{"bearerAuth": {}}}
		}

		method := strings.ToLower(info.Method)
		if prev, ok := paths[oaPath][method].(map[string]any); ok {
			op = mergeOperationVariants(prev, op)
		}
		paths[oaPath][method] = op
	}

	infoObj := map[string]any{
		"title":   title,
		"version": ver,
	}
	if desc != "" {
		infoObj["description"] = desc
	}

	secSchemes := map[string]map[string]any{
		"bearerAuth": {
			"type":         "http",
			"scheme":       "bearer",
			"bearerFormat": "JWT",
		},
		"apiKeyAuth": {
			"type": "apiKey",
			"in":   "header",
			"name": "X-API-Key",
		},
	}
	if a.openAPICfg != nil {
		for k, v := range a.openAPICfg.SecuritySchemes {
			secSchemes[k] = v
		}
	}

	return map[string]any{
		"openapi": "3.1.0",
		"info":    infoObj,
		"paths":   paths,
		"components": map[string]any{
			"schemas":         schemas,
			"securitySchemes": secSchemes,
		},
	}
}

// OpenAPI permits one operation per path and method. Keep the first
// registration as the default, union the available media types and retain
// all individual contracts (including their own security) for tooling.
func mergeOperationVariants(first, next map[string]any) map[string]any {
	merged := maps.Clone(first)
	variants, _ := first["x-forest-variants"].([]map[string]any)
	if len(variants) == 0 {
		variants = []map[string]any{first}
	}
	merged["x-forest-variants"] = append(variants, next)
	if next["requestBody"] != nil {
		merged["requestBody"] = mergeMedia(first["requestBody"], next["requestBody"])
	}
	responses := maps.Clone(first["responses"].(map[string]any))
	for status, resp := range next["responses"].(map[string]any) {
		responses[status] = mergeMedia(responses[status], resp)
	}
	merged["responses"] = responses
	return merged
}

func mergeMedia(current, extra any) any {
	a, _ := current.(map[string]any)
	b, _ := extra.(map[string]any)
	if a == nil {
		return extra
	}
	content, _ := b["content"].(map[string]any)
	if len(content) == 0 {
		return current
	}
	out := maps.Clone(a)
	union := maps.Clone(content)
	existing, _ := a["content"].(map[string]any)
	maps.Copy(union, existing)
	out["content"] = union
	return out
}

func toOpenAPIPath(p string) string {
	segs := splitPath(p)
	for i, seg := range segs {
		if strings.HasPrefix(seg, ":") {
			segs[i] = "{" + seg[1:] + "}"
		} else if strings.HasPrefix(seg, "*") {
			name := strings.TrimPrefix(seg, "*")
			if name == "" {
				name = "filepath"
			}
			segs[i] = "{" + name + "}"
		}
	}
	if len(segs) == 0 {
		return "/"
	}
	return "/" + strings.Join(segs, "/")
}

func buildRequestSpec(info RouteInfo, schemas map[string]any, strict bool) ([]map[string]any, map[string]any) {
	var params []map[string]any
	seenPathParams := make(map[string]bool)
	builder := &OpenAPISchemaBuilder{schemas: schemas}

	if info.ReqType != nil {
		// 1. Top-level OpenAPIRequestDescriber (e.g. Form[T], Multipart[T], JSONBody[T], custom extractor).
		if !strict {
			if spec, ok := openAPIRequestFromType(info.ReqType, builder); ok {
				params = appendOpenAPIParams(params, spec.Parameters, seenPathParams)
				var reqBody map[string]any
				if spec.RequestBody != nil {
					reqBody = openAPIRequestBodyToMap(spec.RequestBody)
				}
				return appendMissingPathParams(info.Path, params, seenPathParams), reqBody
			}
			if isRequestExtractorType(info.ReqType) {
				return appendMissingPathParams(info.Path, params, seenPathParams), nil
			}
		}

		rt := derefType(info.ReqType)
		if rt.Kind() == reflect.Struct {
			bodyProps := make(map[string]any)
			var bodyRequired []string
			var explicitReqBody map[string]any

			visiting := make(map[reflect.Type]bool)
			var walk func(t reflect.Type)
			walk = func(t reflect.Type) {
				if visiting[t] {
					return
				}
				visiting[t] = true
				defer delete(visiting, t)
				for i := 0; i < t.NumField(); i++ {
					sf := t.Field(i)
					if !sf.IsExported() {
						continue
					}

					// Composable RequestExtractor / OpenAPIRequestDescriber field.
					if spec, ok := openAPIRequestFromType(sf.Type, builder); ok {
						params = appendOpenAPIParams(params, spec.Parameters, seenPathParams)
						if !strict && spec.RequestBody != nil && explicitReqBody == nil {
							explicitReqBody = openAPIRequestBodyToMap(spec.RequestBody)
						}
						continue
					}
					if isRequestExtractorType(sf.Type) {
						continue
					}

					// Anonymous embedded struct (non-extractor, non-time.Time).
					if sf.Anonymous && sf.Type.Kind() == reflect.Struct {
						ft := sf.Type
						if ft != nil && ft.Kind() == reflect.Struct && ft != timeType {
							walk(ft)
							continue
						}
					}

					validateTag := sf.Tag.Get("validate")
					isReq := hasValidateRule(validateTag, "required")

					if pName := sf.Tag.Get("path"); pName != "" && pName != "-" {
						seenPathParams[pName] = true
						params = append(params, buildTagParameter(pName, "path", true, sf, validateTag, schemas))
						continue
					}
					if qName := sf.Tag.Get("query"); qName != "" && qName != "-" {
						params = append(params, buildTagParameter(qName, "query", isReq, sf, validateTag, schemas))
						continue
					}
					if hName := sf.Tag.Get("header"); hName != "" && hName != "-" {
						params = append(params, buildTagParameter(hName, "header", isReq, sf, validateTag, schemas))
						continue
					}
					if cName := sf.Tag.Get("cookie"); cName != "" && cName != "-" {
						params = append(params, buildTagParameter(cName, "cookie", isReq, sf, validateTag, schemas))
						continue
					}

					if strict {
						continue // use the exact field set from the strict decoder below
					}
					jsonTag := sf.Tag.Get("json")
					if jsonTag == "-" {
						continue
					}
					propName, _, _ := strings.Cut(jsonTag, ",")
					if propName == "" {
						propName = sf.Name
					}
					propSchema := typeToSchema(sf.Type, validateTag, schemas)
					applyTagMetadataToSchema(propSchema, sf)
					bodyProps[propName] = propSchema
					if isReq {
						bodyRequired = append(bodyRequired, propName)
					}
				}
			}
			walk(rt)

			if explicitReqBody != nil {
				return appendMissingPathParams(info.Path, params, seenPathParams), explicitReqBody
			}

			if len(bodyProps) > 0 && info.Method != http.MethodGet && info.Method != http.MethodHead {
				schemaName := sanitizeSchemaName(schemaNameFor(rt))
				bodySchema := map[string]any{
					"type":       "object",
					"properties": bodyProps,
				}
				if len(bodyRequired) > 0 {
					bodySchema["required"] = bodyRequired
				}
				media := map[string]any{}
				if schemaName != "" {
					schemas[schemaName] = bodySchema
					media["schema"] = map[string]any{"$ref": "#/components/schemas/" + schemaName}
				} else {
					media["schema"] = bodySchema
				}
				if ex, ok := exampleFromType(info.ReqType); ok {
					media["example"] = ex
				}
				reqBody := map[string]any{
					"required": true,
					"content": map[string]any{
						"application/json": media,
					},
				}
				return appendMissingPathParams(info.Path, params, seenPathParams), reqBody
			}
		}
		if strict {
			media := map[string]any{"schema": strictBodySchema(rt, "", schemas)}
			if ex, ok := exampleFromType(info.ReqType); ok {
				media["example"] = ex
			}
			body := map[string]any{
				"required": true,
				"content": map[string]any{
					"application/json": media,
				},
			}
			return appendMissingPathParams(info.Path, params, seenPathParams), body
		}
	}

	return appendMissingPathParams(info.Path, params, seenPathParams), nil
}

func buildTagParameter(name, in string, required bool, sf reflect.StructField, validateTag string, schemas map[string]any) map[string]any {
	schema := typeToSchema(sf.Type, validateTag, schemas)
	if def := sf.Tag.Get("default"); def != "" {
		schema["default"] = parseTagTypedValue(def, schema)
	}
	param := map[string]any{
		"name":     name,
		"in":       in,
		"required": required,
		"schema":   schema,
	}
	if desc := tagDescription(sf); desc != "" {
		param["description"] = desc
	}
	if ex := sf.Tag.Get("example"); ex != "" {
		param["example"] = parseTagTypedValue(ex, schema)
	}
	return param
}

func appendOpenAPIParams(dst []map[string]any, src []OpenAPIParameter, seenPath map[string]bool) []map[string]any {
	for _, p := range src {
		if p.Name == "" || p.In == "" {
			continue
		}
		if p.In == "path" {
			seenPath[p.Name] = true
		}
		schema := p.Schema
		if schema == nil {
			schema = map[string]any{"type": "string"}
		}
		entry := map[string]any{
			"name":     p.Name,
			"in":       p.In,
			"required": p.Required || p.In == "path",
			"schema":   schema,
		}
		if p.Description != "" {
			entry["description"] = p.Description
		}
		if p.Example != nil {
			entry["example"] = p.Example
		}
		dst = append(dst, entry)
	}
	return dst
}

func openAPIRequestBodyToMap(rb *OpenAPIRequestBody) map[string]any {
	if rb == nil || len(rb.Content) == 0 {
		return nil
	}
	content := make(map[string]any, len(rb.Content))
	for mt, spec := range rb.Content {
		content[mt] = openAPIMediaTypeToMap(spec)
	}
	out := map[string]any{
		"required": rb.Required,
		"content":  content,
	}
	if rb.Description != "" {
		out["description"] = rb.Description
	}
	return out
}

func openAPIMediaTypeToMap(mt OpenAPIMediaType) map[string]any {
	out := map[string]any{}
	if mt.Schema != nil {
		out["schema"] = mt.Schema
	}
	if len(mt.Encoding) > 0 {
		out["encoding"] = mt.Encoding
	}
	if mt.Example != nil {
		out["example"] = mt.Example
	}
	if len(mt.Examples) > 0 {
		out["examples"] = mt.Examples
	}
	return out
}

func openAPIRequestFromType(t reflect.Type, builder *OpenAPISchemaBuilder) (OpenAPIRequestSpec, bool) {
	if t == nil {
		return OpenAPIRequestSpec{}, false
	}
	if t.Implements(openAPIRequestDescriberTyp) {
		if t.Kind() == reflect.Pointer {
			return reflect.New(t.Elem()).Interface().(OpenAPIRequestDescriber).OpenAPIRequest(builder), true
		}
		return reflect.Zero(t).Interface().(OpenAPIRequestDescriber).OpenAPIRequest(builder), true
	}
	base := derefType(t)
	if base != nil && reflect.PointerTo(base).Implements(openAPIRequestDescriberTyp) {
		return reflect.New(base).Interface().(OpenAPIRequestDescriber).OpenAPIRequest(builder), true
	}
	return OpenAPIRequestSpec{}, false
}

func openAPIResponseFromType(t reflect.Type, builder *OpenAPISchemaBuilder, defaultStatus int) (OpenAPIResponseSpec, bool) {
	if t == nil {
		return OpenAPIResponseSpec{}, false
	}
	if t.Implements(openAPIResponseDescriberTyp) {
		if t.Kind() == reflect.Pointer {
			return reflect.New(t.Elem()).Interface().(OpenAPIResponseDescriber).OpenAPIResponse(builder, defaultStatus), true
		}
		return reflect.Zero(t).Interface().(OpenAPIResponseDescriber).OpenAPIResponse(builder, defaultStatus), true
	}
	base := derefType(t)
	if base != nil && reflect.PointerTo(base).Implements(openAPIResponseDescriberTyp) {
		return reflect.New(base).Interface().(OpenAPIResponseDescriber).OpenAPIResponse(builder, defaultStatus), true
	}
	return OpenAPIResponseSpec{}, false
}

func tagDescription(sf reflect.StructField) string {
	if d := sf.Tag.Get("description"); d != "" {
		return d
	}
	return sf.Tag.Get("desc")
}

func applyTagMetadataToSchema(s map[string]any, sf reflect.StructField) {
	if s == nil {
		return
	}
	if desc := tagDescription(sf); desc != "" {
		s["description"] = desc
	}
	if def := sf.Tag.Get("default"); def != "" {
		s["default"] = parseTagTypedValue(def, s)
	}
	if ex := sf.Tag.Get("example"); ex != "" {
		s["example"] = parseTagTypedValue(ex, s)
	}
}

func parseTagTypedValue(raw string, schema map[string]any) any {
	typ, _ := schema["type"].(string)
	switch typ {
	case "boolean":
		if b, err := strconv.ParseBool(raw); err == nil {
			return b
		}
	case "integer":
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return n
		}
	case "number":
		if f, err := strconv.ParseFloat(raw, 64); err == nil {
			return f
		}
	case "array":
		parts := strings.Split(raw, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if s := strings.TrimSpace(p); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return raw
}

// Strict request components stay separate from responses and permissive
// routes, even when the Go type is shared.
func strictBodySchema(t reflect.Type, tag string, schemas map[string]any) map[string]any {
	t = derefType(t)
	if t.Kind() == reflect.Interface || reflect.PointerTo(t).Implements(reflect.TypeFor[json.Unmarshaler]()) {
		if t.PkgPath() == "time" && t.Name() == "Time" {
			return typeToSchema(t, tag, schemas)
		}
		return map[string]any{}
	}
	switch t.Kind() {
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": strictBodySchema(t.Elem(), "", schemas)}
	case reflect.Array, reflect.Slice:
		schema := map[string]any{"type": "array", "items": strictBodySchema(t.Elem(), "", schemas)}
		applyValidateToSchema(schema, tag)
		return schema
	case reflect.Struct:
		props := map[string]any{}
		schema := map[string]any{"type": "object", "additionalProperties": false, "properties": props}
		result := schema
		if name := schemaNameFor(t); name != "" {
			name += ".StrictRequest"
			result = map[string]any{"$ref": "#/components/schemas/" + name}
			if _, ok := schemas[name]; ok {
				return result
			}
			schemas[name] = schema
		}
		var required []string
		for name, field := range strictJSONFields(t) {
			if field.Type == nil {
				continue
			}
			tag := field.Tag.Get("validate")
			props[name] = strictBodySchema(field.Type, tag, schemas)
			if hasValidateRule(tag, "required") {
				required = append(required, name)
			}
		}
		if len(required) != 0 {
			sort.Strings(required)
			schema["required"] = required
		}
		return result
	default:
		return typeToSchema(t, tag, schemas)
	}
}

func appendMissingPathParams(path string, params []map[string]any, seen map[string]bool) []map[string]any {
	for _, seg := range splitPath(path) {
		if name, ok := parseParamSegment(seg); ok && !seen[name] {
			params = append(params, map[string]any{
				"name":     name,
				"in":       "path",
				"required": true,
				"schema":   map[string]any{"type": "string"},
			})
		}
	}
	return params
}

func buildResponses(info RouteInfo, schemas map[string]any) map[string]any {
	defaultCode := http.StatusOK
	if info.Method == http.MethodPost && info.ResType != nil && info.ReqType != nil {
		defaultCode = http.StatusCreated
	} else if info.ResType == nil && info.Method == http.MethodDelete {
		defaultCode = http.StatusNoContent
	}

	statusCode := defaultCode
	resp := map[string]any{
		"description": http.StatusText(statusCode),
	}

	if info.ResType != nil {
		builder := &OpenAPISchemaBuilder{schemas: schemas}
		if spec, ok := openAPIResponseFromType(info.ResType, builder, defaultCode); ok {
			if spec.Status > 0 {
				statusCode = spec.Status
			}
			desc := spec.Description
			if desc == "" {
				desc = http.StatusText(statusCode)
			}
			resp = map[string]any{"description": desc}
			if len(spec.Headers) > 0 {
				hdrs := make(map[string]any, len(spec.Headers))
				for hName, h := range spec.Headers {
					schema := h.Schema
					if schema == nil {
						schema = map[string]any{"type": "string"}
					}
					hObj := map[string]any{"schema": schema}
					if h.Description != "" {
						hObj["description"] = h.Description
					}
					if h.Required {
						hObj["required"] = true
					}
					if h.Example != nil {
						hObj["example"] = h.Example
					}
					hdrs[hName] = hObj
				}
				resp["headers"] = hdrs
			}
			if len(spec.Content) > 0 {
				content := make(map[string]any, len(spec.Content))
				for mt, ms := range spec.Content {
					content[mt] = openAPIMediaTypeToMap(ms)
				}
				resp["content"] = content
			}
		} else if derefType(info.ResType) == streamableFileType {
			spec := downloadOpenAPIResponse("application/octet-stream")
			statusCode = spec.Status
			resp = map[string]any{
				"description": spec.Description,
				"headers": map[string]any{
					"Content-Disposition": map[string]any{
						"description": spec.Headers["Content-Disposition"].Description,
						"schema":      spec.Headers["Content-Disposition"].Schema,
						"example":     spec.Headers["Content-Disposition"].Example,
					},
				},
				"content": map[string]any{
					"application/octet-stream": openAPIMediaTypeToMap(spec.Content["application/octet-stream"]),
				},
			}
		} else {
			media := map[string]any{
				"schema": typeToSchema(info.ResType, "", schemas),
			}
			if ex, ok := exampleFromType(info.ResType); ok {
				media["example"] = ex
			}
			resp["content"] = map[string]any{
				"application/json": media,
			}
		}
	}

	out := map[string]any{strconv.Itoa(statusCode): resp}
	for code, desc := range info.Responses {
		k := strconv.Itoa(code)
		if _, exists := out[k]; !exists {
			out[k] = map[string]any{"description": desc}
		}
	}
	return out
}

func typeToSchema(t reflect.Type, validateTag string, schemas map[string]any) map[string]any {
	t = derefType(t)
	if t == nil {
		return map[string]any{"type": "object"}
	}
	if t.PkgPath() == "time" && t.Name() == "Time" {
		return map[string]any{"type": "string", "format": "date-time"}
	}

	var s map[string]any
	switch t.Kind() {
	case reflect.String:
		s = map[string]any{"type": "string"}
	case reflect.Bool:
		s = map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		s = map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		s = map[string]any{"type": "number"}
	case reflect.Slice, reflect.Array:
		s = map[string]any{
			"type":  "array",
			"items": typeToSchema(t.Elem(), "", schemas),
		}
	case reflect.Map:
		s = map[string]any{
			"type":                 "object",
			"additionalProperties": typeToSchema(t.Elem(), "", schemas),
		}
	case reflect.Struct:
		name := sanitizeSchemaName(schemaNameFor(t))
		if name != "" {
			if _, exists := schemas[name]; !exists {
				// Placeholder prevents infinite recursion on self-referential structs
				schemas[name] = map[string]any{"type": "object"}
				schemas[name] = structToSchema(t, schemas)
			}
			return map[string]any{"$ref": "#/components/schemas/" + name}
		}
		return structToSchema(t, schemas)
	default:
		s = map[string]any{"type": "object"}
	}

	applyValidateToSchema(s, validateTag)
	return s
}

func structToSchema(t reflect.Type, schemas map[string]any) map[string]any {
	props := make(map[string]any)
	var req []string
	visiting := make(map[reflect.Type]bool)
	var walk func(rt reflect.Type)
	walk = func(rt reflect.Type) {
		if visiting[rt] {
			return
		}
		visiting[rt] = true
		defer delete(visiting, rt)
		for i := 0; i < rt.NumField(); i++ {
			sf := rt.Field(i)
			if !sf.IsExported() {
				continue
			}
			jsonTag := sf.Tag.Get("json")
			if jsonTag == "-" {
				continue
			}
			if sf.Anonymous && jsonTag == "" {
				ft := derefType(sf.Type)
				if ft != nil && ft.Kind() == reflect.Struct && ft != timeType {
					walk(ft)
					continue
				}
			}
			name, _, _ := strings.Cut(jsonTag, ",")
			if name == "" {
				name = sf.Name
			}
			vTag := sf.Tag.Get("validate")
			propSchema := typeToSchema(sf.Type, vTag, schemas)
			applyTagMetadataToSchema(propSchema, sf)
			props[name] = propSchema
			if hasValidateRule(vTag, "required") {
				req = append(req, name)
			}
		}
	}
	walk(t)
	out := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(req) > 0 {
		out["required"] = req
	}
	return out
}

func applyValidateToSchema(s map[string]any, tag string) {
	if tag == "" {
		return
	}
	typ, _ := s["type"].(string)
	for _, raw := range strings.Split(tag, ",") {
		rule := strings.TrimSpace(raw)
		name, param, _ := strings.Cut(rule, "=")
		switch name {
		case "email":
			s["format"] = "email"
		case "url":
			s["format"] = "uri"
		case "uuid":
			s["format"] = "uuid"
		case "oneof":
			s["enum"] = strings.Fields(param)
		case "min":
			if n, err := strconv.ParseFloat(param, 64); err == nil {
				switch typ {
				case "string":
					s["minLength"] = int(n)
				case "array":
					s["minItems"] = int(n)
				case "integer", "number":
					s["minimum"] = n
				}
			}
		case "max":
			if n, err := strconv.ParseFloat(param, 64); err == nil {
				switch typ {
				case "string":
					s["maxLength"] = int(n)
				case "array":
					s["maxItems"] = int(n)
				case "integer", "number":
					s["maximum"] = n
				}
			}
		}
	}
}

func hasValidateRule(tag, target string) bool {
	for _, r := range strings.Split(tag, ",") {
		if strings.TrimSpace(r) == target {
			return true
		}
	}
	return false
}

func derefType(t reflect.Type) reflect.Type {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func schemaNameFor(t reflect.Type) string {
	if t.Name() == "" {
		return ""
	}
	return t.Name()
}

func mustAtoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func openAPIDocsHTML(title, specPath string) string {
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>%s — Forest API Docs</title>
  <style>
    :root { --bg:#0f1b17; --card:#162621; --border:#243d35; --text:#ecfdf5; --muted:#94a3b8; --accent:#10b981; }
    * { box-sizing: border-box; }
    body { margin:0; font-family: ui-sans-serif, system-ui, -apple-system, sans-serif; background:var(--bg); color:var(--text); }
    header { padding: 18px 28px; border-bottom: 1px solid var(--border); display:flex; flex-wrap:wrap; align-items:center; justify-content:space-between; gap:12px; }
    header h1 { margin:0; font-size:20px; letter-spacing:-0.01em; }
    header a { color:var(--accent); text-decoration:none; font-size:13px; }
    .toolbar { max-width:980px; margin:18px auto 0; padding:0 24px; display:flex; flex-wrap:wrap; gap:10px; }
    .toolbar input { background:var(--card); border:1px solid var(--border); color:var(--text); padding:8px 12px; border-radius:8px; font-size:13px; flex:1; min-width:180px; }
    main { max-width:980px; margin:18px auto; padding:0 24px 64px; }
    .route { background:var(--card); border:1px solid var(--border); border-radius:10px; margin-bottom:12px; overflow:hidden; }
    .route-head { padding:13px 16px; display:flex; align-items:center; justify-content:space-between; cursor:pointer; font-family:ui-monospace,monospace; }
    .route-left { display:flex; align-items:center; gap:10px; flex-wrap:wrap; }
    .badge { font-weight:700; font-size:11px; padding:3px 8px; border-radius:6px; text-transform:uppercase; }
    .get { background:#065f46; color:#a7f3d0; }
    .post { background:#1d4ed8; color:#bfdbfe; }
    .put,.patch { background:#92400e; color:#fde68a; }
    .delete { background:#991b1b; color:#fecaca; }
    .summary { color:var(--muted); font-size:12px; font-family:ui-sans-serif,system-ui,sans-serif; }
    .try-panel { display:none; padding:14px 16px; border-top:1px solid var(--border); background:#111f1a; }
    .try-panel.open { display:block; }
    .field { margin-bottom:10px; }
    .field label { display:block; font-size:12px; color:var(--muted); margin-bottom:4px; }
    .field input, .field textarea { width:100%%; background:#0a1310; color:var(--text); border:1px solid var(--border); border-radius:6px; padding:8px; font-family:ui-monospace,monospace; font-size:12px; }
    button.send { background:var(--accent); color:#052e16; font-weight:700; border:none; border-radius:6px; padding:7px 14px; cursor:pointer; font-size:12px; }
    pre { background:#0a1310; padding:12px; border-radius:8px; overflow:auto; font-size:12px; border:1px solid var(--border); margin-top:10px; }
  </style>
</head>
<body>
  <header>
    <h1>🌲 %s</h1>
    <a href="%s" target="_blank">OpenAPI 3.1 JSON →</a>
  </header>
  <div class="toolbar">
    <input id="filter" type="search" placeholder="Filter routes..." oninput="render()" />
    <input id="bearer" type="password" placeholder="Bearer JWT (optional)" />
    <input id="apikey" type="password" placeholder="X-API-Key (optional)" />
  </div>
  <main id="app">Loading API specification...</main>
  <script>
    let SPEC = null;
    function esc(s) { return String(s).replace(/[&<>"]/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;'}[c])); }
    function toggle(id) { document.getElementById(id).classList.toggle('open'); }
    async function sendReq(idx, method, pathTmpl) {
      const box = document.getElementById('try-' + idx);
      let url = pathTmpl;
      const q = new URLSearchParams();
      box.querySelectorAll('[data-pin]').forEach(inp => {
        const val = inp.value;
        if (inp.dataset.pin === 'path') url = url.replace('{' + inp.dataset.pname + '}', encodeURIComponent(val));
        else if (inp.dataset.pin === 'query' && val !== '') q.set(inp.dataset.pname, val);
      });
      if ([...q].length) url += '?' + q.toString();
      const headers = {};
      box.querySelectorAll('[data-pin="header"]').forEach(inp => {
        if (inp.value !== '') headers[inp.dataset.pname] = inp.value;
      });
      const bearer = document.getElementById('bearer').value.trim();
      const apikey = document.getElementById('apikey').value.trim();
      if (bearer) headers['Authorization'] = 'Bearer ' + bearer;
      if (apikey) headers['X-API-Key'] = apikey;
      const opts = { method: method.toUpperCase(), headers };
      const mediaType = box.dataset.media || '';
      if (mediaType === 'multipart/form-data') {
        const fd = new FormData();
        box.querySelectorAll('[data-fpart]').forEach(inp => {
          if (inp.type === 'file') {
            for (const f of inp.files) fd.append(inp.dataset.fpart, f);
          } else if (inp.value !== '') {
            fd.append(inp.dataset.fpart, inp.value);
          }
        });
        opts.body = fd;
      } else if (mediaType === 'application/x-www-form-urlencoded') {
        const form = new URLSearchParams();
        box.querySelectorAll('[data-fpart]').forEach(inp => {
          if (inp.value !== '') form.append(inp.dataset.fpart, inp.value);
        });
        headers['Content-Type'] = 'application/x-www-form-urlencoded';
        opts.body = form.toString();
      } else {
        const fileEl = box.querySelector('input[data-binary]');
        if (fileEl && fileEl.files.length) {
          headers['Content-Type'] = mediaType;
          opts.body = fileEl.files[0];
        }
        const bodyEl = box.querySelector('textarea[data-rawbody]');
        if (bodyEl && bodyEl.value.trim()) {
          headers['Content-Type'] = mediaType || 'application/json';
          opts.body = bodyEl.value;
        }
      }
      const out = document.getElementById('res-' + idx);
      const t0 = performance.now();
      try {
        const res = await fetch(url, opts);
        const ms = Math.round(performance.now() - t0);
        const ct = res.headers.get('content-type') || '';
        const disp = res.headers.get('content-disposition') || '';
        if (/^attachment\b/i.test(disp) || (ct && !/^(text\/|[^;]*(json|xml|javascript|urlencoded))/i.test(ct))) {
          const blob = await res.blob();
          out.textContent = 'HTTP ' + res.status + ' · ' + ct + ' · ' + blob.size + ' bytes\n';
          const save = document.createElement('button');
          save.className = 'send';
          save.textContent = 'Download response';
          save.onclick = () => {
            const a = document.createElement('a');
            a.href = URL.createObjectURL(blob);
            a.download = 'response';
            a.click();
            setTimeout(() => URL.revokeObjectURL(a.href), 60000);
          };
          out.append(save);
          return;
        }
        const txt = await res.text();
        let pretty = txt;
        if (ct.includes('json')) {
          try { pretty = JSON.stringify(JSON.parse(txt), null, 2); } catch {}
        }
        const meta = [ct ? 'Content-Type: ' + ct : '', disp ? 'Content-Disposition: ' + disp : ''].filter(Boolean).join('\n');
        out.textContent = 'HTTP ' + res.status + ' (' + ms + ' ms)' + (meta ? '\n' + meta : '') + '\n\n' + pretty;
      } catch (e) {
        out.textContent = 'Request failed: ' + e.message;
      }
    }
    function resolveSchema(s) {
      if (!s) return {};
      if (s.$ref && SPEC && SPEC.components && SPEC.components.schemas) {
        const name = s.$ref.replace('#/components/schemas/', '');
        return SPEC.components.schemas[name] || {};
      }
      return s;
    }
    function renderBodyBox(rb) {
      if (!rb || !rb.content) return { media: '', html: '' };
      const entries = Object.entries(rb.content);
      if (!entries.length) return { media: '', html: '' };
      const [media, spec] = entries[0];
      if (media === 'multipart/form-data' || media === 'application/x-www-form-urlencoded') {
        const schema = resolveSchema(spec.schema);
        const props = schema.properties || {};
        const fields = Object.entries(props).map(([name, prop]) => {
          const isBin = prop.format === 'binary' || (prop.type === 'array' && prop.items && prop.items.format === 'binary');
          if (media === 'multipart/form-data' && isBin) {
            const mult = prop.type === 'array' ? ' multiple' : '';
            return '<div class="field"><label>' + esc(name) + ' (file)</label><input type="file" data-fpart="' + esc(name) + '"' + mult + ' /></div>';
          }
          const ph = prop.example !== undefined ? String(prop.example) : name;
          return '<div class="field"><label>' + esc(name) + ' (' + esc(media) + ')</label><input data-fpart="' + esc(name) + '" placeholder="' + esc(ph) + '" /></div>';
        }).join('');
        return { media, html: fields };
      }
      if (resolveSchema(spec.schema).format === 'binary' || media === 'application/octet-stream') {
        return { media, html: '<div class="field"><label>File (' + esc(media) + ')</label><input type="file" data-binary /></div>' };
      }
      const initial = spec.example !== undefined ? (typeof spec.example === 'string' ? spec.example : JSON.stringify(spec.example, null, 2)) : (media === 'application/json' ? '{}' : '');
      return { media, html: '<div class="field"><label>Body (' + esc(media) + ')</label><textarea data-rawbody="1" rows="4">' + esc(initial) + '</textarea></div>' };
    }
    function render() {
      if (!SPEC) return;
      const needle = document.getElementById('filter').value.trim().toLowerCase();
      const el = document.getElementById('app');
      const items = [];
      let idx = 0;
      for (const [path, methods] of Object.entries(SPEC.paths || {})) {
        for (const [method, primary] of Object.entries(methods)) for (const op of primary["x-forest-variants"] || [primary]) {
          const hay = (method + ' ' + path + ' ' + (op.summary || '')).toLowerCase();
          if (needle && !hay.includes(needle)) continue;
          const id = idx++;
          const params = (op.parameters || []).map(p =>
            '<div class="field"><label>' + esc(p.name) + ' (' + esc(p.in) + ')</label>' +
            '<input data-pin="' + esc(p.in) + '" data-pname="' + esc(p.name) + '" placeholder="' + esc(p.example !== undefined ? String(p.example) : p.name) + '" /></div>'
          ).join('');
          const body = renderBodyBox(op.requestBody);
          items.push('<div class="route">' +
            '<div class="route-head" onclick="toggle(\'try-' + id + '\')">' +
              '<div class="route-left"><span class="badge ' + esc(method) + '">' + esc(method) + '</span><strong>' + esc(path) + '</strong>' +
              (op.summary ? '<span class="summary">' + esc(op.summary) + '</span>' : '') + '</div>' +
              '<span class="summary">Try it ▾</span></div>' +
            '<div class="try-panel" id="try-' + id + '" data-media="' + esc(body.media) + '">' + params + body.html +
              '<button class="send" onclick="sendReq(' + id + ',\'' + esc(method) + '\',\'' + esc(path) + '\')">Send Request</button>' +
              '<pre id="res-' + id + '">Click Send Request to test this endpoint.</pre></div></div>');
        }
      }
      el.innerHTML = items.length ? items.join('') : '<p>No matching routes.</p>';
    }
    fetch(%q).then(r => r.json()).then(spec => { SPEC = spec; render(); });
  </script>
</body>
</html>`, title, title, specPath, specPath)
}
