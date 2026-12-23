package orm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SchemaSnapshot captures the tables, columns, and indexes of a set of models
// for Drizzle-kit / Prisma-style schema diffing and migration generation.
type SchemaSnapshot struct {
	Tables map[string]*TableSnapshot `json:"tables"`
}

// TableSnapshot describes a single table in a SchemaSnapshot.
type TableSnapshot struct {
	Name    string                     `json:"name"`
	Columns map[string]*ColumnSnapshot `json:"columns"`
	Indexes map[string]string          `json:"indexes"` // indexName -> columnName
}

// ColumnSnapshot describes a column's DDL shape.
type ColumnSnapshot struct {
	Name          string `json:"name"`
	SQLType       string `json:"sql_type"`
	PrimaryKey    bool   `json:"primary_key,omitempty"`
	AutoIncrement bool   `json:"auto_increment,omitempty"`
	NotNull       bool   `json:"not_null,omitempty"`
	Unique        bool   `json:"unique,omitempty"`
	Default       string `json:"default,omitempty"`
}

// Snapshot builds a SchemaSnapshot for the given models using the engine's dialect.
func (e *Engine) Snapshot(models ...any) (*SchemaSnapshot, error) {
	snap := &SchemaSnapshot{Tables: make(map[string]*TableSnapshot)}
	for _, m := range models {
		s, err := SchemaOf(m)
		if err != nil {
			return nil, err
		}
		ts := &TableSnapshot{
			Name:    s.Table,
			Columns: make(map[string]*ColumnSnapshot),
			Indexes: make(map[string]string),
		}
		for _, col := range s.Columns {
			ts.Columns[col.Column] = &ColumnSnapshot{
				Name:          col.Column,
				SQLType:       e.dialect.ColumnType(col),
				PrimaryKey:    col.PrimaryKey,
				AutoIncrement: col.AutoIncrement,
				NotNull:       col.NotNull,
				Unique:        col.Unique,
				Default:       col.Default,
			}
			if col.Index != "" {
				ts.Indexes[col.Index] = col.Column
			}
		}
		snap.Tables[s.Table] = ts
	}
	return snap, nil
}

// DiffPlan holds incremental SQL migration statements between two SchemaSnapshots.
type DiffPlan struct {
	UpStatements   []string
	DownStatements []string
}

// DiffSchemas computes incremental DDL statements (CREATE TABLE, ALTER TABLE ADD COLUMN,
// CREATE INDEX, and corresponding DOWN statements) to migrate from prev to next.
func (e *Engine) DiffSchemas(prev, next *SchemaSnapshot) *DiffPlan {
	plan := &DiffPlan{}
	if prev == nil {
		prev = &SchemaSnapshot{Tables: map[string]*TableSnapshot{}}
	}
	if next == nil {
		return plan
	}
	d := e.dialect

	for tableName, nextTable := range next.Tables {
		prevTable, existed := prev.Tables[tableName]
		if !existed {
			var colDefs []string
			for _, col := range nextTable.Columns {
				colDefs = append(colDefs, renderSnapshotColDef(d, col))
			}
			plan.UpStatements = append(plan.UpStatements, fmt.Sprintf(
				"CREATE TABLE IF NOT EXISTS %s (\n  %s\n)",
				d.QuoteIdent(tableName),
				strings.Join(colDefs, ",\n  "),
			))
			plan.DownStatements = append(plan.DownStatements, fmt.Sprintf(
				"DROP TABLE IF EXISTS %s", d.QuoteIdent(tableName),
			))
			for idxName, colName := range nextTable.Indexes {
				plan.UpStatements = append(plan.UpStatements, fmt.Sprintf(
					"CREATE INDEX IF NOT EXISTS %s ON %s (%s)",
					d.QuoteIdent(idxName), d.QuoteIdent(tableName), d.QuoteIdent(colName),
				))
				plan.DownStatements = append(plan.DownStatements, fmt.Sprintf(
					"DROP INDEX IF EXISTS %s", d.QuoteIdent(idxName),
				))
			}
			continue
		}

		// Diff newly added columns
		for colName, nextCol := range nextTable.Columns {
			if _, exists := prevTable.Columns[colName]; !exists {
				plan.UpStatements = append(plan.UpStatements, fmt.Sprintf(
					"ALTER TABLE %s ADD COLUMN %s",
					d.QuoteIdent(tableName),
					renderSnapshotColDef(d, nextCol),
				))
				plan.DownStatements = append(plan.DownStatements, fmt.Sprintf(
					"ALTER TABLE %s DROP COLUMN %s",
					d.QuoteIdent(tableName),
					d.QuoteIdent(colName),
				))
			}
		}

		// Diff newly added indexes
		for idxName, colName := range nextTable.Indexes {
			if _, exists := prevTable.Indexes[idxName]; !exists {
				plan.UpStatements = append(plan.UpStatements, fmt.Sprintf(
					"CREATE INDEX IF NOT EXISTS %s ON %s (%s)",
					d.QuoteIdent(idxName), d.QuoteIdent(tableName), d.QuoteIdent(colName),
				))
				plan.DownStatements = append(plan.DownStatements, fmt.Sprintf(
					"DROP INDEX IF EXISTS %s", d.QuoteIdent(idxName),
				))
			}
		}
	}

	return plan
}

// ExportMigrationSQL writes a timestamped SQL migration file (with -- +up and -- +down
// sections) to dir, similar to `drizzle-kit generate` / `prisma migrate diff`.
func (e *Engine) ExportMigrationSQL(dir, name string, plan *DiffPlan) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	ts := time.Now().UTC().Format("20060102150405")
	safeName := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), " ", "_")
	if safeName == "" {
		safeName = "migration"
	}
	filename := filepath.Join(dir, fmt.Sprintf("%s_%s.sql", ts, safeName))

	var b strings.Builder
	b.WriteString("-- Forest ORM Migration: " + safeName + "\n")
	b.WriteString("-- Dialect: " + e.dialect.Name() + "\n\n")
	b.WriteString("-- +migrate Up\n")
	for _, stmt := range plan.UpStatements {
		b.WriteString(stmt)
		b.WriteString(";\n\n")
	}
	b.WriteString("-- +migrate Down\n")
	for _, stmt := range plan.DownStatements {
		b.WriteString(stmt)
		b.WriteString(";\n\n")
	}

	if err := os.WriteFile(filename, []byte(b.String()), 0o644); err != nil {
		return "", err
	}
	return filename, nil
}

func renderSnapshotColDef(d Dialect, col *ColumnSnapshot) string {
	if col.PrimaryKey && col.AutoIncrement {
		switch d.Name() {
		case "sqlite":
			return fmt.Sprintf("%s INTEGER PRIMARY KEY AUTOINCREMENT", d.QuoteIdent(col.Name))
		case "mysql":
			return fmt.Sprintf("%s BIGINT AUTO_INCREMENT PRIMARY KEY", d.QuoteIdent(col.Name))
		default:
			return fmt.Sprintf("%s BIGSERIAL PRIMARY KEY", d.QuoteIdent(col.Name))
		}
	}
	parts := []string{d.QuoteIdent(col.Name), col.SQLType}
	if col.PrimaryKey {
		parts = append(parts, "PRIMARY KEY")
	}
	if col.NotNull && !col.PrimaryKey {
		parts = append(parts, "NOT NULL")
	}
	if col.Unique && !col.PrimaryKey {
		parts = append(parts, "UNIQUE")
	}
	if col.Default != "" {
		parts = append(parts, "DEFAULT "+col.Default)
	}
	return strings.Join(parts, " ")
}
