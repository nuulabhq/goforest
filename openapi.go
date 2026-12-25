package forest

import (
	"encoding/json"
	"fmt"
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

		paths[oaPath][strings.ToLower(info.Method)] = op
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

	if info.ReqType != nil {
		rt := derefType(info.ReqType)
		if rt.Kind() == reflect.Struct {
			bodyProps := make(map[string]any)
			var bodyRequired []string

			for i := 0; i < rt.NumField(); i++ {
				sf := rt.Field(i)
				if !sf.IsExported() {
					continue
				}
				validateTag := sf.Tag.Get("validate")
				isReq := hasValidateRule(validateTag, "required")

				if pName := sf.Tag.Get("path"); pName != "" && pName != "-" {
					seenPathParams[pName] = true
					params = append(params, map[string]any{
						"name":     pName,
						"in":       "path",
						"required": true,
						"schema":   typeToSchema(sf.Type, validateTag, schemas),
					})
					continue
				}
				if qName := sf.Tag.Get("query"); qName != "" && qName != "-" {
					params = append(params, map[string]any{
						"name":     qName,
						"in":       "query",
						"required": isReq,
						"schema":   typeToSchema(sf.Type, validateTag, schemas),
					})
					continue
				}
				if hName := sf.Tag.Get("header"); hName != "" && hName != "-" {
					params = append(params, map[string]any{
						"name":     hName,
						"in":       "header",
						"required": isReq,
						"schema":   typeToSchema(sf.Type, validateTag, schemas),
					})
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
				bodyProps[propName] = typeToSchema(sf.Type, validateTag, schemas)
				if isReq {
					bodyRequired = append(bodyRequired, propName)
				}
			}

			if len(bodyProps) > 0 && info.Method != http.MethodGet && info.Method != http.MethodHead {
				schemaName := schemaNameFor(rt)
				bodySchema := map[string]any{
					"type":       "object",
					"properties": bodyProps,
				}
				if len(bodyRequired) > 0 {
					bodySchema["required"] = bodyRequired
				}
				if schemaName != "" {
					schemas[schemaName] = bodySchema
					reqBody := map[string]any{
						"required": true,
						"content": map[string]any{
							"application/json": map[string]any{
								"schema": map[string]any{"$ref": "#/components/schemas/" + schemaName},
							},
						},
					}
					return appendMissingPathParams(info.Path, params, seenPathParams), reqBody
				}
				reqBody := map[string]any{
					"required": true,
					"content": map[string]any{
						"application/json": map[string]any{"schema": bodySchema},
					},
				}
				return appendMissingPathParams(info.Path, params, seenPathParams), reqBody
			}
		}
		if strict {
			body := map[string]any{
				"required": true,
				"content": map[string]any{
					"application/json": map[string]any{"schema": strictBodySchema(rt, "", schemas)},
				},
			}
			return appendMissingPathParams(info.Path, params, seenPathParams), body
		}
	}

	return appendMissingPathParams(info.Path, params, seenPathParams), nil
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
	status := "200"
	if info.Method == http.MethodPost && info.ResType != nil {
		status = "201"
	} else if info.ResType == nil && info.Method == http.MethodDelete {
		status = "204"
	}

	resp := map[string]any{
		"description": http.StatusText(mustAtoi(status)),
	}
	if info.ResType != nil {
		resp["content"] = map[string]any{
			"application/json": map[string]any{
				"schema": typeToSchema(info.ResType, "", schemas),
			},
		}
	}
	out := map[string]any{status: resp}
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
		name := schemaNameFor(t)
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
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}
		jsonTag := sf.Tag.Get("json")
		if jsonTag == "-" {
			continue
		}
		name, _, _ := strings.Cut(jsonTag, ",")
		if name == "" {
			name = sf.Name
		}
		vTag := sf.Tag.Get("validate")
		props[name] = typeToSchema(sf.Type, vTag, schemas)
		if hasValidateRule(vTag, "required") {
			req = append(req, name)
		}
	}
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
      const bearer = document.getElementById('bearer').value.trim();
      const apikey = document.getElementById('apikey').value.trim();
      if (bearer) headers['Authorization'] = 'Bearer ' + bearer;
      if (apikey) headers['X-API-Key'] = apikey;
      const bodyEl = box.querySelector('textarea');
      const opts = { method: method.toUpperCase(), headers };
      if (bodyEl && bodyEl.value.trim()) {
        headers['Content-Type'] = 'application/json';
        opts.body = bodyEl.value;
      }
      const out = document.getElementById('res-' + idx);
      const t0 = performance.now();
      try {
        const res = await fetch(url, opts);
        const ms = Math.round(performance.now() - t0);
        const txt = await res.text();
        let pretty = txt;
        try { pretty = JSON.stringify(JSON.parse(txt), null, 2); } catch {}
        out.textContent = 'HTTP ' + res.status + ' (' + ms + ' ms)\n\n' + pretty;
      } catch (e) {
        out.textContent = 'Request failed: ' + e.message;
      }
    }
    function render() {
      if (!SPEC) return;
      const needle = document.getElementById('filter').value.trim().toLowerCase();
      const el = document.getElementById('app');
      const items = [];
      let idx = 0;
      for (const [path, methods] of Object.entries(SPEC.paths || {})) {
        for (const [method, op] of Object.entries(methods)) {
          const hay = (method + ' ' + path + ' ' + (op.summary || '')).toLowerCase();
          if (needle && !hay.includes(needle)) continue;
          const id = idx++;
          const params = (op.parameters || []).map(p =>
            '<div class="field"><label>' + esc(p.name) + ' (' + esc(p.in) + ')</label>' +
            '<input data-pin="' + esc(p.in) + '" data-pname="' + esc(p.name) + '" placeholder="' + esc(p.name) + '" /></div>'
          ).join('');
          const bodyBox = op.requestBody ? '<div class="field"><label>JSON Body</label><textarea rows="4">{}</textarea></div>' : '';
          items.push('<div class="route">' +
            '<div class="route-head" onclick="toggle(\'try-' + id + '\')">' +
              '<div class="route-left"><span class="badge ' + esc(method) + '">' + esc(method) + '</span><strong>' + esc(path) + '</strong>' +
              (op.summary ? '<span class="summary">' + esc(op.summary) + '</span>' : '') + '</div>' +
              '<span class="summary">Try it ▾</span></div>' +
            '<div class="try-panel" id="try-' + id + '">' + params + bodyBox +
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
