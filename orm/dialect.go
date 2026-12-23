// Package orm provides Forest's pure-Go, type-safe generic ORM.
//
// It combines NestJS/TypeORM-style Repository injection (orm.Module +
// orm.ForFeature[T]()), Laravel/Eloquent-style fluent queries, soft deletes,
// eager-loaded relations (HasMany, HasOne, BelongsTo), JSON columns, lifecycle
// hooks, pagination, transactions, DDL auto-migrations, and built-in Forest
// distributed tracing.
package orm

import (
	"fmt"
	"reflect"
	"strings"
)

// Dialect encapsulates SQL syntax differences across database engines.
type Dialect interface {
	// Name returns the dialect identifier ("postgres", "sqlite", "mysql").
	Name() string
	// Placeholder returns the parameter placeholder for 1-indexed arg position n.
	Placeholder(n int) string
	// QuoteIdent quotes a table or column identifier safely.
	QuoteIdent(ident string) string
	// SupportsReturning reports whether INSERT ... RETURNING is supported.
	SupportsReturning() bool
	// ColumnType maps a Go field type and struct tag metadata to a SQL column type.
	ColumnType(col *ColumnSchema) string
	// AutoIncrementColumnDef returns the full column definition for an auto-increment PK.
	AutoIncrementColumnDef(col *ColumnSchema) string
	// UpsertClause renders the dialect-specific ON CONFLICT / ON DUPLICATE KEY clause.
	UpsertClause(conflictCols []string, updateCols []string) string
}

// PostgresDialect targets PostgreSQL (pgx or database/sql).
type PostgresDialect struct{}

func (PostgresDialect) Name() string            { return "postgres" }
func (PostgresDialect) Placeholder(n int) string { return fmt.Sprintf("$%d", n) }
func (PostgresDialect) QuoteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}
func (PostgresDialect) SupportsReturning() bool { return true }

func (d PostgresDialect) AutoIncrementColumnDef(col *ColumnSchema) string {
	sqlType := "BIGSERIAL"
	if col.GoType.Kind() == reflect.Int32 || col.GoType.Kind() == reflect.Uint32 {
		sqlType = "SERIAL"
	}
	if col.SQLType != "" {
		sqlType = col.SQLType
	}
	return fmt.Sprintf("%s %s PRIMARY KEY", d.QuoteIdent(col.Column), sqlType)
}

func (PostgresDialect) ColumnType(col *ColumnSchema) string {
	if col.SQLType != "" {
		return col.SQLType
	}
	if col.IsVector {
		if col.VectorDims > 0 {
			return fmt.Sprintf("vector(%d)", col.VectorDims)
		}
		return "vector"
	}
	if col.IsJSON {
		return "JSONB"
	}
	t := derefReflectType(col.GoType)
	if t.PkgPath() == "time" && t.Name() == "Time" {
		return "TIMESTAMPTZ"
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return "BYTEA"
	}
	switch t.Kind() {
	case reflect.Bool:
		return "BOOLEAN"
	case reflect.Int8, reflect.Int16, reflect.Uint8, reflect.Uint16:
		return "SMALLINT"
	case reflect.Int32, reflect.Uint32:
		return "INTEGER"
	case reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint64:
		return "BIGINT"
	case reflect.Float32:
		return "REAL"
	case reflect.Float64:
		return "DOUBLE PRECISION"
	case reflect.String:
		return "TEXT"
	default:
		return "JSONB"
	}
}

func (d PostgresDialect) UpsertClause(conflictCols, updateCols []string) string {
	quotedConflict := make([]string, len(conflictCols))
	for i, c := range conflictCols {
		quotedConflict[i] = d.QuoteIdent(c)
	}
	if len(updateCols) == 0 {
		return fmt.Sprintf("ON CONFLICT (%s) DO NOTHING", strings.Join(quotedConflict, ", "))
	}
	sets := make([]string, len(updateCols))
	for i, c := range updateCols {
		q := d.QuoteIdent(c)
		sets[i] = fmt.Sprintf("%s = EXCLUDED.%s", q, q)
	}
	return fmt.Sprintf("ON CONFLICT (%s) DO UPDATE SET %s",
		strings.Join(quotedConflict, ", "),
		strings.Join(sets, ", "),
	)
}

// SQLiteDialect targets SQLite 3.35+ (supports RETURNING and ON CONFLICT).
type SQLiteDialect struct{}

func (SQLiteDialect) Name() string             { return "sqlite" }
func (SQLiteDialect) Placeholder(_ int) string { return "?" }
func (SQLiteDialect) QuoteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}
func (SQLiteDialect) SupportsReturning() bool { return true }

func (d SQLiteDialect) AutoIncrementColumnDef(col *ColumnSchema) string {
	return fmt.Sprintf("%s INTEGER PRIMARY KEY AUTOINCREMENT", d.QuoteIdent(col.Column))
}

func (SQLiteDialect) ColumnType(col *ColumnSchema) string {
	if col.SQLType != "" {
		return col.SQLType
	}
	if col.IsVector {
		return "TEXT"
	}
	if col.IsJSON {
		return "TEXT"
	}
	t := derefReflectType(col.GoType)
	if t.PkgPath() == "time" && t.Name() == "Time" {
		return "DATETIME"
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return "BLOB"
	}
	switch t.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "INTEGER"
	case reflect.Float32, reflect.Float64:
		return "REAL"
	default:
		return "TEXT"
	}
}

func (d SQLiteDialect) UpsertClause(conflictCols, updateCols []string) string {
	return PostgresDialect{}.UpsertClause(conflictCols, updateCols)
}

// MySQLDialect targets MySQL 8+ / MariaDB.
type MySQLDialect struct{}

func (MySQLDialect) Name() string             { return "mysql" }
func (MySQLDialect) Placeholder(_ int) string { return "?" }
func (MySQLDialect) QuoteIdent(ident string) string {
	return "`" + strings.ReplaceAll(ident, "`", "``") + "`"
}
func (MySQLDialect) SupportsReturning() bool { return false }

func (d MySQLDialect) AutoIncrementColumnDef(col *ColumnSchema) string {
	sqlType := "BIGINT"
	if col.SQLType != "" {
		sqlType = col.SQLType
	}
	return fmt.Sprintf("%s %s AUTO_INCREMENT PRIMARY KEY", d.QuoteIdent(col.Column), sqlType)
}

func (MySQLDialect) ColumnType(col *ColumnSchema) string {
	if col.SQLType != "" {
		return col.SQLType
	}
	if col.IsVector {
		return "JSON"
	}
	if col.IsJSON {
		return "JSON"
	}
	t := derefReflectType(col.GoType)
	if t.PkgPath() == "time" && t.Name() == "Time" {
		return "DATETIME(6)"
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return "LONGBLOB"
	}
	switch t.Kind() {
	case reflect.Bool:
		return "TINYINT(1)"
	case reflect.Int8, reflect.Int16, reflect.Uint8, reflect.Uint16:
		return "SMALLINT"
	case reflect.Int32, reflect.Uint32:
		return "INT"
	case reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint64:
		return "BIGINT"
	case reflect.Float32:
		return "FLOAT"
	case reflect.Float64:
		return "DOUBLE"
	case reflect.String:
		return "VARCHAR(255)"
	default:
		return "JSON"
	}
}

func (d MySQLDialect) UpsertClause(_, updateCols []string) string {
	if len(updateCols) == 0 {
		return ""
	}
	sets := make([]string, len(updateCols))
	for i, c := range updateCols {
		q := d.QuoteIdent(c)
		sets[i] = fmt.Sprintf("%s = VALUES(%s)", q, q)
	}
	return "ON DUPLICATE KEY UPDATE " + strings.Join(sets, ", ")
}

// rebindPlaceholders converts '?' placeholders in user-provided SQL snippets
// into dialect-specific placeholders (e.g. $1, $2 for PostgreSQL) starting at offset+1.
// Properly skips single-quoted SQL string literals.
func rebindPlaceholders(d Dialect, expr string, offset int) (string, int) {
	if d.Placeholder(1) == "?" {
		count := 0
		inQuote := false
		for i := 0; i < len(expr); i++ {
			if expr[i] == '\'' {
				if inQuote && i+1 < len(expr) && expr[i+1] == '\'' {
					i++
					continue
				}
				inQuote = !inQuote
			} else if expr[i] == '?' && !inQuote {
				count++
			}
		}
		return expr, offset + count
	}

	var b strings.Builder
	b.Grow(len(expr) + 8)
	n := offset
	inQuote := false
	for i := 0; i < len(expr); i++ {
		ch := expr[i]
		if ch == '\'' {
			b.WriteByte(ch)
			if inQuote && i+1 < len(expr) && expr[i+1] == '\'' {
				i++
				b.WriteByte(expr[i])
				continue
			}
			inQuote = !inQuote
			continue
		}
		if ch == '?' && !inQuote {
			n++
			b.WriteString(d.Placeholder(n))
			continue
		}
		b.WriteByte(ch)
	}
	return b.String(), n
}
