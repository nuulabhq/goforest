package graphql

import (
	"fmt"
	"net/http"
	"reflect"

	"github.com/nuulabhq/goforest"
)

// SecurityConfig protects a GraphQL endpoint against common production abuse
// vectors (depth bombs, complexity DoS, alias flooding, and introspection leaks).
type SecurityConfig struct {
	// MaxDepth limits nested selection depth (default 10; <0 disables).
	MaxDepth int
	// MaxComplexity limits total query cost score (default 500; <0 disables).
	MaxComplexity int
	// MaxAliases limits total field aliases per operation (default 15; <0 disables).
	MaxAliases int
	// DisableIntrospection blocks __schema and __type queries in production.
	DisableIntrospection bool
	// OnDeprecatedField is invoked whenever a client queries a @deprecated field,
	// solving GraphQL's "who is still using this field?" visibility gap.
	OnDeprecatedField func(ctx *forest.Ctx, typeName, fieldName, reason string)
}

// DefaultSecurityConfig returns production-safe GraphQL security defaults.
func DefaultSecurityConfig() SecurityConfig {
	return SecurityConfig{
		MaxDepth:      10,
		MaxComplexity: 500,
		MaxAliases:    15,
	}
}

type validationStats struct {
	maxDepth   int
	complexity int
	aliases    int
}

func (s *Schema) validateOperation(doc *Document, op *OperationDef, vars map[string]any) *Error {
	s.mu.RLock()
	cfg := s.security
	queries := s.queries
	mutations := s.mutations
	s.mu.RUnlock()

	var rootFields map[string]*fieldDef
	switch op.Type {
	case "query":
		rootFields = queries
	case "mutation":
		rootFields = mutations
	}

	stats := &validationStats{}
	if err := s.walkSelections(doc, op.Selections, rootFields, nil, vars, 1, 1, stats, cfg, make(map[string]bool)); err != nil {
		return err
	}

	if cfg.MaxDepth > 0 && stats.maxDepth > cfg.MaxDepth {
		return &Error{
			Message: fmt.Sprintf("graphql: query depth %d exceeds maximum allowed depth %d", stats.maxDepth, cfg.MaxDepth),
			Extensions: map[string]any{
				"code":      "QUERY_DEPTH_EXCEEDED",
				"status":    http.StatusBadRequest,
				"depth":     stats.maxDepth,
				"max_depth": cfg.MaxDepth,
			},
		}
	}
	if cfg.MaxAliases > 0 && stats.aliases > cfg.MaxAliases {
		return &Error{
			Message: fmt.Sprintf("graphql: query uses %d aliases, exceeding maximum %d", stats.aliases, cfg.MaxAliases),
			Extensions: map[string]any{
				"code":        "MAX_ALIASES_EXCEEDED",
				"status":      http.StatusBadRequest,
				"aliases":     stats.aliases,
				"max_aliases": cfg.MaxAliases,
			},
		}
	}
	if cfg.MaxComplexity > 0 && stats.complexity > cfg.MaxComplexity {
		return &Error{
			Message: fmt.Sprintf("graphql: query complexity %d exceeds maximum allowed %d", stats.complexity, cfg.MaxComplexity),
			Extensions: map[string]any{
				"code":           "QUERY_COMPLEXITY_EXCEEDED",
				"status":         http.StatusBadRequest,
				"complexity":     stats.complexity,
				"max_complexity": cfg.MaxComplexity,
			},
		}
	}
	return nil
}

func (s *Schema) walkSelections(
	doc *Document,
	sels []Selection,
	fieldDefs map[string]*fieldDef,
	parentType reflect.Type,
	vars map[string]any,
	depth int,
	multiplier int,
	stats *validationStats,
	cfg SecurityConfig,
	visitedFrags map[string]bool,
) *Error {
	if len(sels) > 0 && depth > stats.maxDepth {
		stats.maxDepth = depth
	}

	for _, sel := range sels {
		switch node := sel.(type) {
		case *FragmentSpread:
			if visitedFrags[node.Name] {
				return &Error{
					Message:    fmt.Sprintf("graphql: circular fragment spread %q", node.Name),
					Locations:  []Location{node.Loc},
					Extensions: map[string]any{"code": "CIRCULAR_FRAGMENT", "status": http.StatusBadRequest},
				}
			}
			if frag, ok := doc.Fragments[node.Name]; ok {
				visitedFrags[node.Name] = true
				err := s.walkSelections(doc, frag.Selections, fieldDefs, parentType, vars, depth, multiplier, stats, cfg, visitedFrags)
				delete(visitedFrags, node.Name)
				if err != nil {
					return err
				}
			}
		case *InlineFragment:
			if err := s.walkSelections(doc, node.Selections, fieldDefs, parentType, vars, depth, multiplier, stats, cfg, visitedFrags); err != nil {
				return err
			}
		case *FieldSel:
			if cfg.DisableIntrospection && (node.Name == "__schema" || node.Name == "__type") {
				return &Error{
					Message:    "graphql: introspection is disabled",
					Locations:  []Location{node.Loc},
					Extensions: map[string]any{"code": "INTROSPECTION_DISABLED", "status": http.StatusForbidden},
				}
			}
			if node.Alias != "" {
				stats.aliases++
			}

			// Compute field complexity cost + list multiplier (limit / first / take)
			fieldCost := 1
			var childType reflect.Type
			var childFieldDefs map[string]*fieldDef

			var fd *fieldDef
			if fieldDefs != nil {
				fd = fieldDefs[node.Name]
			}
			if fd == nil && parentType != nil {
				s.mu.RLock()
				if m, ok := s.fieldResolvers[parentType]; ok {
					fd = m[node.Name]
				}
				s.mu.RUnlock()
			}
			if fd != nil {
				if fd.complexity > 0 {
					fieldCost = fd.complexity
				}
				childType = derefElemType(fd.resType)
				if childType != nil && childType.Kind() == reflect.Struct {
					s.mu.RLock()
					childFieldDefs = s.fieldResolvers[childType]
					s.mu.RUnlock()
				}
			}

			childMult := multiplier
			if limitMult := extractLimitMultiplier(node.Arguments, vars); limitMult > 1 {
				childMult *= limitMult
			}
			stats.complexity += fieldCost * multiplier

			if len(node.Selections) > 0 {
				if err := s.walkSelections(doc, node.Selections, childFieldDefs, childType, vars, depth+1, childMult, stats, cfg, visitedFrags); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func derefElemType(t reflect.Type) reflect.Type {
	for t != nil && (t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
		t = t.Elem()
	}
	return t
}

func extractLimitMultiplier(args map[string]Value, vars map[string]any) int {
	for _, key := range []string{"limit", "first", "last", "take", "perPage", "per_page"} {
		if v, ok := args[key]; ok {
			raw := evalValue(v, vars)
			switch n := raw.(type) {
			case int64:
				if n > 1 {
					return int(n)
				}
			case int:
				if n > 1 {
					return n
				}
			case float64:
				if n > 1 {
					return int(n)
				}
			}
		}
	}
	return 1
}
