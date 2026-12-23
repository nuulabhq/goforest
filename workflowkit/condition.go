package workflowkit

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Condition operators.
var conditionOps = map[string]string{
	"eq": "equals", "neq": "does not equal",
	"gt": "is greater than", "gte": "is at least", "lt": "is less than", "lte": "is at most",
	"contains": "contains", "not_contains": "does not contain",
	"starts_with": "starts with", "ends_with": "ends with",
	"in": "is one of", "not_in": "is not one of",
	"exists": "exists", "not_exists": "does not exist",
	"empty": "is empty", "not_empty": "is not empty",
	"matches": "matches regex", "is_true": "is true", "is_false": "is false",
}

// unaryOps take no Right operand.
var unaryOps = map[string]bool{"exists": true, "not_exists": true, "empty": true, "not_empty": true, "is_true": true, "is_false": true}

// Evaluate reports whether the condition holds in scope. A nil or empty
// condition is true.
func (c *Condition) Evaluate(scope map[string]any) (bool, error) {
	if c == nil || len(c.Rules) == 0 {
		return true, nil
	}
	any := c.Match == "any"
	for i, r := range c.Rules {
		ok, err := r.Evaluate(scope)
		if err != nil {
			return false, fmt.Errorf("rule %d: %w", i+1, err)
		}
		if any && ok {
			return true, nil
		}
		if !any && !ok {
			return false, nil
		}
	}
	return !any, nil
}

// Evaluate applies the rule in scope.
func (r Rule) Evaluate(scope map[string]any) (bool, error) {
	left, exists := resolveOperand(r.Left, scope)
	right := Resolve(r.Right, scope)
	right = normalize(right)
	switch r.Op {
	case "exists":
		return exists && left != nil, nil
	case "not_exists":
		return !exists || left == nil, nil
	case "empty":
		return isEmpty(left), nil
	case "not_empty":
		return !isEmpty(left), nil
	case "is_true":
		return truthy(left), nil
	case "is_false":
		return !truthy(left), nil
	case "eq":
		return valuesEqual(left, right), nil
	case "neq":
		return !valuesEqual(left, right), nil
	case "gt", "gte", "lt", "lte":
		c, ok := compare(left, right)
		if !ok {
			return false, nil
		}
		switch r.Op {
		case "gt":
			return c > 0, nil
		case "gte":
			return c >= 0, nil
		case "lt":
			return c < 0, nil
		}
		return c <= 0, nil
	case "contains", "not_contains":
		has := contains(left, right)
		if r.Op == "contains" {
			return has, nil
		}
		return !has, nil
	case "starts_with":
		return strings.HasPrefix(formatValue(left), formatValue(right)), nil
	case "ends_with":
		return strings.HasSuffix(formatValue(left), formatValue(right)), nil
	case "in", "not_in":
		in := contains(right, left)
		if r.Op == "in" {
			return in, nil
		}
		return !in, nil
	case "matches":
		re, err := compilePattern(formatValue(right))
		if err != nil {
			return false, fmt.Errorf("bad regular expression: %v", err)
		}
		return re.MatchString(formatValue(left)), nil
	}
	return false, fmt.Errorf("unknown operator %q", r.Op)
}

// resolveOperand resolves a rule's left side; a bare path without braces
// ("event.data.plan") is accepted as a reference too.
func resolveOperand(s string, scope map[string]any) (any, bool) {
	if ref, ok := singleRef(s); ok {
		v, found := lookup(scope, ref.Path)
		return normalize(v), found
	}
	if !strings.Contains(s, "{{") {
		if p := splitPath(s); len(p) > 0 && refRoots[p[0]] {
			v, found := lookup(scope, p)
			return normalize(v), found
		}
	}
	return normalize(Resolve(s, scope)), true
}

func isEmpty(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(t) == ""
	case []any:
		return len(t) == 0
	case map[string]any:
		return len(t) == 0
	}
	return false
}

func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case float64:
		return t != 0
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		return s != "" && s != "false" && s != "0" && s != "no"
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	}
	return true
}

// toNumber converts numbers and numeric strings.
func toNumber(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f, err == nil
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func valuesEqual(a, b any) bool {
	if looseEqual(a, b) {
		return true
	}
	// "42" == 42, "true" == true: forms often hold numbers as text.
	if an, ok := toNumber(a); ok {
		if bn, ok := toNumber(b); ok {
			_, aBool := a.(bool)
			_, bBool := b.(bool)
			if aBool == bBool {
				return an == bn
			}
		}
	}
	if _, ok := a.(bool); ok {
		return formatValue(a) == strings.ToLower(formatValue(b))
	}
	if _, ok := b.(bool); ok {
		return strings.ToLower(formatValue(a)) == formatValue(b)
	}
	return false
}

// compare orders numbers, then RFC 3339 times, then strings.
func compare(a, b any) (int, bool) {
	if an, ok := toNumber(a); ok {
		if bn, ok := toNumber(b); ok {
			switch {
			case an < bn:
				return -1, true
			case an > bn:
				return 1, true
			}
			return 0, true
		}
	}
	as, aok := a.(string)
	bs, bok := b.(string)
	if !aok || !bok {
		return 0, false
	}
	if at, err := time.Parse(time.RFC3339, as); err == nil {
		if bt, err := time.Parse(time.RFC3339, bs); err == nil {
			return at.Compare(bt), true
		}
	}
	return strings.Compare(as, bs), true
}

// contains reports whether haystack (a string, array or object keys) contains needle.
func contains(haystack, needle any) bool {
	switch h := haystack.(type) {
	case string:
		if arr, ok := needle.([]any); ok {
			for _, x := range arr {
				if strings.Contains(h, formatValue(x)) {
					return true
				}
			}
			return false
		}
		return strings.Contains(h, formatValue(needle))
	case []any:
		for _, x := range h {
			if valuesEqual(x, needle) {
				return true
			}
		}
	case map[string]any:
		_, ok := h[formatValue(needle)]
		return ok
	}
	return false
}

// ParseDuration parses Go durations plus days and weeks ("3d", "1w", "1d12h").
func ParseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	var total time.Duration
	rest := s
	for _, unit := range []struct {
		suffix string
		d      time.Duration
	}{{"w", 7 * 24 * time.Hour}, {"d", 24 * time.Hour}} {
		if i := strings.Index(rest, unit.suffix); i > 0 {
			n, err := strconv.ParseFloat(rest[:i], 64)
			if err != nil {
				return 0, fmt.Errorf("invalid duration %q", s)
			}
			total += time.Duration(n * float64(unit.d))
			rest = rest[i+1:]
		}
	}
	if rest != "" {
		d, err := time.ParseDuration(rest)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q (use e.g. 30s, 15m, 2h, 3d)", s)
		}
		total += d
	}
	if total < 0 {
		return 0, fmt.Errorf("negative duration %q", s)
	}
	return total, nil
}
