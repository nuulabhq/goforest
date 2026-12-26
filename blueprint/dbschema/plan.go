package dbschema

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nuulabhq/goforest/blueprint"
)

// Plan contains individual statements suitable for database/sql. A blocked
// plan has no executable statements, even if some changes would be additive.
// Destructive describes the forward migration only. Down may discard data.
type Plan struct {
	Up          []string `json:"up"`
	Down        []string `json:"down"`
	Blocked     []string `json:"blocked,omitempty"`
	Destructive bool     `json:"destructive"`
}

// SQL renders a review file in Forest's migration format.
func (p Plan) SQL() string {
	var b strings.Builder
	b.WriteString("-- +migrate Up\n")
	for _, stmt := range p.Up {
		b.WriteString(stmt + ";\n\n")
	}
	b.WriteString("-- +migrate Down\n")
	for _, stmt := range p.Down {
		b.WriteString(stmt + ";\n\n")
	}
	return b.String()
}

func (p *Plan) add(up, down string) {
	p.Up = append(p.Up, up)
	p.Down = append(p.Down, down)
}

func (p *Plan) block(destructive bool, format string, args ...any) {
	p.Destructive = p.Destructive || destructive
	p.Blocked = append(p.Blocked, fmt.Sprintf(format, args...))
}

type table struct {
	blueprint.Model
	columns map[string]string
	indexes map[string]blueprint.Index
	keys    map[string]foreignKey
}

type foreignKey struct {
	// column is set only for potential inline SQLite references.
	column, reference, clause string
}

// schema turns a normalized document into validated physical objects. Physical
// names, not Go model names, determine whether a database object changed.
func (d dialect) schema(doc *blueprint.Document) (map[string]table, error) {
	tables := map[string]table{}
	if doc == nil {
		return tables, nil
	}
	seen := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(doc.Models)) {
		m := doc.Models[name]
		if !identifier.MatchString(m.Table) || blueprint.IsReservedTable(m.Table) || seen[strings.ToLower(m.Table)] || len(m.Fields) == 0 {
			return nil, fmt.Errorf("empty, reserved, invalid or duplicate table %q", m.Table)
		}
		seen[strings.ToLower(m.Table)] = true
		if len(m.PrimaryKey) > 0 {
			if err := checkColumns(m, m.PrimaryKey); err != nil {
				return nil, err
			}
		}
		t := table{m, map[string]string{}, map[string]blueprint.Index{}, map[string]foreignKey{}}
		columns := map[string]bool{}
		for _, col := range slices.Sorted(maps.Keys(m.Fields)) {
			f := m.Fields[col]
			if !identifier.MatchString(col) || columns[strings.ToLower(col)] {
				return nil, fmt.Errorf("%s: invalid or duplicate column %q", m.Table, col)
			}
			columns[strings.ToLower(col)] = true
			if f.Nullable && slices.Contains(m.PrimaryKey, col) {
				return nil, fmt.Errorf("%s.%s: nullable primary key", m.Table, col)
			}
			if f.AutoIncrement && (len(m.PrimaryKey) != 1 || m.PrimaryKey[0] != col) {
				return nil, fmt.Errorf("%s.%s: auto increment requires a single primary key", m.Table, col)
			}
			def, err := d.column(m.Table, col, f)
			if err != nil {
				return nil, fmt.Errorf("%s.%s: %w", m.Table, col, err)
			}
			if d == "postgres" && f.Type == "enum" {
				typeName := strings.ToLower(derivedName("enum", m.Table, col))
				if seen[typeName] {
					return nil, fmt.Errorf("%s.%s: duplicate enum type name", m.Table, col)
				}
				seen[typeName] = true
			}
			t.columns[col] = def
		}
		for _, idx := range d.keyIndexes(m) {
			key := strings.ToLower(idx.Name)
			if d == "mysql" {
				key = strings.ToLower(m.Table) + "." + key
			}
			if !identifier.MatchString(idx.Name) || seen[key] {
				return nil, fmt.Errorf("%s: invalid or duplicate index %q", m.Table, idx.Name)
			}
			seen[key] = true
			if err := checkColumns(m, idx.Fields); err != nil {
				return nil, err
			}
			t.indexes[idx.Name] = idx
		}
		for _, fk := range m.ForeignKeys {
			parent, ok := doc.Models[fk.Model]
			if !ok {
				return nil, fmt.Errorf("%s: missing target model %q", m.Table, fk.Model)
			}
			ref, err := d.references(parent, m, fk)
			if err != nil {
				return nil, err
			}
			key := derivedName("fk", m.Table, strings.Join(fk.Fields, "_"), parent.Table)
			if _, exists := t.keys[key]; exists {
				return nil, fmt.Errorf("%s: duplicate foreign key %q", m.Table, key)
			}
			k := foreignKey{reference: ref, clause: "FOREIGN KEY " + d.list(fk.Fields) + " " + ref}
			if len(fk.Fields) == 1 {
				k.column = fk.Fields[0]
			}
			t.keys[key] = k
		}
		tables[m.Table] = t
	}
	return tables, nil
}

// Diff plans a complete additive migration from prev (nil for a fresh
// application). Drops, rewrites and required additions without a backfill are
// reported for manual review. It neither opens a database nor executes SQL.
func Diff(prev, next *blueprint.Document) (Plan, error) {
	var plan Plan
	if next == nil || (next.Database != "sqlite" && next.Database != "postgres" && next.Database != "mysql") {
		return plan, fmt.Errorf("expected sqlite, postgres or mysql target schema")
	}
	if prev != nil && prev.Database != next.Database {
		return plan, fmt.Errorf("changing databases requires an explicit data migration")
	}
	d := dialect(next.Database)
	before, err := d.schema(prev)
	if err != nil {
		return plan, fmt.Errorf("previous schema: %w", err)
	}
	after, err := d.schema(next)
	if err != nil {
		return plan, fmt.Errorf("desired schema: %w", err)
	}
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if _, ok := after[name]; !ok {
			plan.block(true, "dropping or renaming table %s requires a manual migration", name)
		}
	}
	names := creationOrder(after, next)
	for _, name := range names {
		old, ok := before[name]
		if d == "postgres" {
			for _, col := range slices.Sorted(maps.Keys(after[name].Fields)) {
				f := after[name].Fields[col]
				if _, exists := old.Fields[col]; exists || f.Type != "enum" {
					continue
				}
				typ := d.quote(derivedName("enum", name, col))
				list, _ := enumList(f) // Already validated in schema.
				plan.add("CREATE TYPE "+typ+" AS ENUM "+list, "DROP TYPE "+typ)
			}
		}
		if !ok {
			d.create(&plan, after[name])
		} else {
			d.alter(&plan, old, after[name])
		}
		d.planIndexes(&plan, old, after[name])
	}
	// Install server-side constraints only after all tables and indexes exist.
	// SQLite accepts forward references, but only supports inline foreign keys.
	for _, name := range names {
		d.planKeys(&plan, before[name], after[name])
	}
	if len(plan.Blocked) != 0 {
		plan.Up, plan.Down = nil, nil
	} else {
		slices.Reverse(plan.Down)
	}
	return plan, nil
}

// Parents must survive until their dependents have been dropped. SQLite
// rolls back inline references in this order, including with live rows.
func creationOrder(after map[string]table, next *blueprint.Document) []string {
	var names []string
	visited := make(map[string]bool)
	var visit func(string)
	visit = func(name string) {
		if visited[name] {
			return
		}
		visited[name] = true
		var parents []string
		for _, fk := range after[name].ForeignKeys {
			parents = append(parents, next.Models[fk.Model].Table)
		}
		slices.Sort(parents)
		for _, parent := range parents {
			visit(parent)
		}
		names = append(names, name)
	}
	for _, name := range slices.Sorted(maps.Keys(after)) {
		visit(name)
	}
	return names
}

func (d dialect) create(p *Plan, t table) {
	var parts []string
	pkInline := false
	for _, name := range slices.Sorted(maps.Keys(t.columns)) {
		f := t.Fields[name]
		if f.Generated {
			p.block(false, "%s.%s requires a manual generated column expression", t.Table, name)
		}
		pkInline = pkInline || (d == "sqlite" && f.AutoIncrement)
		parts = append(parts, t.columns[name])
	}
	if len(t.PrimaryKey) > 0 && !pkInline {
		parts = append(parts, "PRIMARY KEY "+d.list(t.PrimaryKey))
	}
	if d == "sqlite" {
		for _, key := range slices.Sorted(maps.Keys(t.keys)) {
			parts = append(parts, t.keys[key].clause)
		}
	}
	q := d.quote(t.Table)
	p.add("CREATE TABLE "+q+" (\n  "+strings.Join(parts, ",\n  ")+"\n)", "DROP TABLE "+q)
}

func (d dialect) alter(p *Plan, old, t table) {
	if !slices.Equal(t.PrimaryKey, old.PrimaryKey) {
		p.block(true, "%s primary key changed", t.Table)
	}
	for _, col := range slices.Sorted(maps.Keys(old.columns)) {
		if _, ok := t.columns[col]; !ok {
			p.block(true, "dropping or renaming column %s.%s requires a manual migration", t.Table, col)
		}
	}
	for _, col := range slices.Sorted(maps.Keys(t.columns)) {
		f := t.Fields[col]
		if was, ok := old.columns[col]; ok {
			if was != t.columns[col] || f.Generated != old.Fields[col].Generated || !slices.Equal(f.Enum, old.Fields[col].Enum) {
				p.block(true, "changing column %s.%s requires a manual migration", t.Table, col)
			}
			continue
		}
		if !f.Nullable && f.Default == "" {
			p.block(false, "%s.%s is required; provide a default or add it nullable and backfill first", t.Table, col)
		}
		if f.Generated || f.AutoIncrement || (d == "sqlite" && strings.HasPrefix(strings.ToUpper(f.Default), "CURRENT_")) {
			p.block(false, "%s.%s requires rebuilding the table or a manual migration", t.Table, col)
		}
		prefix := "ALTER TABLE " + d.quote(t.Table)
		def := t.columns[col]
		if d == "sqlite" && f.Nullable && (f.Default == "" || strings.EqualFold(f.Default, "NULL")) {
			// SQLite can add a nullable reference inline in the same
			// ALTER as its new column. Other FK changes need a rebuild.
			for _, name := range slices.Sorted(maps.Keys(t.keys)) {
				if key := t.keys[name]; key.column == col {
					def += " " + key.reference
					delete(t.keys, name)
				}
			}
		}
		p.add(prefix+" ADD COLUMN "+def, prefix+" DROP COLUMN "+d.quote(col))
	}
}

func (d dialect) planIndexes(p *Plan, old, t table) {
	for _, name := range slices.Sorted(maps.Keys(old.indexes)) {
		if _, ok := t.indexes[name]; !ok {
			p.block(true, "removing index %s.%s requires a manual migration", t.Table, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(t.indexes)) {
		idx := t.indexes[name]
		if was, ok := old.indexes[name]; ok {
			if was.Unique != idx.Unique || !slices.Equal(was.Fields, idx.Fields) {
				p.block(true, "changing index %s.%s requires a manual migration", t.Table, name)
			}
			continue
		}
		prefix, drop := "CREATE ", "DROP INDEX "+d.quote(name)
		if idx.Unique {
			prefix += "UNIQUE "
		}
		if d == "mysql" {
			drop += " ON " + d.quote(t.Table)
		}
		p.add(prefix+"INDEX "+d.quote(name)+" ON "+d.quote(t.Table)+" "+d.list(idx.Fields), drop)
	}
}

func (d dialect) planKeys(p *Plan, old, t table) {
	for _, key := range slices.Sorted(maps.Keys(old.keys)) {
		if t.keys[key] != old.keys[key] {
			p.block(true, "removing or changing foreign key %s requires a manual migration", key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(t.keys)) {
		if _, ok := old.keys[key]; ok {
			continue
		}
		if d == "sqlite" {
			if old.Table != "" {
				p.block(false, "adding foreign key %s to an existing SQLite table requires a rebuild", key)
			}
			continue
		}
		prefix := "ALTER TABLE " + d.quote(t.Table)
		drop := " DROP CONSTRAINT "
		if d == "mysql" {
			drop = " DROP FOREIGN KEY "
		}
		p.add(prefix+" ADD CONSTRAINT "+d.quote(key)+" "+t.keys[key].clause, prefix+drop+d.quote(key))
	}
}
