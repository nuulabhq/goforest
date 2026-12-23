package orm

import (
	"context"
	"fmt"
	"strings"
)

// GenerateDDL returns the ordered SQL DDL statements (CREATE TABLE IF NOT EXISTS
// + CREATE INDEX IF NOT EXISTS) for the given model structs using the engine's dialect.
func (e *Engine) GenerateDDL(models ...any) ([]string, error) {
	var stmts []string
	d := e.dialect
	for _, m := range models {
		schema, err := SchemaOf(m)
		if err != nil {
			return nil, err
		}
		var colDefs []string
		var indexStmts []string

		for _, col := range schema.Columns {
			if col.PrimaryKey && col.AutoIncrement {
				colDefs = append(colDefs, d.AutoIncrementColumnDef(col))
				continue
			}

			var parts []string
			parts = append(parts, d.QuoteIdent(col.Column), d.ColumnType(col))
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
			if col.References != "" {
				fkClause := formatFKReference(d, col.References)
				if col.OnDelete != "" {
					fkClause += " ON DELETE " + col.OnDelete
				}
				if col.OnUpdate != "" {
					fkClause += " ON UPDATE " + col.OnUpdate
				}
				parts = append(parts, fkClause)
			}
			colDefs = append(colDefs, strings.Join(parts, " "))

			if col.Index != "" {
				indexStmts = append(indexStmts, fmt.Sprintf(
					"CREATE INDEX IF NOT EXISTS %s ON %s (%s)",
					d.QuoteIdent(col.Index),
					d.QuoteIdent(schema.Table),
					d.QuoteIdent(col.Column),
				))
			}
		}

		createTable := fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (\n  %s\n)",
			d.QuoteIdent(schema.Table),
			strings.Join(colDefs, ",\n  "),
		)
		stmts = append(stmts, createTable)
		stmts = append(stmts, indexStmts...)
		if len(schema.RLSPolicies) > 0 {
			stmts = append(stmts, GenerateRLSDDL(d, schema.Table, schema.RLSPolicies)...)
		}
	}
	return stmts, nil
}

// AutoMigrate creates tables and indexes for the provided models inside a transaction.
func (e *Engine) AutoMigrate(ctx context.Context, models ...any) error {
	stmts, err := e.GenerateDDL(models...)
	if err != nil {
		return err
	}
	if len(stmts) == 0 {
		return nil
	}
	return e.Transaction(ctx, func(txCtx context.Context) error {
		for _, stmt := range stmts {
			if _, err := e.execSQL(txCtx, "schema", "migrate", stmt); err != nil {
				return fmt.Errorf("orm: auto-migrate failed on %q: %w", stmt, err)
			}
		}
		return nil
	})
}

func formatFKReference(d Dialect, ref string) string {
	ref = strings.TrimSpace(ref)
	if tbl, rest, ok := strings.Cut(ref, "("); ok {
		col := strings.TrimSuffix(strings.TrimSpace(rest), ")")
		return fmt.Sprintf("REFERENCES %s(%s)", d.QuoteIdent(strings.TrimSpace(tbl)), d.QuoteIdent(col))
	}
	return fmt.Sprintf("REFERENCES %s(%s)", d.QuoteIdent(ref), d.QuoteIdent("id"))
}
