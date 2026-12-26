// Package dbschema inspects relational catalogs and renders reviewable migrations.
// It never executes a migration or reads application rows.
package dbschema

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nuulabhq/goforest/blueprint"
)

type catalog struct {
	doc      *blueprint.Document
	byTable  map[string]string
	warnings []string
}

// Inspect reads the main SQLite database, current PostgreSQL schema or selected
// MySQL database. No connection settings or application records enter the result.
// Warnings describe metadata that the portable blueprint cannot express.
func Inspect(ctx context.Context, db *sql.DB, dialect string) (*blueprint.Document, []string, error) {
	if db == nil {
		return nil, nil, fmt.Errorf("schema inspection requires a database")
	}
	c := &catalog{
		doc:     &blueprint.Document{Version: 1, Database: dialect, Name: "app", Models: make(map[string]blueprint.Model)},
		byTable: make(map[string]string),
	}
	var opts *sql.TxOptions
	switch dialect {
	case "sqlite":
	case "postgres", "mysql":
		opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	default:
		return nil, nil, fmt.Errorf("unsupported database %q", dialect)
	}
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	switch dialect {
	case "sqlite":
		err = c.sqlite(ctx, tx)
	case "postgres":
		err = c.postgres(ctx, tx)
	case "mysql":
		err = c.mysql(ctx, tx)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("inspect %s metadata: %w", dialect, err)
	}
	c.resolve()
	slices.Sort(c.warnings)
	return c.doc, c.warnings, nil
}

func (c *catalog) warn(format string, args ...any) {
	c.warnings = append(c.warnings, fmt.Sprintf(format, args...))
}

func (c *catalog) addTable(table string) error {
	name := blueprint.ModelName(table)
	if other, exists := c.doc.Models[name]; exists {
		return fmt.Errorf("tables %q and %q map to the same model %q", other.Table, table, name)
	}
	c.byTable[table] = name
	c.doc.Models[name] = blueprint.Model{
		Table: table, Fields: make(map[string]blueprint.Field), Relations: make(map[string]blueprint.Relation),
	}
	return nil
}

// scan closes the cursor before the next query, including on single-connection
// databases and drivers that cannot stream two result sets simultaneously.
func scan(ctx context.Context, tx *sql.Tx, query string, visit func(*sql.Rows) error, args ...any) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := visit(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

var (
	typeSize = regexp.MustCompile(`\([^)]*\)`)
	sqlCast  = regexp.MustCompile(`::(character varying|text|timestamp( with(out)? time zone)?|boolean|smallint|integer|bigint|numeric|jsonb?|uuid|date)$`)
)

func portableType(dialect, native string) string {
	t := strings.ToLower(strings.TrimSpace(native))
	if dialect == "mysql" && t == "tinyint(1)" {
		return "bool"
	}
	base := strings.TrimSpace(typeSize.ReplaceAllString(t, ""))
	base = strings.TrimSuffix(base, " unsigned")
	switch base {
	case "char", "nchar", "character", "character varying", "varchar", "nvarchar", "varying character":
		return "string"
	case "text", "longtext", "mediumtext", "tinytext", "clob":
		return "text"
	case "integer", "int", "smallint", "int2", "int4", "tinyint", "mediumint", "serial", "smallserial":
		return "int"
	case "bigint", "int8", "bigserial":
		return "bigint"
	case "double precision", "double", "real", "float", "float4", "float8":
		return "float"
	case "numeric", "decimal":
		if _, prec, found := strings.Cut(t, "("); found {
			v := "decimal(" + strings.ReplaceAll(prec, " ", "")
			if validDecimal(v) {
				return v
			}
		}
		return "decimal"
	case "boolean", "bool":
		return "bool"
	case "timestamp", "datetime", "timestamp with time zone", "timestamp without time zone", "timestamptz":
		return "datetime"
	case "date", "uuid":
		return base
	case "json", "jsonb":
		return "json"
	case "blob", "longblob", "mediumblob", "tinyblob", "bytea", "binary", "varbinary":
		return "bytes"
	}
	return ""
}

func (c *catalog) column(table, name, native string, nullable, auto, generated bool, def sql.NullString, labels []string) {
	dialect := c.doc.Database
	f := blueprint.Field{
		Type: portableType(dialect, native), SQLType: native, Nullable: nullable,
		AutoIncrement: auto, Generated: generated, Sensitive: blueprint.IsSensitive(name),
	}
	if len(labels) > 0 {
		f.Type, f.Enum = "enum", labels
	} else if f.Type == "" {
		c.warn("%s.%s has an unsupported native type; mapped to read-only text", table, name)
		f.Type, f.Generated = "text", true
	}
	if generated {
		c.warn("%s.%s is generated; its expression is not exported", table, name)
	}
	if def.Valid && !auto && !generated {
		d := strings.TrimSpace(def.String)
		switch dialect {
		case "postgres":
			d = sqlCast.ReplaceAllString(d, "")
			if d == "now()" {
				d = "CURRENT_TIMESTAMP"
			}
		case "mysql":
			// information_schema returns string literals without enclosing quotes.
			switch {
			case f.Type == "string" || f.Type == "text" || f.Type == "bytes" || f.Type == "uuid" || f.Type == "json" || f.Type == "enum":
				d = quoteLiteral(def.String)
			case f.Type == "date" || f.Type == "datetime":
				if strings.EqualFold(d, "CURRENT_TIMESTAMP()") {
					d = "CURRENT_TIMESTAMP"
				} else if !strings.EqualFold(d, "CURRENT_TIMESTAMP") && !strings.EqualFold(d, "CURRENT_DATE") {
					d = quoteLiteral(def.String)
				}
			}
		}
		if f.Sensitive || !validDefault(d) {
			c.warn("%s.%s default omitted (sensitive or unsupported expression)", table, name)
		} else {
			f.Default = d
		}
	}
	c.doc.Models[c.byTable[table]].Fields[name] = f
}

// Index rows arrive in key order. Omit the whole index if any key is an
// expression, a prefix or a partial key. A partial unique index does not
// establish a one-to-one relationship.
func (c *catalog) indexes(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	var lastTable, lastIndex string
	var unsupported bool
	var idx blueprint.Index
	flush := func() {
		if lastTable == "" || blueprint.IsReservedTable(lastTable) {
			return
		}
		if unsupported {
			c.warn("%s.%s is a partial, expression, prefix or nonstandard index; omitted", lastTable, lastIndex)
			return
		}
		name := c.byTable[lastTable]
		m := c.doc.Models[name]
		if idx.Unique && len(idx.Fields) == 1 {
			field := idx.Fields[0]
			f := m.Fields[field]
			f.Unique = true
			m.Fields[field] = f
		}
		m.Indexes = append(m.Indexes, idx)
		c.doc.Models[name] = m
	}
	err := scan(ctx, tx, query, func(rows *sql.Rows) error {
		var table, index string
		var field sql.NullString
		var unique, skip bool
		if err := rows.Scan(&table, &index, &unique, &field, &skip); err != nil {
			return err
		}
		if table != lastTable || index != lastIndex {
			flush()
			lastTable, lastIndex = table, index
			idx, unsupported = blueprint.Index{Name: index, Unique: unique}, false
		}
		unsupported = unsupported || skip || !field.Valid
		idx.Fields = append(idx.Fields, field.String)
		return nil
	}, args...)
	flush()
	return err
}

// constraints consumes one row per ordered column, preserving composite key
// order and both referential actions. Target model names are resolved later.
func (c *catalog) constraints(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	var lastTable, lastKey string
	return scan(ctx, tx, query, func(rows *sql.Rows) error {
		var table, key, field string
		var target, reference, onUpdate, onDelete sql.NullString
		var primary, external bool
		if err := rows.Scan(&table, &key, &primary, &field, &target, &reference, &onUpdate, &onDelete, &external); err != nil {
			return err
		}
		if blueprint.IsReservedTable(table) {
			return nil
		}
		name := c.byTable[table]
		m := c.doc.Models[name]
		newKey := table != lastTable || key != lastKey
		lastKey, lastTable = key, table
		if primary {
			m.PrimaryKey = append(m.PrimaryKey, field)
		} else if external {
			if newKey {
				c.warn("%s.%s references a different schema; omitted", table, key)
			}
		} else {
			if newKey {
				m.ForeignKeys = append(m.ForeignKeys, blueprint.ForeignKey{Model: target.String, OnUpdate: onUpdate.String, OnDelete: onDelete.String})
			}
			fk := &m.ForeignKeys[len(m.ForeignKeys)-1]
			fk.Fields = append(fk.Fields, field)
			if reference.Valid {
				fk.References = append(fk.References, reference.String)
			}
		}
		c.doc.Models[name] = m
		return nil
	}, args...)
}

func (c *catalog) resolve() {
	models := c.doc.Models
	names := slices.Sorted(maps.Keys(models))
	for _, name := range names {
		m := models[name]
		if len(m.PrimaryKey) == 0 {
			c.warn("%s has no primary key; choose a stable key before building an API", m.Table)
		}
		for _, col := range m.PrimaryKey {
			f := m.Fields[col]
			f.Nullable = false
			m.Fields[col] = f
		}
		fks := m.ForeignKeys[:0]
		for _, fk := range m.ForeignKeys {
			target, ok := c.byTable[fk.Model]
			if !ok {
				c.warn("%s references an unavailable table %s; foreign key omitted", m.Table, fk.Model)
				continue
			}
			fk.Model = target
			if len(fk.References) == 0 {
				fk.References = slices.Clone(models[target].PrimaryKey)
			}
			if len(fk.References) != len(fk.Fields) {
				c.warn("%s has an unresolved foreign key to %s; omitted", m.Table, target)
				continue
			}
			fks = append(fks, fk)
		}
		m.ForeignKeys = fks
		models[name] = m
	}
	for _, name := range names {
		m := models[name]
		for _, fk := range m.ForeignKeys {
			if len(fk.Fields) != 1 {
				c.warn("%s has a composite foreign key to %s; preserved without a shorthand relation", m.Table, fk.Model)
				continue
			}
			field, ref := fk.Fields[0], fk.References[0]
			parent := models[fk.Model]
			key := strings.TrimSuffix(field, "_id")
			if key == field || key == "" {
				key = blueprint.Snake(fk.Model)
			}
			addRelation(m, key, blueprint.Relation{Kind: "belongsTo", Model: fk.Model, ForeignKey: field, References: ref})
			kind, inverse := "hasMany", blueprint.Snake(m.Table)
			if isUnique(m, fk.Fields) {
				kind, inverse = "hasOne", blueprint.Snake(name)
			}
			addRelation(parent, inverse, blueprint.Relation{Kind: kind, Model: name, ForeignKey: field, References: ref})
		}
		// Only promote pure join tables whose pair of keys is unique. An order
		// with customer_id and product_id is not itself a many-to-many join.
		if len(m.ForeignKeys) != 2 || len(m.Fields) != 2 {
			continue
		}
		a, b := m.ForeignKeys[0], m.ForeignKeys[1]
		if a.Model == b.Model || len(a.Fields) != 1 || len(b.Fields) != 1 || a.Fields[0] == b.Fields[0] ||
			!isUnique(m, []string{a.Fields[0], b.Fields[0]}) || isUnique(m, a.Fields) || isUnique(m, b.Fields) ||
			!slices.Equal(a.References, models[a.Model].PrimaryKey) || !slices.Equal(b.References, models[b.Model].PrimaryKey) {
			continue
		}
		for range 2 {
			addRelation(models[a.Model], blueprint.Snake(models[b.Model].Table), blueprint.Relation{
				Kind: "manyToMany", Model: b.Model, Through: name, ForeignKey: a.Fields[0], JoinKey: b.Fields[0],
			})
			a, b = b, a
		}
	}
}

func addRelation(m blueprint.Model, key string, rel blueprint.Relation) {
	name := key
	for i := 2; ; i++ {
		_, hasField := m.Fields[name]
		_, hasRel := m.Relations[name]
		if !hasField && !hasRel {
			m.Relations[name] = rel
			return
		}
		name = fmt.Sprintf("%s_%d", key, i)
	}
}

func isUnique(m blueprint.Model, fields []string) bool {
	matches := func(key []string) bool {
		if len(key) != len(fields) {
			return false
		}
		for _, field := range fields {
			if !slices.Contains(key, field) {
				return false
			}
		}
		return true
	}
	if matches(m.PrimaryKey) || (len(fields) == 1 && m.Fields[fields[0]].Unique) {
		return true
	}
	for _, idx := range m.Indexes {
		if idx.Unique && matches(idx.Fields) {
			return true
		}
	}
	return false
}
