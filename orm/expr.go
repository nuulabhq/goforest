package orm

import (
	"fmt"
	"strings"
)

// Expr is a composable, dialect-aware SQL boolean predicate (Drizzle ORM style).
// Expressions compose safely with And, Or, Not and compile with proper identifier
// quoting and dialect placeholders ($1 vs ?).
type Expr interface {
	toSQL(d Dialect, argOffset int) (sql string, args []any, nextOffset int)
}

// OrderExpr represents a typed ORDER BY clause produced by Col[T].Asc() / Desc()
// or VectorCol.OrderByCosine / OrderByL2 / OrderByInnerProduct.
type OrderExpr struct {
	Table    string
	Column   string
	Dir      SortDir
	VectorOp string // optional pgvector distance operator: "<=>", "<->", "<#>"
	Args     []any  // bound arguments for parameterized ORDER BY expressions
}

// Col is a compile-time type-safe column handle for entity queries (Drizzle style).
//
// Example:
//
//	var Email = orm.Column[string]("email")
//	var Age   = orm.Column[int]("age")
//	repo.Query().Filter(orm.And(Email.ILike("%@forest.dev"), Age.Gte(18)))
type Col[T any] struct {
	table string
	name  string
}

// Column creates a typed column handle for use in type-safe Filter and OrderByExpr clauses.
func Column[T any](name string) Col[T] {
	return Col[T]{name: name}
}

// TableColumn creates a table-qualified typed column handle (useful in JOINs).
func TableColumn[T any](table, name string) Col[T] {
	return Col[T]{table: table, name: name}
}

// Name returns the raw column name.
func (c Col[T]) Name() string { return c.name }

func (c Col[T]) quoted(d Dialect) string {
	if c.table != "" {
		return d.QuoteIdent(c.table) + "." + d.QuoteIdent(c.name)
	}
	return d.QuoteIdent(c.name)
}

// Asc returns an ascending OrderExpr for this column.
func (c Col[T]) Asc() OrderExpr { return OrderExpr{Table: c.table, Column: c.name, Dir: Asc} }

// Desc returns a descending OrderExpr for this column.
func (c Col[T]) Desc() OrderExpr { return OrderExpr{Table: c.table, Column: c.name, Dir: Desc} }

// Eq matches `col = val`.
func (c Col[T]) Eq(val T) Expr { return binExpr{col: c.table, name: c.name, op: "=", val: val} }

// Neq matches `col <> val`.
func (c Col[T]) Neq(val T) Expr { return binExpr{col: c.table, name: c.name, op: "<>", val: val} }

// Gt matches `col > val`.
func (c Col[T]) Gt(val T) Expr { return binExpr{col: c.table, name: c.name, op: ">", val: val} }

// Gte matches `col >= val`.
func (c Col[T]) Gte(val T) Expr { return binExpr{col: c.table, name: c.name, op: ">=", val: val} }

// Lt matches `col < val`.
func (c Col[T]) Lt(val T) Expr { return binExpr{col: c.table, name: c.name, op: "<", val: val} }

// Lte matches `col <= val`.
func (c Col[T]) Lte(val T) Expr { return binExpr{col: c.table, name: c.name, op: "<=", val: val} }

// Like matches `col LIKE pattern`.
func (c Col[T]) Like(pattern string) Expr {
	return binExpr{col: c.table, name: c.name, op: "LIKE", val: pattern}
}

// ILike performs a case-insensitive LIKE (native ILIKE on Postgres, LOWER() LIKE LOWER() elsewhere).
func (c Col[T]) ILike(pattern string) Expr {
	return ilikeExpr{table: c.table, name: c.name, pattern: pattern}
}

// Between matches `col BETWEEN low AND high`.
func (c Col[T]) Between(low, high T) Expr {
	return betweenExpr{table: c.table, name: c.name, low: low, high: high}
}

// In matches `col IN (vals...)`. Empty vals evaluates safely to `1 = 0`.
func (c Col[T]) In(vals ...T) Expr {
	anyVals := make([]any, len(vals))
	for i, v := range vals {
		anyVals[i] = v
	}
	return inExpr{table: c.table, name: c.name, vals: anyVals}
}

// NotIn matches `col NOT IN (vals...)`. Empty vals evaluates safely to `1 = 1`.
func (c Col[T]) NotIn(vals ...T) Expr {
	anyVals := make([]any, len(vals))
	for i, v := range vals {
		anyVals[i] = v
	}
	return inExpr{table: c.table, name: c.name, vals: anyVals, negate: true}
}

// IsNull matches `col IS NULL`.
func (c Col[T]) IsNull() Expr { return nullExpr{table: c.table, name: c.name} }

// IsNotNull matches `col IS NOT NULL`.
func (c Col[T]) IsNotNull() Expr { return nullExpr{table: c.table, name: c.name, notNull: true} }

// And combines multiple expressions with SQL AND. Nil expressions are skipped.
func And(exprs ...Expr) Expr { return compoundExpr{op: "AND", exprs: compactExprs(exprs)} }

// Or combines multiple expressions with SQL OR. Nil expressions are skipped.
func Or(exprs ...Expr) Expr { return compoundExpr{op: "OR", exprs: compactExprs(exprs)} }

// Not negates an expression with SQL NOT (...).
func Not(expr Expr) Expr {
	if expr == nil {
		return nil
	}
	return notExpr{inner: expr}
}

// RawExpr wraps a raw SQL condition using '?' placeholders.
func RawExpr(sql string, args ...any) Expr {
	return rawExpr{sql: sql, args: args}
}

func compactExprs(in []Expr) []Expr {
	out := make([]Expr, 0, len(in))
	for _, e := range in {
		if e != nil {
			out = append(out, e)
		}
	}
	return out
}

func quoteColRef(d Dialect, table, col string) string {
	if table != "" {
		return d.QuoteIdent(table) + "." + d.QuoteIdent(col)
	}
	return d.QuoteIdent(col)
}

type binExpr struct {
	col  string
	name string
	op   string
	val  any
}

func (e binExpr) toSQL(d Dialect, offset int) (string, []any, int) {
	n := offset + 1
	return fmt.Sprintf("%s %s %s", quoteColRef(d, e.col, e.name), e.op, d.Placeholder(n)), []any{e.val}, n
}

type ilikeExpr struct {
	table   string
	name    string
	pattern string
}

func (e ilikeExpr) toSQL(d Dialect, offset int) (string, []any, int) {
	n := offset + 1
	ref := quoteColRef(d, e.table, e.name)
	if d.Name() == "postgres" {
		return fmt.Sprintf("%s ILIKE %s", ref, d.Placeholder(n)), []any{e.pattern}, n
	}
	return fmt.Sprintf("LOWER(%s) LIKE LOWER(%s)", ref, d.Placeholder(n)), []any{e.pattern}, n
}

type betweenExpr struct {
	table string
	name  string
	low   any
	high  any
}

func (e betweenExpr) toSQL(d Dialect, offset int) (string, []any, int) {
	n1, n2 := offset+1, offset+2
	return fmt.Sprintf("%s BETWEEN %s AND %s", quoteColRef(d, e.table, e.name), d.Placeholder(n1), d.Placeholder(n2)),
		[]any{e.low, e.high}, n2
}

type inExpr struct {
	table  string
	name   string
	vals   []any
	negate bool
}

func (e inExpr) toSQL(d Dialect, offset int) (string, []any, int) {
	if len(e.vals) == 0 {
		if e.negate {
			return "1 = 1", nil, offset
		}
		return "1 = 0", nil, offset
	}
	phs := make([]string, len(e.vals))
	n := offset
	for i := range e.vals {
		n++
		phs[i] = d.Placeholder(n)
	}
	kw := "IN"
	if e.negate {
		kw = "NOT IN"
	}
	return fmt.Sprintf("%s %s (%s)", quoteColRef(d, e.table, e.name), kw, strings.Join(phs, ", ")), e.vals, n
}

type nullExpr struct {
	table   string
	name    string
	notNull bool
}

func (e nullExpr) toSQL(d Dialect, offset int) (string, []any, int) {
	if e.notNull {
		return quoteColRef(d, e.table, e.name) + " IS NOT NULL", nil, offset
	}
	return quoteColRef(d, e.table, e.name) + " IS NULL", nil, offset
}

type compoundExpr struct {
	op    string
	exprs []Expr
}

func (e compoundExpr) toSQL(d Dialect, offset int) (string, []any, int) {
	if len(e.exprs) == 0 {
		return "1 = 1", nil, offset
	}
	parts := make([]string, 0, len(e.exprs))
	var args []any
	n := offset
	for _, sub := range e.exprs {
		s, a, next := sub.toSQL(d, n)
		parts = append(parts, "("+s+")")
		args = append(args, a...)
		n = next
	}
	return strings.Join(parts, " "+e.op+" "), args, n
}

type notExpr struct {
	inner Expr
}

func (e notExpr) toSQL(d Dialect, offset int) (string, []any, int) {
	s, a, n := e.inner.toSQL(d, offset)
	return "NOT (" + s + ")", a, n
}

type rawExpr struct {
	sql  string
	args []any
}

func (e rawExpr) toSQL(d Dialect, offset int) (string, []any, int) {
	s, n := rebindPlaceholders(d, e.sql, offset)
	return s, e.args, n
}
