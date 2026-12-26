package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint"
)

type record = map[string]any

func kind(f blueprint.Field) string {
	name, _, _ := strings.Cut(f.Type, "(")
	return name
}

var decimal = regexp.MustCompile("^-?[0-9]+([.][0-9]+)?$")

// value converts URL values (text=true) or typed JSON and GraphQL inputs
// into driver parameters. Never let a driver coerce garbage IDs to zero.
func value(f blueprint.Field, v any, text bool) (any, error) {
	bad := forest.BadRequest("invalid %s value", f.Type)
	if v == nil {
		if f.Nullable {
			return nil, nil
		}
		return nil, bad
	}
	str, isString := v.(string)
	switch kind(f) {
	case "int", "bigint":
		if isString && !text && kind(f) != "bigint" {
			return nil, bad
		}
		bits := 64
		if kind(f) == "int" {
			bits = 32
		}
		if n, err := strconv.ParseInt(fmt.Sprint(v), 10, bits); err == nil {
			return n, nil
		}
	case "decimal":
		literal := fmt.Sprint(v)
		if decimal.MatchString(literal) {
			if f.Type != "decimal" {
				var precision, scale int
				whole, fraction, _ := strings.Cut(strings.TrimPrefix(literal, "-"), ".")
				if _, err := fmt.Sscanf(f.Type, "decimal(%d,%d)", &precision, &scale); err != nil ||
					len(fraction) > scale || len(strings.TrimLeft(whole, "0")) > precision-scale {
					return nil, bad
				}
			}
			return literal, nil
		}
	case "float":
		if isString && !text {
			return nil, bad
		}
		if n, err := strconv.ParseFloat(fmt.Sprint(v), 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
			return n, nil
		}
	case "bool":
		if b, ok := v.(bool); ok {
			return b, nil
		}
		if text && (str == "true" || str == "false") {
			return str == "true", nil
		}
	case "datetime":
		if t, err := time.Parse(time.RFC3339Nano, str); err == nil {
			return t.UTC(), nil
		}
	case "date":
		if _, err := time.Parse(time.DateOnly, str); err == nil {
			return str, nil
		}
	case "uuid":
		if id, err := uuid.Parse(str); err == nil && len(str) == 36 {
			return id.String(), nil
		}
	case "bytes":
		if data, err := base64.StdEncoding.DecodeString(str); isString && err == nil {
			return data, nil
		}
	case "json":
		if text {
			if json.Valid([]byte(str)) {
				return str, nil
			}
		} else if data, err := json.Marshal(v); err == nil {
			return string(data), nil
		}
	case "string", "text", "enum":
		if isString && (len(f.Enum) == 0 || slices.Contains(f.Enum, str)) {
			return str, nil
		}
	}
	return nil, bad
}

// Drivers return text, numbers, dates and booleans in different representations.
// Convert them once so GraphQL and REST agree and relation keys compare equally.
func outputValue(f blueprint.Field, v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if raw, ok := v.([]byte); ok {
		if kind(f) == "bytes" {
			return base64.StdEncoding.EncodeToString(raw), nil
		}
		v = string(raw)
	}
	switch kind(f) {
	case "bool":
		return strconv.ParseBool(fmt.Sprint(v))
	case "int", "bigint":
		return strconv.ParseInt(fmt.Sprint(v), 10, 64)
	case "float":
		return strconv.ParseFloat(fmt.Sprint(v), 64)
	case "decimal":
		return fmt.Sprint(v), nil
	case "json":
		raw := json.RawMessage(fmt.Sprint(v))
		if !json.Valid(raw) {
			return nil, fmt.Errorf("invalid stored JSON")
		}
		return raw, nil
	case "date", "datetime":
		if t, ok := v.(time.Time); ok {
			if kind(f) == "date" {
				return t.Format(time.DateOnly), nil
			}
			return t.UTC().Format(time.RFC3339Nano), nil
		}
		str := fmt.Sprint(v)
		if kind(f) == "datetime" {
			for _, layout := range []string{time.RFC3339Nano, time.DateTime, "2006-01-02 15:04:05 -0700 MST", "2006-01-02 15:04:05Z07:00"} {
				if t, err := time.Parse(layout, str); err == nil {
					return t.UTC().Format(time.RFC3339Nano), nil
				}
			}
		}
	}
	return v, nil
}

type page struct {
	limit, offset int
	sort          string
	filter        record
	requested     []selection
	where         []predicate
	cursor        bool
	after         []any
}

func listArgs(m blueprint.Model, args record, text bool) (page, error) {
	p := page{limit: 20, filter: record{}}
	var cursor string
	for name, val := range args {
		if val == nil {
			continue
		}
		switch name {
		case "limit", "offset":
			n, err := strconv.Atoi(fmt.Sprint(val))
			if err != nil || n < 0 || name == "limit" && (n == 0 || n > 100) || name == "offset" && n > 1_000_000 {
				return p, forest.BadRequest("limit must be 1–100 and offset 0–1000000")
			}
			if name == "limit" {
				p.limit = n
			} else {
				p.offset = n
			}
		case "sort":
			p.sort, _ = val.(string)
			if !slices.Contains(m.Policy.Fields, strings.TrimPrefix(p.sort, "-")) {
				return p, forest.BadRequest("invalid sort field")
			}
		case "where":
			raw := val
			if text {
				src, ok := val.(string)
				if !ok {
					return p, forest.BadRequest("invalid where")
				}
				var err error
				raw, err = parseWhere(src)
				if err != nil {
					return p, err
				}
			}
			terms, err := comparisons(m, raw)
			if err != nil {
				return p, err
			}
			p.where = terms
		case "cursor":
			var ok bool
			cursor, ok = val.(string)
			if !ok {
				return p, forest.BadRequest("invalid cursor")
			}
			p.cursor = true
		case "filter":
			filter, ok := val.(record)
			if !ok {
				return p, forest.BadRequest("expected filter object")
			}
			for k, v := range filter {
				if !slices.Contains(m.Policy.Fields, k) {
					return p, forest.BadRequest("invalid filter field")
				}
				parsed, err := value(m.Fields[k], v, text)
				if err != nil {
					return p, err
				}
				p.filter[k] = parsed
			}
		default:
			return p, forest.BadRequest("unsupported list argument")
		}
	}
	if err := p.decodeCursor(m, cursor); err != nil {
		return p, err
	}
	return p, nil
}

func primary(m blueprint.Model, id string) (record, error) {
	parts := []string{id}
	if len(m.PrimaryKey) > 1 {
		parts = strings.Split(id, ",")
	}
	if len(parts) != len(m.PrimaryKey) {
		return nil, forest.BadRequest("invalid key")
	}
	values := record{}
	for i, k := range m.PrimaryKey {
		parsed, err := value(m.Fields[k], parts[i], true)
		if err != nil {
			return nil, err
		}
		values[k] = parsed
	}
	return values, nil
}

func identity(m blueprint.Model, row record) string {
	parts := make([]string, len(m.PrimaryKey))
	for i, k := range m.PrimaryKey {
		parts[i] = fmt.Sprint(row[k])
	}
	return strings.Join(parts, ",")
}

func exposed(m blueprint.Model, row record) record {
	result := record{}
	for _, key := range m.Policy.Fields {
		result[key] = row[key]
	}
	return result
}
