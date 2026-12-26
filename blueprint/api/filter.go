package api

import (
	"encoding/json"
	"io"
	"slices"
	"strings"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint"
)

const (
	maxComparisons  = 32
	maxIn           = 100
	maxFilterValues = 256
	maxWhereBytes   = 16 << 10
)

// A predicate only contains a checked, exposed column and typed driver
// parameters. Never copy user-provided operators into the SQL text.
type predicate struct {
	Column   string
	Operator string
	Values   []any
}

// parseWhere treats URL filters as JSON too. This keeps numbers lossless and
// makes booleans, nulls and ranges behave the same on both transports.
func parseWhere(raw string) (record, error) {
	if len(raw) > maxWhereBytes {
		return nil, forest.BadRequest("where is too large")
	}
	return decodeWhere(raw, 0)
}

func decodeWhere(raw string, depth int) (record, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	bad := forest.BadRequest("expected an unambiguous JSON where object")
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, bad
	}
	result := record{}
	for dec.More() {
		token, err := dec.Token()
		k, ok := token.(string)
		if err != nil || !ok {
			return nil, bad
		}
		if _, dup := result[k]; dup {
			return nil, bad
		}
		var buf json.RawMessage
		if err := dec.Decode(&buf); err != nil {
			return nil, bad
		}
		if len(buf) > 0 && buf[0] == '{' {
			if depth > 0 {
				return nil, bad
			}
			ops, err := decodeWhere(string(buf), depth+1)
			if err != nil {
				return nil, bad
			}
			result[k] = ops
		} else {
			var val any
			child := json.NewDecoder(strings.NewReader(string(buf)))
			child.UseNumber()
			if child.Decode(&val) != nil {
				return nil, bad
			}
			result[k] = val
		}
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') || dec.Decode(new(any)) != io.EOF {
		return nil, bad
	}
	return result, nil
}

func comparisons(m blueprint.Model, raw any) ([]predicate, error) {
	fields, ok := raw.(record)
	if !ok {
		return nil, forest.BadRequest("expected a where object")
	}
	terms := []predicate{}
	values := 0
	for _, key := range keys(fields) {
		if !slices.Contains(m.Policy.Fields, key) {
			return nil, forest.BadRequest("invalid where field")
		}
		f := m.Fields[key]
		ops, ok := fields[key].(record)
		if !ok {
			ops = record{"eq": fields[key]}
		}
		if len(ops) == 0 || len(terms)+len(ops) > maxComparisons {
			return nil, forest.BadRequest("expected 1–32 comparisons")
		}
		for _, op := range keys(ops) {
			v := ops[op]
			term := predicate{Column: key, Operator: op}
			invalid := forest.BadRequest("invalid comparison for %s", key)
			if op == "isNull" {
				b, ok := v.(bool)
				if !ok {
					return nil, invalid
				}
				term.Values = []any{b}
				terms = append(terms, term)
				continue
			}
			list := []any{v}
			switch op {
			case "eq", "ne":
			case "in":
				list, ok = v.([]any)
				if !ok || len(list) == 0 || len(list) > maxIn {
					return nil, forest.BadRequest("in expects 1–100 values")
				}
			case "lt", "lte", "gt", "gte":
				switch kind(f) {
				case "int", "bigint", "float", "decimal", "date", "datetime", "text", "string":
				default:
					return nil, invalid
				}
			case "contains":
				if kind(f) != "string" && kind(f) != "text" {
					return nil, invalid
				}
			default:
				return nil, invalid
			}
			if kind(f) == "json" {
				return nil, invalid
			}
			values += len(list)
			if values > maxFilterValues {
				return nil, forest.BadRequest("too many where values")
			}
			for _, item := range list {
				if item == nil && op != "eq" && op != "ne" {
					return nil, invalid
				}
				parsed, err := value(f, item, false)
				if err != nil {
					return nil, err
				}
				term.Values = append(term.Values, parsed)
			}
			terms = append(terms, term)
		}
	}
	return terms, nil
}

func (q *statement) compare(terms []predicate) {
	for _, t := range terms {
		column := "t." + q.quote(t.Column)
		op, first := t.Operator, t.Values[0]
		var sql string
		switch {
		case op == "isNull" || first == nil:
			sql = column + " IS NULL"
			if op == "ne" || op == "isNull" && first == false {
				sql = column + " IS NOT NULL"
			}
		case op == "in":
			params := make([]string, len(t.Values))
			for i, v := range t.Values {
				params[i] = q.bind(v)
			}
			sql = column + " IN (" + strings.Join(params, ", ") + ")"
		case op == "contains":
			// Search for a literal substring. Percent and underscore are ordinary characters.
			fn := "INSTR"
			if q.doc.Database == "postgres" {
				fn = "STRPOS"
			}
			sql = fn + "(" + column + ", " + q.bind(first) + ") > 0"
		default:
			marker := map[string]string{"eq": "=", "ne": "<>", "lt": "<", "lte": "<=", "gt": ">", "gte": ">="}[op]
			sql = column + " " + marker + " " + q.bind(first)
		}
		q.predicates = append(q.predicates, sql)
	}
}
