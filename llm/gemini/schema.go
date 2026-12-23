package gemini

import (
	"encoding/json"
	"fmt"
	"strings"
)

// allowedSchemaKeys is the OpenAPI subset accepted by Gemini's Schema object
// (responseSchema and functionDeclarations[].parameters).
var allowedSchemaKeys = map[string]bool{
	"type": true, "format": true, "title": true, "description": true, "nullable": true,
	"enum": true, "items": true, "minItems": true, "maxItems": true, "properties": true,
	"required": true, "propertyOrdering": true, "anyOf": true, "minimum": true, "maximum": true,
	"minLength": true, "maxLength": true, "pattern": true, "example": true, "default": true,
}

// SanitizeSchema converts a JSON Schema into the subset Gemini accepts:
// unsupported keywords (additionalProperties, $schema, $id, ...) are dropped,
// local $refs are inlined, ["T","null"] types become nullable, const/oneOf are
// rewritten to enum/anyOf, and required is limited to declared properties.
// It returns nil for a nil schema.
func SanitizeSchema(schema any) map[string]any {
	if schema == nil {
		return nil
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil
	}
	var root map[string]any
	if json.Unmarshal(raw, &root) != nil {
		return nil
	}
	defs := map[string]any{}
	for _, key := range []string{"$defs", "definitions"} {
		if d, ok := root[key].(map[string]any); ok {
			for name, v := range d {
				defs["#/"+key+"/"+name] = v
			}
		}
	}
	out, _ := sanitizeNode(root, defs, 0).(map[string]any)
	return out
}

func sanitizeNode(n any, defs map[string]any, depth int) any {
	m, ok := n.(map[string]any)
	if !ok {
		return n
	}
	if depth > 16 {
		return map[string]any{"type": "string"}
	}
	if ref, ok := m["$ref"].(string); ok {
		if target, ok := defs[ref]; ok {
			resolved := sanitizeNode(target, defs, depth+1).(map[string]any)
			if d, ok := m["description"].(string); ok && d != "" {
				resolved["description"] = d
			}
			return resolved
		}
		return map[string]any{"type": "string"}
	}

	out := map[string]any{}
	for k, v := range m {
		switch k {
		case "type":
			switch t := v.(type) {
			case string:
				out["type"] = t
			case []any:
				for _, x := range t {
					if s, _ := x.(string); s == "null" {
						out["nullable"] = true
					} else if s != "" && out["type"] == nil {
						out["type"] = s
					}
				}
			}
		case "const":
			out["enum"] = []any{fmt.Sprint(v)}
		case "oneOf", "anyOf":
			if arr, ok := v.([]any); ok {
				var alts []any
				for _, a := range arr {
					if am, ok := a.(map[string]any); ok {
						if t, _ := am["type"].(string); t == "null" && len(am) == 1 {
							out["nullable"] = true
							continue
						}
					}
					alts = append(alts, sanitizeNode(a, defs, depth+1))
				}
				if len(alts) == 1 {
					for ak, av := range alts[0].(map[string]any) {
						if _, exists := out[ak]; !exists {
							out[ak] = av
						}
					}
				} else if len(alts) > 1 {
					out["anyOf"] = alts
				}
			}
		case "properties":
			if props, ok := v.(map[string]any); ok {
				clean := make(map[string]any, len(props))
				for pk, pv := range props {
					clean[pk] = sanitizeNode(pv, defs, depth+1)
				}
				out["properties"] = clean
			}
		case "items":
			if _, ok := v.(map[string]any); ok {
				out["items"] = sanitizeNode(v, defs, depth+1)
			}
		case "enum":
			if arr, ok := v.([]any); ok {
				strs := make([]any, 0, len(arr))
				allStrings := true
				for _, e := range arr {
					s, isStr := e.(string)
					if !isStr {
						allStrings = false
						s = fmt.Sprint(e)
					}
					strs = append(strs, s)
				}
				if allStrings {
					out["enum"] = strs
				} else {
					desc, _ := m["description"].(string)
					out["description"] = strings.TrimSpace(fmt.Sprintf("%s (one of: %v)", desc, arr))
				}
			}
		default:
			if allowedSchemaKeys[k] {
				if _, set := out[k]; !set {
					out[k] = v
				}
			}
		}
	}

	if enum, ok := out["enum"]; ok && enum != nil {
		if t, _ := out["type"].(string); t == "" || t == "string" {
			out["type"] = "string"
		}
	}
	if props, ok := out["properties"].(map[string]any); ok {
		if out["type"] == nil {
			out["type"] = "object"
		}
		if req, ok := out["required"].([]any); ok {
			kept := make([]any, 0, len(req))
			for _, r := range req {
				if s, _ := r.(string); props[s] != nil {
					kept = append(kept, s)
				}
			}
			if len(kept) > 0 {
				out["required"] = kept
			} else {
				delete(out, "required")
			}
		}
	} else {
		delete(out, "required")
	}
	return out
}
