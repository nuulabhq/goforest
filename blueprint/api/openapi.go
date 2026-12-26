package api

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/nuulabhq/goforest/blueprint"
)

// OpenAPI describes the REST contract using the same endpoint inventory as
// Register. Database-only and sensitive fields do not appear in components.
func OpenAPI(input blueprint.Document) (map[string]any, error) {
	doc, err := prepare(input)
	if err != nil {
		return nil, err
	}
	schemas, paths := record{}, record{}
	for _, name := range keys(doc.Models) {
		m := doc.Models[name]
		if !CanRead(m) {
			continue
		}
		properties := record{}
		for _, k := range m.Policy.Fields {
			properties[k] = fieldSchema(m.Fields[k])
		}
		for alias, rel := range m.Relations {
			if !CanRead(doc.Models[rel.Model]) {
				continue
			}
			ref := record{"$ref": "#/components/schemas/" + rel.Model}
			if many(rel) {
				properties[alias] = record{"type": "array", "items": ref}
			} else {
				properties[alias] = record{"anyOf": []record{ref, {"type": "null"}}}
			}
		}
		schemas[name] = record{"type": "object", "properties": properties, "required": m.Policy.Fields, "additionalProperties": false}
		if !CanWrite(m) {
			continue
		}
		input := record{}
		var required []string
		for _, k := range m.Policy.Writable {
			f := m.Fields[k]
			input[k] = fieldSchema(f)
			if !f.Nullable && f.Default == "" {
				required = append(required, k)
			}
		}
		schemas[name+"Update"] = record{"type": "object", "properties": input, "additionalProperties": false, "minProperties": 1}
		if CanCreate(m) {
			schema := record{"type": "object", "properties": input, "additionalProperties": false}
			if len(required) > 0 {
				schema["required"] = required
			}
			schemas[name+"Create"] = schema
		}
	}
	for _, ep := range endpoints(doc) {
		path := strings.Replace(ep.path, ":id", "{id}", 1)
		if paths[path] == nil {
			paths[path] = record{}
		}
		paths[path].(record)[strings.ToLower(ep.method)] = ep.operation(doc)
	}
	security := record{"bearerAuth": record{"type": "http", "scheme": "bearer"}}
	return record{"openapi": "3.1.0", "info": record{"title": doc.Name, "version": "1.0.0"}, "paths": paths, "components": record{"schemas": schemas, "securitySchemes": security}}, nil
}

func (e endpoint) operation(doc blueprint.Document) record {
	model := doc.Models[e.model]
	rel := model.Relations[e.relation]
	name := e.model
	if e.relation != "" {
		name = rel.Model
	}
	target := doc.Models[name]
	op := record{"tags": []string{e.model}, "operationId": e.action + e.model}
	if e.relation != "" {
		op["operationId"] = e.action + e.model + "_" + e.relation
	}
	if e.method != "GET" || !slices.Contains(model.Policy.Read, "public") || !slices.Contains(target.Policy.Read, "public") {
		op["security"] = []record{{"bearerAuth": []string{}}}
	}
	var params []record
	if strings.Contains(e.path, ":id") {
		params = append(params, record{"name": "id", "in": "path", "required": true, "schema": record{"type": "string"}, "description": "Primary key in order, comma-separated for composite keys"})
	}
	ref := func(name string) record { return record{"$ref": "#/components/schemas/" + name} }
	content := func(schema record) record { return record{"application/json": record{"schema": schema}} }
	output := ref(name)
	if e.method == "GET" {
		for _, r := range target.Relations {
			if CanRead(doc.Models[r.Model]) {
				params = append(params, record{"in": "query", "name": "include", "description": "Comma-separated relation paths, e.g. orders.items,profile", "schema": record{"type": "string", "maxLength": 4096}})
				break
			}
		}
	} else {
		params = append(params, record{"in": "header", "name": "Idempotency-Key", "description": "Optional unique write key. Requires a configured receipt store.", "schema": record{"type": "string", "minLength": 1, "maxLength": 256}})
	}
	if e.action == "list" || many(rel) {
		var sort []string
		filters := record{}
		for _, k := range target.Policy.Fields {
			sort = append(sort, k, "-"+k)
			filters[k] = fieldSchema(target.Fields[k])
		}
		params = append(params,
			record{"in": "query", "name": "limit", "schema": record{"type": "integer", "minimum": 1, "maximum": 100, "default": 20}},
			record{"in": "query", "name": "offset", "schema": record{"type": "integer", "minimum": 0, "maximum": 1000000, "default": 0}},
			record{"in": "query", "name": "sort", "schema": record{"type": "string", "enum": sort}},
			record{"in": "query", "name": "cursor", "allowEmptyValue": true, "description": "Set to empty on the first request, then use next_cursor with unchanged filters and sort.", "schema": record{"type": "string", "maxLength": maxCursorBytes}},
			record{"in": "query", "name": "where", "description": "JSON object of public field comparisons, including eq, ne, in, gt, gte, lt, lte, isNull and contains.", "content": content(record{"type": "object"})},
			record{"in": "query", "name": "filter", "style": "deepObject", "explode": true, "schema": record{"type": "object", "properties": filters, "additionalProperties": false}},
		)
		output = record{"type": "object", "required": []string{"items", "limit", "offset", "has_more"}, "properties": record{
			"items": record{"type": "array", "items": ref(name)}, "limit": record{"type": "integer"}, "offset": record{"type": "integer"}, "has_more": record{"type": "boolean"}, "next_cursor": record{"type": []string{"string", "null"}},
		}}
	}
	if len(params) > 0 {
		op["parameters"] = params
	}
	if e.action == "create" || e.action == "update" {
		suffix := "Update"
		if e.action == "create" {
			suffix = "Create"
		}
		op["requestBody"] = record{"required": true, "content": content(ref(name + suffix))}
	}
	response := record{"description": http.StatusText(e.status)}
	if e.status != 204 {
		response["content"] = content(output)
	}
	responses := record{strconv.Itoa(e.status): response}
	for _, code := range []int{400, 401, 403, 404, 409, 422, 500, 503} {
		responses[strconv.Itoa(code)] = record{"description": http.StatusText(code)}
	}
	op["responses"] = responses
	return op
}

func fieldSchema(f blueprint.Field) record {
	schema := record{"type": "string"}
	switch kind(f) {
	case "int", "bigint":
		schema["type"] = "integer"
		schema["format"] = "int32"
		if kind(f) == "bigint" {
			schema["format"] = "int64"
		}
	case "bool":
		schema["type"] = "boolean"
	case "float":
		schema["type"] = "number"
	case "decimal":
		schema["pattern"] = decimal.String()
	case "bytes":
		schema["contentEncoding"] = "base64"
	case "datetime":
		schema["format"] = "date-time"
	case "date", "uuid":
		schema["format"] = f.Type
	case "json":
		schema = record{}
	}
	if len(f.Enum) > 0 {
		schema["enum"] = f.Enum
	}
	if f.Nullable {
		return record{"anyOf": []record{schema, {"type": "null"}}}
	}
	return schema
}
