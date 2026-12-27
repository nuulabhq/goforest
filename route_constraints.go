package forest

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ParamConstraint validates a single captured path segment during route selection.
// Constraints are part of route matching, not authorization: when a segment does
// not satisfy a constraint, the router continues trying other candidate routes or
// fallbacks.
type ParamConstraint interface {
	MatchParam(value string) bool
}

// ParamConstraintFunc adapts a function to [ParamConstraint].
type ParamConstraintFunc func(value string) bool

// MatchParam invokes f(value).
func (f ParamConstraintFunc) MatchParam(value string) bool {
	if f == nil {
		return false
	}
	return f(value)
}

type namedConstraint struct {
	key        string // empty for non-shareable custom constraints
	label      string // human-readable constraint description for RouteInfo/errors
	constraint ParamConstraint
}

func (nc namedConstraint) match(value string) bool {
	return nc.constraint != nil && nc.constraint.MatchParam(value)
}

type builtinConstraint struct {
	key   string
	label string
	fn    func(string) bool
}

func (b builtinConstraint) MatchParam(value string) bool { return b.fn(value) }
func (b builtinConstraint) constraintKey() string        { return b.key }
func (b builtinConstraint) constraintLabel() string      { return b.label }

type keyedConstraint interface {
	ParamConstraint
	constraintKey() string
	constraintLabel() string
}

type compoundConstraint struct {
	key   string
	label string
	parts []namedConstraint
}

func (c compoundConstraint) MatchParam(value string) bool {
	for _, p := range c.parts {
		if !p.match(value) {
			return false
		}
	}
	return true
}

func wrapConstraint(c ParamConstraint) namedConstraint {
	if c == nil {
		panic("forest: nil path parameter constraint")
	}
	if kc, ok := c.(keyedConstraint); ok {
		return namedConstraint{
			key:        kc.constraintKey(),
			label:      kc.constraintLabel(),
			constraint: c,
		}
	}
	return namedConstraint{
		label:      fmt.Sprintf("%T", c),
		constraint: c,
	}
}

func combineConstraints(a, b namedConstraint) namedConstraint {
	if a.constraint == nil {
		return b
	}
	if b.constraint == nil {
		return a
	}
	key := ""
	if a.key != "" && b.key != "" {
		key = a.key + "&" + b.key
	}
	label := a.label + "&" + b.label
	return namedConstraint{
		key:   key,
		label: label,
		constraint: compoundConstraint{
			key:   key,
			label: label,
			parts: []namedConstraint{a, b},
		},
	}
}

var (
	paramIntConstraint   = builtinConstraint{key: "builtin:int", label: "int", fn: matchIntParam}
	paramUintConstraint  = builtinConstraint{key: "builtin:uint", label: "uint", fn: matchUintParam}
	paramFloatConstraint = builtinConstraint{key: "builtin:float", label: "float", fn: matchFloatParam}
	paramBoolConstraint  = builtinConstraint{key: "builtin:bool", label: "bool", fn: matchBoolParam}
	paramUUIDConstraint  = builtinConstraint{key: "builtin:uuid", label: "uuid", fn: matchUUIDParam}
	paramAlphaConstraint = builtinConstraint{key: "builtin:alpha", label: "alpha", fn: matchAlphaParam}
	paramAlnumConstraint = builtinConstraint{key: "builtin:alnum", label: "alnum", fn: matchAlnumParam}
	paramSlugConstraint  = builtinConstraint{key: "builtin:slug", label: "slug", fn: matchSlugParam}
	paramHexConstraint   = builtinConstraint{key: "builtin:hex", label: "hex", fn: matchHexParam}
	paramDateConstraint  = builtinConstraint{key: "builtin:date", label: "date", fn: matchDateParam}
)

// ParamInt matches signed base-10 64-bit integers (e.g. "0", "42", "-7").
func ParamInt() ParamConstraint { return paramIntConstraint }

// ParamUint matches unsigned base-10 64-bit integers (e.g. "0", "42").
func ParamUint() ParamConstraint { return paramUintConstraint }

// ParamFloat matches finite base-10 floating-point numbers (rejecting NaN, Inf,
// hex floats, and underscores).
func ParamFloat() ParamConstraint { return paramFloatConstraint }

// ParamBool matches lowercase boolean literals ("true" or "false").
func ParamBool() ParamConstraint { return paramBoolConstraint }

// ParamUUID matches canonical 36-character UUID strings (8-4-4-4-12 hex digits).
func ParamUUID() ParamConstraint { return paramUUIDConstraint }

// ParamAlpha matches one or more ASCII letters ([A-Za-z]+).
func ParamAlpha() ParamConstraint { return paramAlphaConstraint }

// ParamAlnum matches one or more ASCII letters or digits ([A-Za-z0-9]+).
func ParamAlnum() ParamConstraint { return paramAlnumConstraint }

// ParamSlug matches lowercase URL slugs ([a-z0-9]+(?:-[a-z0-9]+)*).
func ParamSlug() ParamConstraint { return paramSlugConstraint }

// ParamHex matches one or more hexadecimal characters ([0-9a-fA-F]+).
func ParamHex() ParamConstraint { return paramHexConstraint }

// ParamDate matches valid ISO-8601 calendar dates (YYYY-MM-DD).
func ParamDate() ParamConstraint { return paramDateConstraint }

// ParamOneOf matches any of the supplied exact string values.
func ParamOneOf(values ...string) ParamConstraint {
	set := make(map[string]struct{}, len(values))
	ordered := make([]string, 0, len(values))
	for _, v := range values {
		if v == "" {
			continue
		}
		if _, exists := set[v]; !exists {
			set[v] = struct{}{}
			ordered = append(ordered, v)
		}
	}
	if len(ordered) == 0 {
		panic("forest: ParamOneOf requires at least one non-empty value")
	}
	label := "oneof(" + strings.Join(ordered, "|") + ")"
	key := "oneof:" + strings.Join(ordered, "\x00")
	return builtinConstraint{
		key:   key,
		label: label,
		fn: func(value string) bool {
			_, ok := set[value]
			return ok
		},
	}
}

// CompileParamRegex compiles an anchored regular expression constraint matching
// the entire path segment.
func CompileParamRegex(pattern string) (ParamConstraint, error) {
	if pattern == "" {
		return nil, fmt.Errorf("forest: empty path regex constraint")
	}
	re, err := regexp.Compile(`\A(?:` + pattern + `)\z`)
	if err != nil {
		return nil, fmt.Errorf("forest: invalid path regex %q: %w", pattern, err)
	}
	return builtinConstraint{
		key:   "regex:" + pattern,
		label: pattern,
		fn:    re.MatchString,
	}, nil
}

// ParamRegex compiles an anchored regular expression constraint matching the
// entire path segment. It panics if pattern is invalid.
func ParamRegex(pattern string) ParamConstraint {
	c, err := CompileParamRegex(pattern)
	if err != nil {
		panic(err.Error())
	}
	return c
}

// ParamFunc wraps a custom validation function with a label for introspection.
func ParamFunc(label string, fn func(value string) bool) ParamConstraint {
	if fn == nil {
		panic("forest: ParamFunc requires a non-nil function")
	}
	if strings.TrimSpace(label) == "" {
		label = "custom"
	}
	return builtinConstraint{
		key:   "", // custom closures are never merged across trie branches
		label: label,
		fn:    fn,
	}
}

func matchIntParam(s string) bool {
	if s == "" {
		return false
	}
	start := 0
	if s[0] == '-' {
		if len(s) == 1 {
			return false
		}
		start = 1
	}
	for i := start; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	_, err := strconv.ParseInt(s, 10, 64)
	return err == nil
}

func matchUintParam(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	_, err := strconv.ParseUint(s, 10, 64)
	return err == nil
}

func matchFloatParam(s string) bool {
	if s == "" {
		return false
	}
	hasDigit := false
	hasDot := false
	hasExp := false
	i := 0
	if s[i] == '-' || s[i] == '+' {
		if s[i] == '+' {
			return false
		}
		i++
	}
	for ; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			hasDigit = true
		case c == '.' && !hasDot && !hasExp:
			hasDot = true
		case (c == 'e' || c == 'E') && hasDigit && !hasExp:
			hasExp = true
			hasDigit = false
			if i+1 < len(s) && (s[i+1] == '+' || s[i+1] == '-') {
				i++
			}
		default:
			return false
		}
	}
	if !hasDigit {
		return false
	}
	f, err := strconv.ParseFloat(s, 64)
	return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
}

func matchBoolParam(s string) bool {
	return s == "true" || s == "false"
}

func matchUUIDParam(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !isHexByte(c) {
			return false
		}
	}
	return true
}

func matchAlphaParam(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
			return false
		}
	}
	return true
}

func matchAlnumParam(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

func matchSlugParam(s string) bool {
	if s == "" {
		return false
	}
	prevHyphen := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			prevHyphen = false
			continue
		}
		if c == '-' && !prevHyphen && i < len(s)-1 {
			prevHyphen = true
			continue
		}
		return false
	}
	return !prevHyphen
}

func matchHexParam(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isHexByte(s[i]) {
			return false
		}
	}
	return true
}

func matchDateParam(s string) bool {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return false
	}
	for i := 0; i < 10; i++ {
		if i == 4 || i == 7 {
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

func isHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// parseParamSpec parses ":id", "{id}", or "{id:constraint}".
func parseParamSpec(seg string) (name, spec string, ok bool) {
	if strings.HasPrefix(seg, ":") && len(seg) > 1 {
		return seg[1:], "", true
	}
	if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") && len(seg) > 2 {
		inner := seg[1 : len(seg)-1]
		if n, s, hasColon := strings.Cut(inner, ":"); hasColon {
			if !isValidParamName(n) {
				return "", "", false
			}
			if s == "" {
				panic(fmt.Sprintf("forest: empty path constraint for parameter %q", n))
			}
			return n, s, true
		}
		if !isValidParamName(inner) {
			return "", "", false
		}
		return inner, "", true
	}
	return "", "", false
}

func isValidParamName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		switch name[i] {
		case '{', '}', ':', '/', ' ', '\t', '\r', '\n':
			return false
		}
	}
	return true
}

func resolveInlineConstraint(spec string) namedConstraint {
	switch spec {
	case "int":
		return wrapConstraint(paramIntConstraint)
	case "uint":
		return wrapConstraint(paramUintConstraint)
	case "float":
		return wrapConstraint(paramFloatConstraint)
	case "bool":
		return wrapConstraint(paramBoolConstraint)
	case "uuid":
		return wrapConstraint(paramUUIDConstraint)
	case "alpha":
		return wrapConstraint(paramAlphaConstraint)
	case "alnum":
		return wrapConstraint(paramAlnumConstraint)
	case "slug":
		return wrapConstraint(paramSlugConstraint)
	case "hex":
		return wrapConstraint(paramHexConstraint)
	case "date":
		return wrapConstraint(paramDateConstraint)
	}
	if strings.HasPrefix(spec, "regex:") {
		pattern := strings.TrimPrefix(spec, "regex:")
		return wrapConstraint(ParamRegex(pattern))
	}
	return wrapConstraint(ParamRegex(spec))
}

// parseRoutePattern normalizes inline path constraints (e.g. "/users/{id:uint}")
// into a clean OpenAPI-compatible path ("/users/{id}") while preserving the
// compiled inline constraints indexed by parameter ordinal.
func parseRoutePattern(fullPath string) (cleanPath, pattern string, inline map[int]namedConstraint) {
	segs := splitPath(fullPath)
	if len(segs) == 0 {
		return "/", "/", nil
	}
	var changed bool
	paramOrdinal := 0
	for i, seg := range segs {
		if strings.HasPrefix(seg, "*") {
			break
		}
		name, spec, ok := parseParamSpec(seg)
		if !ok {
			continue
		}
		if spec != "" {
			if inline == nil {
				inline = make(map[int]namedConstraint)
			}
			inline[paramOrdinal] = resolveInlineConstraint(spec)
			segs[i] = "{" + name + "}"
			changed = true
		}
		paramOrdinal++
	}
	if !changed {
		return fullPath, fullPath, nil
	}
	return "/" + strings.Join(segs, "/"), fullPath, inline
}
