package api

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint"
)

// statement owns the parameter numbering for exactly one query. Identifier
// arguments are validated blueprint names, never raw request strings.
type statement struct {
	*request
	params     []any
	predicates []string
}

func (s *Server) quote(name string) string {
	mark := "\""
	if s.doc.Database == "mysql" {
		mark = "`"
	}
	return mark + strings.ReplaceAll(name, mark, mark+mark) + mark
}

func (q *statement) bind(v any) string {
	q.params = append(q.params, v)
	if q.doc.Database == "postgres" {
		return "$" + strconv.Itoa(len(q.params))
	}
	return "?"
}

func (q *statement) equal(prefix string, values record) {
	for _, key := range keys(values) {
		term := prefix + q.quote(key)
		if values[key] == nil {
			term += " IS NULL"
		} else {
			term += " = " + q.bind(values[key])
		}
		q.predicates = append(q.predicates, term)
	}
}

func (q *statement) tenant(m blueprint.Model, prefix string) error {
	if m.Tenant == "" {
		return nil
	}
	term, err := q.tenantMatch(m, prefix)
	if err == nil {
		q.predicates = append(q.predicates, term)
	}
	return err
}

// Use the ordinary indexed comparison as well as an exact comparison for
// text. A case-insensitive collation must not equate tenants "a" and "A".
func (q *statement) tenantMatch(m blueprint.Model, prefix string) (string, error) {
	id, err := q.tenantID(m)
	if err != nil {
		return "", err
	}
	column := prefix + q.quote(m.Tenant)
	term := column + " = " + q.bind(id)
	switch kind(m.Fields[m.Tenant]) {
	case "text", "string":
		switch q.doc.Database {
		case "mysql":
			term += " AND CAST(" + column + " AS BINARY) = CAST(" + q.bind(id) + " AS BINARY)"
		case "sqlite":
			term += " AND " + column + " COLLATE BINARY = " + q.bind(id)
		case "postgres":
			term += " AND " + column + "::text COLLATE \"C\" = " + q.bind(id)
		}
	}
	return term, nil
}

func (r *request) tenantID(m blueprint.Model) (any, error) {
	if r.principal.TenantID != "" {
		id, err := value(m.Fields[m.Tenant], r.principal.TenantID, true)
		if err == nil {
			return id, nil
		}
	}
	return nil, forest.Forbidden("tenant required")
}

func (q *statement) where() string {
	if len(q.predicates) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(q.predicates, " AND ")
}

func many(rel blueprint.Relation) bool {
	return rel.Kind == "hasMany" || rel.Kind == "manyToMany"
}

func sourceKey(m blueprint.Model, rel blueprint.Relation) string {
	if rel.Kind == "belongsTo" {
		return rel.ForeignKey
	}
	if rel.Kind != "manyToMany" && rel.References != "" {
		return rel.References
	}
	return m.PrimaryKey[0]
}

// The SQL projection includes private linkage columns. They are discarded
// by exposed or by the GraphQL selection before any record leaves the server.
func projection(m blueprint.Model, requested []selection) []string {
	columns := slices.Clone(m.PrimaryKey)
	if requested != nil {
		for _, field := range requested {
			if rel, ok := m.Relations[field.key]; ok {
				columns = append(columns, sourceKey(m, rel))
			} else if field.key != "__typename" {
				columns = append(columns, field.key)
			}
		}
	} else {
		columns = append(columns, m.Policy.Fields...)
		for _, rel := range m.Relations {
			columns = append(columns, sourceKey(m, rel))
		}
		for _, fk := range m.ForeignKeys {
			columns = append(columns, fk.Fields...)
		}
	}
	slices.Sort(columns)
	return slices.Compact(columns)
}

func (r *request) item(m blueprint.Model, id string, requested []selection) (record, error) {
	filter, err := primary(m, id)
	if err != nil {
		return nil, err
	}
	rows, err := r.read(m, page{filter: filter, limit: 1, requested: requested}, nil)
	if err != nil {
		return nil, err
	}
	if len(rows[""]) == 0 {
		return nil, forest.NotFound("record not found")
	}
	return rows[""][0], nil
}

type batch struct {
	relation blueprint.Relation
	values   []any
	key      blueprint.Field
}

// related loads all parents in bounded chunks, including join tables. The
// window in read enforces the requested page separately for each parent.
func (r *request) related(m blueprint.Model, parents []record, rel blueprint.Relation, p page) (map[string][]record, error) {
	key := sourceKey(m, rel)
	unique := record{}
	for _, row := range parents {
		if v := row[key]; v != nil {
			unique[fmt.Sprint(v)] = v
		}
	}
	groups := map[string][]record{}
	target := r.doc.Models[rel.Model]
	for chunk := range slices.Chunk(keys(unique), 200) {
		b := batch{relation: rel, key: m.Fields[key]}
		for _, k := range chunk {
			b.values = append(b.values, unique[k])
		}
		rows, err := r.read(target, p, &b)
		if err != nil {
			return nil, err
		}
		for k, items := range rows {
			groups[k] = items
		}
	}
	return groups, nil
}

// read issues one parameterized SELECT. Results for a root collection are
// under the empty key. A nested collection is keyed by its parent column.
func (r *request) read(m blueprint.Model, p page, b *batch) (map[string][]record, error) {
	q := statement{request: r}
	if err := q.tenant(m, "t."); err != nil {
		return nil, err
	}
	q.equal("t.", p.filter)
	q.compare(p.where)
	q.seek(m, p)
	columns := projection(m, p.requested)
	if k := strings.TrimPrefix(p.sort, "-"); k != "" && p.cursor && !slices.Contains(columns, k) {
		columns = append(columns, k)
	}
	selection := make([]string, len(columns))
	for i, k := range columns {
		selection[i] = "t." + r.quote(k) + " AS c" + strconv.Itoa(i)
	}
	from := " FROM " + r.quote(m.Table) + " t"
	order := r.order(m, p.sort)
	if b != nil {
		rel := b.relation
		group := "t." + r.quote(rel.ForeignKey)
		switch rel.Kind {
		case "belongsTo":
			ref := rel.References
			if ref == "" {
				ref = m.PrimaryKey[0]
			}
			group = "t." + r.quote(ref)
		case "manyToMany":
			join := r.doc.Models[rel.Through]
			if err := q.tenant(join, "j."); err != nil {
				return nil, err
			}
			from += " JOIN " + r.quote(join.Table) + " j ON j." + r.quote(rel.JoinKey) + " = t." + r.quote(m.PrimaryKey[0])
			group = "j." + r.quote(rel.ForeignKey)
		}
		args := make([]string, len(b.values))
		for i, v := range b.values {
			args[i] = q.bind(v)
		}
		q.predicates = append(q.predicates, group+" IN ("+strings.Join(args, ", ")+")")
		selection = append(selection, group+" AS parent_key", "ROW_NUMBER() OVER (PARTITION BY "+group+" "+order+") AS row_num")
	}
	query := "SELECT " + strings.Join(selection, ", ") + from + q.where()
	if b == nil {
		query += " " + order + " LIMIT " + q.bind(p.limit+1) + " OFFSET " + q.bind(p.offset)
	} else {
		query = "SELECT * FROM (" + query + ") ranked WHERE row_num > " + q.bind(p.offset) + " AND row_num <= " + q.bind(p.offset+p.limit+1) + " ORDER BY row_num"
	}
	rows, err := r.sql.QueryContext(r.ctx, query, q.params...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string][]record{}
	values, dest := make([]any, len(selection)), make([]any, len(selection))
	for i := range values {
		dest[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		item := record{}
		for i, name := range columns {
			item[name], err = outputValue(m.Fields[name], values[i])
			if err != nil {
				return nil, err
			}
		}
		key := ""
		if b != nil {
			v, err := outputValue(b.key, values[len(columns)])
			if err != nil {
				return nil, err
			}
			key = fmt.Sprint(v)
		}
		result[key] = append(result[key], item)
	}
	return result, rows.Err()
}
