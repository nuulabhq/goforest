package workflowkit

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Template references look like {{event.data.email}}, {{steps.n2.output.id}}
// or {{steps.n2.output.items[0].name}}. Roots:
//
//	event     the triggering event: {id, name, data, ts}
//	steps     outputs of earlier nodes: steps.<node id>.output
//	run       {id, started_at}
//	workflow  {id, name, version}
//	tenant    {id}
//	incoming  the awaited event, inside a wait_for_event node's match
var refPattern = regexp.MustCompile(`\{\{\s*([^{}]*?)\s*\}\}`)

var refRoots = map[string]bool{"event": true, "steps": true, "run": true, "workflow": true, "tenant": true, "incoming": true}

// Ref is one template reference found in a string.
type Ref struct {
	Raw  string   // the reference text without braces, e.g. "event.data.email"
	Path []string // ["event", "data", "email"]
}

// ParseRefs returns the template references in s.
func ParseRefs(s string) []Ref {
	if !strings.Contains(s, "{{") {
		return nil
	}
	var out []Ref
	for _, m := range refPattern.FindAllStringSubmatch(s, -1) {
		out = append(out, Ref{Raw: m[1], Path: splitPath(m[1])})
	}
	return out
}

// singleRef reports whether s is exactly one reference ("{{ x.y }}").
func singleRef(s string) (Ref, bool) {
	t := strings.TrimSpace(s)
	m := refPattern.FindStringSubmatchIndex(t)
	if m == nil || m[0] != 0 || m[1] != len(t) {
		return Ref{}, false
	}
	raw := t[m[2]:m[3]]
	return Ref{Raw: raw, Path: splitPath(raw)}, true
}

// splitPath splits "a.b[0].c" into ["a", "b", "0", "c"].
func splitPath(p string) []string {
	p = strings.ReplaceAll(p, "[", ".")
	p = strings.ReplaceAll(p, "]", "")
	parts := strings.Split(p, ".")
	out := parts[:0]
	for _, x := range parts {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

func isIndex(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// lookup walks path through decoded JSON.
func lookup(root any, path []string) (any, bool) {
	cur := root
	for _, seg := range path {
		switch t := cur.(type) {
		case map[string]any:
			v, ok := t[seg]
			if !ok {
				return nil, false
			}
			cur = v
		case []any:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(t) {
				if seg == "length" {
					return float64(len(t)), true
				}
				return nil, false
			}
			cur = t[i]
		default:
			return nil, false
		}
	}
	return cur, true
}

// Resolve replaces template references in v (strings, and strings nested in
// maps and slices) using scope. A string that is exactly one reference takes
// the referenced value with its type; references inside longer strings are
// formatted as text (objects as JSON). Unknown references resolve to null /
// the empty string.
func Resolve(v any, scope map[string]any) any {
	switch t := v.(type) {
	case string:
		return resolveString(t, scope)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = Resolve(x, scope)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = Resolve(x, scope)
		}
		return out
	}
	return v
}

func resolveString(s string, scope map[string]any) any {
	if !strings.Contains(s, "{{") {
		return s
	}
	if ref, ok := singleRef(s); ok {
		v, _ := lookup(scope, ref.Path)
		return v
	}
	return refPattern.ReplaceAllStringFunc(s, func(m string) string {
		sub := refPattern.FindStringSubmatch(m)
		v, _ := lookup(scope, splitPath(sub[1]))
		return formatValue(v)
	})
}

func formatValue(v any) string {
	switch t := normalize(v).(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return fmt.Sprint(t)
		}
		return string(b)
	}
}

// eventMap is an event as template data.
func eventMap(e *Event) map[string]any {
	if e == nil {
		return map[string]any{"data": map[string]any{}}
	}
	data := e.Data
	if data == nil {
		data = map[string]any{}
	}
	return map[string]any{"id": e.ID, "name": e.Name, "data": normalize(data), "ts": e.TS.UTC().Format(time.RFC3339Nano)}
}
