package api

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint"
)

func writable(m blueprint.Model, k string) bool {
	f, ok := m.Fields[k]
	return ok && slices.Contains(m.Policy.Writable, k) && k != m.Tenant && !slices.Contains(m.PrimaryKey, k) &&
		!f.Generated && !f.AutoIncrement && !f.Sensitive && !blueprint.IsSensitive(k)
}

func (r *request) input(m blueprint.Model, fields record, create bool) (record, error) {
	if len(fields) == 0 && !create {
		return nil, forest.BadRequest("no changes supplied")
	}
	values := record{}
	for key, v := range fields {
		if !writable(m, key) {
			return nil, forest.BadRequest("field is not writable")
		}
		parsed, err := value(m.Fields[key], v, false)
		if err != nil {
			return nil, err
		}
		values[key] = parsed
	}
	if create {
		if m.Tenant != "" {
			tenant, err := r.tenantID(m)
			if err != nil {
				return nil, err
			}
			values[m.Tenant] = tenant
		}
		pk := m.PrimaryKey[0]
		if m.Fields[pk].Type == "uuid" {
			values[pk] = uuid.NewString()
		}
		for _, key := range keys(m.Fields) {
			f := m.Fields[key]
			if _, ok := values[key]; !ok && !f.Generated && !f.AutoIncrement && f.Default == "" && !f.Nullable {
				return nil, forest.BadRequest("missing required field %s", key)
			}
		}
	}
	return values, nil
}

// mutate requires an active transaction. Validate foreign keys on the
// resulting row as well as the policy on the original: defaults and partial
// composite-key updates cannot silently link a different tenant.
func (r *request) mutate(name, action, id string, fields record) (record, error) {
	m := r.doc.Models[name]
	var values record
	var err error
	if action != "delete" {
		values, err = r.input(m, fields, action == "create")
		if err != nil {
			return nil, err
		}
	}
	tx := r.sql.(*sql.Tx)
	if action == "create" {
		id, err = r.insert(tx, m, values)
		if err != nil {
			return nil, err
		}
	} else {
		old, err := r.item(m, id, nil)
		if err != nil {
			return nil, err
		}
		if err := r.guardCascades(tx, change{name, action}, old, values); err != nil {
			return nil, err
		}
		id = identity(m, old)
		filter, err := primary(m, id)
		if err != nil {
			return nil, err
		}
		q := statement{request: r}
		table := r.quote(m.Table)
		query := "DELETE FROM " + table
		if action == "update" {
			sets := []string{}
			for _, k := range keys(values) {
				sets = append(sets, r.quote(k)+" = "+q.bind(values[k]))
			}
			query = "UPDATE " + table + " SET " + strings.Join(sets, ", ")
		}
		q.equal("", filter)
		if err := q.tenant(m, ""); err != nil {
			return nil, err
		}
		result, err := tx.ExecContext(r.ctx, query+q.where(), q.params...)
		if err != nil {
			return nil, writeError(err)
		}
		if n, err := result.RowsAffected(); err != nil {
			return nil, err
		} else if n == 0 && action == "delete" {
			return nil, forest.NotFound("record not found")
		}
	}
	var row record
	if action != "delete" {
		row, err = r.item(m, id, nil)
		if err != nil {
			return nil, err
		}
		if err := r.checkReferences(tx, m, row); err != nil {
			return nil, err
		}
	}
	r.events = append(r.events, Event{Action: action, Model: name, ID: id, Principal: r.principal})
	return row, nil
}

func (r *request) insert(tx *sql.Tx, m blueprint.Model, values record) (string, error) {
	q := statement{request: r}
	columns, args := []string{}, []string{}
	for _, key := range keys(values) {
		columns = append(columns, r.quote(key))
		args = append(args, q.bind(values[key]))
	}
	query := "INSERT INTO " + r.quote(m.Table)
	if len(columns) == 0 && r.doc.Database != "mysql" {
		query += " DEFAULT VALUES"
	} else {
		query += " (" + strings.Join(columns, ", ") + ") VALUES (" + strings.Join(args, ", ") + ")"
	}
	pk := m.PrimaryKey[0]
	if r.doc.Database != "mysql" {
		var id string
		err := tx.QueryRowContext(r.ctx, query+" RETURNING "+r.quote(pk), q.params...).Scan(&id)
		return id, writeError(err)
	}
	result, err := tx.ExecContext(r.ctx, query, q.params...)
	if err != nil {
		return "", writeError(err)
	}
	if id, ok := values[pk]; ok {
		return fmt.Sprint(id), nil
	}
	id, err := result.LastInsertId()
	return fmt.Sprint(id), err
}

func writeError(err error) error {
	if err == nil {
		return nil
	}
	// Drivers embed SQL, field names, and values in constraint errors.
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "constraint") || strings.Contains(lower, "duplicate") {
		return forest.Conflict("record violates a database constraint").WithCause(err)
	}
	return err
}

func (r *request) checkReferences(tx *sql.Tx, m blueprint.Model, row record) error {
	for _, fk := range m.ForeignKeys {
		target := r.doc.Models[fk.Model]
		if target.Tenant == "" {
			continue
		}
		q := statement{request: r}
		filter := record{}
		for i, column := range fk.Fields {
			if row[column] == nil {
				break
			}
			filter[fk.References[i]] = row[column]
		}
		if len(filter) != len(fk.Fields) {
			continue
		}
		q.equal("", filter)
		if err := q.tenant(target, ""); err != nil {
			return err
		}
		query := "SELECT 1 FROM " + r.quote(target.Table) + q.where()
		if r.doc.Database != "sqlite" {
			query += " FOR SHARE"
		}
		var found int
		err := tx.QueryRowContext(r.ctx, query, q.params...).Scan(&found)
		if errors.Is(err, sql.ErrNoRows) {
			return forest.Forbidden("invalid tenant reference")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// A cascade is a directed edge between two database actions. For example,
// an ON DELETE SET NULL is an UPDATE downstream, so it can activate an
// ON UPDATE CASCADE on the next foreign key.
type change struct{ model, action string }
type cascade struct {
	next change
	fk   blueprint.ForeignKey
	rule string
}

func cascadeIndex(doc blueprint.Document) map[change][]cascade {
	index := map[change][]cascade{}
	for name, child := range doc.Models {
		for _, fk := range child.ForeignKeys {
			for action, clause := range map[string]string{"delete": fk.OnDelete, "update": fk.OnUpdate} {
				rule := strings.ToUpper(clause)
				switch rule {
				case "CASCADE", "SET NULL", "SET DEFAULT":
					trigger := change{fk.Model, action}
					next := change{name, "update"}
					if action == "delete" && rule == "CASCADE" {
						next.action = "delete"
					}
					index[trigger] = append(index[trigger], cascade{next: next, fk: fk, rule: rule})
				}
			}
		}
	}
	return index
}

// downstreamTenant walks only mutating FK actions. Track (model, action)
// pairs so unscoped cycles terminate, without skipping a different action
// on a model already visited.
func (s *Server) downstreamTenant(start change, seen map[change]bool) bool {
	if seen[start] {
		return false
	}
	seen[start] = true
	for _, edge := range s.cascades[start] {
		if s.doc.Models[edge.next.model].Tenant != "" || s.downstreamTenant(edge.next, seen) {
			return true
		}
	}
	return false
}

// Database FK actions do not run through the API. Only allow a direct
// tenant-scoped delete/nullification when all matching rows can be verified.
// Fail closed on indirect effects, even through a private or unscoped model.
func (r *request) guardCascades(tx *sql.Tx, origin change, row, values record) error {
	seen := map[change]bool{}
	parent := r.doc.Models[origin.model]
	for _, edge := range r.cascades[origin] {
		fk := edge.fk
		if origin.action == "update" && !slices.ContainsFunc(fk.References, func(ref string) bool {
			_, set := values[ref]
			return set || parent.Fields[ref].Generated
		}) {
			continue
		}
		if r.downstreamTenant(edge.next, seen) {
			return forest.Forbidden("cannot verify indirect tenant cascade")
		}
		child := r.doc.Models[edge.next.model]
		if edge.next.action == "update" && (parent.Tenant != "" || child.Tenant != "") &&
			(edge.rule != "SET NULL" || slices.Contains(fk.Fields, child.Tenant)) {
			return forest.Forbidden("cannot verify cascading key change")
		}
		if child.Tenant == "" {
			continue
		}
		q := statement{request: r}
		filter := record{}
		for i, ref := range fk.References {
			if _, ok := row[ref]; !ok {
				return forest.Forbidden("cannot verify cascading change")
			}
			filter[fk.Fields[i]] = row[ref]
		}
		q.equal("", filter)
		tenant, err := q.tenantMatch(child, "")
		if err != nil {
			return err
		}
		column := q.quote(child.Tenant)
		q.predicates = append(q.predicates, "("+column+" IS NULL OR NOT ("+tenant+"))")
		var found int
		err = tx.QueryRowContext(r.ctx, "SELECT 1 FROM "+r.quote(child.Table)+q.where()+" LIMIT 1", q.params...).Scan(&found)
		if err == nil {
			return forest.Forbidden("cross-tenant cascade denied")
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return nil
}
