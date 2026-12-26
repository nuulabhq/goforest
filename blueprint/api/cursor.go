package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"slices"
	"strings"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint"
)

const maxCursorBytes = 8192

// A position is a keyset, not a permission token. Every supplied value is
// checked against the public schema and bound as a driver parameter. A
// cursor never contains a private primary key or internal relation column.
type position struct {
	Shape string `json:"s"`
	At    []any  `json:"a"`
}

func (p page) shape(m blueprint.Model) string {
	data, _ := json.Marshal([]any{m.Table, m.PrimaryKey, p.sort, p.filter, p.where})
	sum := sha256.Sum256(data)
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}

// Use the primary key as a deterministic tie breaker for duplicate sort
// values. Composite keys keep their declared order.
func orderColumns(m blueprint.Model, sort string) []string {
	name := strings.TrimPrefix(sort, "-")
	out := make([]string, 0, len(m.PrimaryKey)+1)
	if name != "" {
		out = append(out, name)
	}
	for _, col := range m.PrimaryKey {
		if name != col {
			out = append(out, col)
		}
	}
	return out
}

func (s *Server) order(m blueprint.Model, sort string) string {
	var terms []string
	for i, k := range orderColumns(m, sort) {
		column := "t." + s.quote(k)
		if m.Fields[k].Nullable {
			terms = append(terms, "CASE WHEN "+column+" IS NULL THEN 1 ELSE 0 END")
		}
		if i == 0 && strings.HasPrefix(sort, "-") {
			column += " DESC"
		}
		terms = append(terms, column)
	}
	return "ORDER BY " + strings.Join(terms, ", ")
}

func (p page) cursorColumns(m blueprint.Model) []string {
	cols := orderColumns(m, p.sort)
	for _, col := range cols {
		if !slices.Contains(m.Policy.Fields, col) {
			return nil
		}
		switch kind(m.Fields[col]) {
		case "json", "bytes":
			return nil
		}
	}
	return cols
}

func (p page) nextCursor(m blueprint.Model, rows []record) any {
	if len(rows) <= p.limit {
		return nil
	}
	cols := p.cursorColumns(m)
	if len(cols) == 0 {
		return nil
	}
	pos := position{Shape: p.shape(m)}
	for _, col := range cols {
		pos.At = append(pos.At, rows[p.limit-1][col])
	}
	b, err := json.Marshal(pos)
	if err != nil || base64.RawURLEncoding.EncodedLen(len(b)) > maxCursorBytes {
		return nil
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func (p *page) decodeCursor(m blueprint.Model, token string) error {
	bad := forest.BadRequest("invalid cursor for this query")
	if token == "" {
		return nil
	}
	if len(token) > maxCursorBytes || p.offset != 0 {
		return bad
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return bad
	}
	var pos position
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	dec.DisallowUnknownFields()
	cols := p.cursorColumns(m)
	if len(cols) == 0 || dec.Decode(&pos) != nil || dec.Decode(new(any)) != io.EOF || pos.Shape != p.shape(m) || len(pos.At) != len(cols) {
		return bad
	}
	for i, col := range cols {
		v, err := value(m.Fields[col], pos.At[i], false)
		if err != nil {
			return bad
		}
		p.after = append(p.after, v)
	}
	return nil
}

// seek builds a lexicographic predicate. The comparison direction follows
// the requested sort while keys following it remain ascending. NULL sorts
// last in both directions across all three dialects.
func (q *statement) seek(m blueprint.Model, p page) {
	if len(p.after) == 0 {
		return
	}
	var b strings.Builder
	for i, k := range orderColumns(m, p.sort) {
		column := "t." + q.quote(k)
		last := i == len(p.after)-1
		b.WriteString("(")
		v := p.after[i]
		if v == nil {
			if last {
				b.WriteString("1 = 0")
			} else {
				b.WriteString(column + " IS NULL AND ")
			}
			continue
		}
		op := " > "
		if i == 0 && strings.HasPrefix(p.sort, "-") {
			op = " < "
		}
		b.WriteString(column + op + q.bind(v))
		if m.Fields[k].Nullable {
			b.WriteString(" OR " + column + " IS NULL")
		}
		if !last {
			b.WriteString(" OR " + column + " = " + q.bind(v) + " AND ")
		}
	}
	b.WriteString(strings.Repeat(")", len(p.after)))
	q.predicates = append(q.predicates, b.String())
}
