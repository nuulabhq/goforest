package orm

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/cache"
)

// SortDir specifies ORDER BY direction.
type SortDir string

const (
	Asc  SortDir = "ASC"
	Desc SortDir = "DESC"
)

type whereClause struct {
	conj string // "AND" or "OR"
	expr string
	args []any
	ast  Expr
}

type orderClause struct {
	table    string
	col      string
	dir      SortDir
	vectorOp string
	args     []any
}

// Page is a Laravel/NestJS-style offset-paginated query result.
type Page[T any] struct {
	Items      []T   `json:"items"`
	Total      int64 `json:"total"`
	Page       int   `json:"page"`
	PerPage    int   `json:"per_page"`
	TotalPages int   `json:"total_pages"`
	HasNext    bool  `json:"has_next"`
	HasPrev    bool  `json:"has_prev"`
}

// CursorPage is a Prisma/Relay-style cursor-paginated query result for large tables.
type CursorPage[T any] struct {
	Items      []T  `json:"items"`
	NextCursor any  `json:"next_cursor,omitempty"`
	HasMore    bool `json:"has_more"`
}

// PreloadSpec configures scoped eager loading for a relation (fixing Prisma's
// implicit SELECT * relation bloat).
type PreloadSpec struct {
	Path       string
	SelectCols []string
	OmitCols   map[string]bool
	Filters    []Expr
	Orders     []orderClause
	Limit      int
}

// PreloadOption customizes PreloadWith.
type PreloadOption func(*PreloadSpec)

// PreloadSelect restricts the columns fetched on a preloaded relation (the FK
// join column is automatically retained so parent matching always succeeds).
func PreloadSelect(cols ...string) PreloadOption {
	return func(p *PreloadSpec) { p.SelectCols = append(p.SelectCols, cols...) }
}

// PreloadOmit excludes specific columns from a preloaded relation.
func PreloadOmit(cols ...string) PreloadOption {
	return func(p *PreloadSpec) {
		if p.OmitCols == nil {
			p.OmitCols = make(map[string]bool, len(cols))
		}
		for _, c := range cols {
			p.OmitCols[strings.ToLower(c)] = true
		}
	}
}

// PreloadFilter adds a Drizzle-style Expr predicate to a preloaded relation query.
func PreloadFilter(exprs ...Expr) PreloadOption {
	return func(p *PreloadSpec) {
		for _, e := range exprs {
			if e != nil {
				p.Filters = append(p.Filters, e)
			}
		}
	}
}

// PreloadOrderBy sorts preloaded relation records.
func PreloadOrderBy(col string, dir SortDir) PreloadOption {
	return func(p *PreloadSpec) { p.Orders = append(p.Orders, orderClause{col: col, dir: dir}) }
}

// PreloadLimit caps the total rows loaded for the relation batch query.
func PreloadLimit(n int) PreloadOption {
	return func(p *PreloadSpec) { p.Limit = n }
}

// QueryBuilder builds and executes type-safe SQL queries for entity type T.
type QueryBuilder[T any] struct {
	engine      *Engine
	schema      *ModelSchema
	schemaErr   error
	selectCols  []string
	omitCols    map[string]bool
	joins       []string
	wheres      []whereClause
	seek        Expr // applied to the whole filter, including any OR branches
	groupBy     []string
	havingExpr  string
	havingArgs  []any
	orders      []orderClause
	limit       int
	offset      int
	hasLimit    bool
	hasOffset   bool
	forUpdate   bool
	fromRaw     string
	asOfVersion string
	asOfTime    time.Time
	withTrashed bool
	onlyTrashed bool
	debug       bool
	cacheTTL    time.Duration
	cacheKey    string
	cacheStore  cache.Store
	preloads    []PreloadSpec
}

// Query starts a fluent type-safe query for entity type T.
func Query[T any](engine *Engine) *QueryBuilder[T] {
	s, err := SchemaFor[T]()
	return &QueryBuilder[T]{
		engine:    engine,
		schema:    s,
		schemaErr: err,
	}
}

// Select specifies the columns to project (defaults to all model columns).
func (q *QueryBuilder[T]) Select(cols ...string) *QueryBuilder[T] {
	q.selectCols = append(q.selectCols, cols...)
	return q
}

// Omit excludes specific columns from SELECT projection (Prisma omit style,
// e.g. Omit("password_hash")).
func (q *QueryBuilder[T]) Omit(cols ...string) *QueryBuilder[T] {
	if q.omitCols == nil {
		q.omitCols = make(map[string]bool, len(cols))
	}
	for _, c := range cols {
		q.omitCols[strings.ToLower(c)] = true
	}
	return q
}

// Filter appends one or more Drizzle-style type-safe Expr predicates joined with AND.
func (q *QueryBuilder[T]) Filter(exprs ...Expr) *QueryBuilder[T] {
	for _, e := range exprs {
		if e != nil {
			q.wheres = append(q.wheres, whereClause{conj: "AND", ast: e})
		}
	}
	return q
}

// OrFilter appends a Drizzle-style type-safe Expr predicate joined with OR.
func (q *QueryBuilder[T]) OrFilter(expr Expr) *QueryBuilder[T] {
	if expr != nil {
		q.wheres = append(q.wheres, whereClause{conj: "OR", ast: expr})
	}
	return q
}

// OrderByExpr appends typed OrderExpr clauses produced by Col[T].Asc() / Desc()
// or VectorCol.OrderByCosine() / OrderByL2() / OrderByInnerProduct().
func (q *QueryBuilder[T]) OrderByExpr(orders ...OrderExpr) *QueryBuilder[T] {
	for _, o := range orders {
		q.orders = append(q.orders, orderClause{
			table:    o.Table,
			col:      o.Column,
			dir:      o.Dir,
			vectorOp: o.VectorOp,
			args:     o.Args,
		})
	}
	return q
}

// Where appends an AND condition (use '?' placeholders; automatically rebound to dialect).
func (q *QueryBuilder[T]) Where(expr string, args ...any) *QueryBuilder[T] {
	q.wheres = append(q.wheres, whereClause{conj: "AND", expr: expr, args: args})
	return q
}

// OrWhere appends an OR condition.
func (q *QueryBuilder[T]) OrWhere(expr string, args ...any) *QueryBuilder[T] {
	q.wheres = append(q.wheres, whereClause{conj: "OR", expr: expr, args: args})
	return q
}

// WhereEq appends an equality condition with safe column quoting.
func (q *QueryBuilder[T]) WhereEq(col string, val any) *QueryBuilder[T] {
	return q.Where(q.engine.dialect.QuoteIdent(col)+" = ?", val)
}

// WhereLike appends a LIKE condition.
func (q *QueryBuilder[T]) WhereLike(col, pattern string) *QueryBuilder[T] {
	return q.Where(q.engine.dialect.QuoteIdent(col)+" LIKE ?", pattern)
}

// WhereIn appends a `col IN (?, ?, ...)` condition.
func (q *QueryBuilder[T]) WhereIn(col string, values ...any) *QueryBuilder[T] {
	if len(values) == 0 {
		return q.Where("1 = 0")
	}
	placeholders := make([]string, len(values))
	for i := range values {
		placeholders[i] = "?"
	}
	return q.Where(fmt.Sprintf("%s IN (%s)", q.engine.dialect.QuoteIdent(col), strings.Join(placeholders, ", ")), values...)
}

// WhereNotIn appends a `col NOT IN (?, ?, ...)` condition.
func (q *QueryBuilder[T]) WhereNotIn(col string, values ...any) *QueryBuilder[T] {
	if len(values) == 0 {
		return q
	}
	placeholders := make([]string, len(values))
	for i := range values {
		placeholders[i] = "?"
	}
	return q.Where(fmt.Sprintf("%s NOT IN (%s)", q.engine.dialect.QuoteIdent(col), strings.Join(placeholders, ", ")), values...)
}

// WhereNull appends an `IS NULL` condition.
func (q *QueryBuilder[T]) WhereNull(col string) *QueryBuilder[T] {
	return q.Where(q.engine.dialect.QuoteIdent(col) + " IS NULL")
}

// WhereNotNull appends an `IS NOT NULL` condition.
func (q *QueryBuilder[T]) WhereNotNull(col string) *QueryBuilder[T] {
	return q.Where(q.engine.dialect.QuoteIdent(col) + " IS NOT NULL")
}

// Join adds an INNER JOIN clause.
func (q *QueryBuilder[T]) Join(table, on string) *QueryBuilder[T] {
	q.joins = append(q.joins, fmt.Sprintf("INNER JOIN %s ON %s", q.engine.dialect.QuoteIdent(table), on))
	return q
}

// LeftJoin adds a LEFT JOIN clause.
func (q *QueryBuilder[T]) LeftJoin(table, on string) *QueryBuilder[T] {
	q.joins = append(q.joins, fmt.Sprintf("LEFT JOIN %s ON %s", q.engine.dialect.QuoteIdent(table), on))
	return q
}

// OrderBy appends an ORDER BY column and direction.
func (q *QueryBuilder[T]) OrderBy(col string, dir SortDir) *QueryBuilder[T] {
	if dir != Asc && dir != Desc {
		dir = Asc
	}
	q.orders = append(q.orders, orderClause{col: col, dir: dir})
	return q
}

// GroupBy appends GROUP BY columns.
func (q *QueryBuilder[T]) GroupBy(cols ...string) *QueryBuilder[T] {
	q.groupBy = append(q.groupBy, cols...)
	return q
}

// Having sets a HAVING clause.
func (q *QueryBuilder[T]) Having(expr string, args ...any) *QueryBuilder[T] {
	q.havingExpr = expr
	q.havingArgs = args
	return q
}

// Limit sets the maximum number of rows returned.
func (q *QueryBuilder[T]) Limit(n int) *QueryBuilder[T] {
	q.limit = n
	q.hasLimit = true
	return q
}

// Offset sets the row offset.
func (q *QueryBuilder[T]) Offset(n int) *QueryBuilder[T] {
	q.offset = n
	q.hasOffset = true
	return q
}

// ForUpdate adds a row-level FOR UPDATE lock (for use inside transactions).
func (q *QueryBuilder[T]) ForUpdate() *QueryBuilder[T] {
	q.forUpdate = true
	return q
}

// WithTrashed includes soft-deleted rows in query results.
func (q *QueryBuilder[T]) WithTrashed() *QueryBuilder[T] {
	q.withTrashed = true
	q.onlyTrashed = false
	return q
}

// OnlyTrashed restricts query results to soft-deleted rows only.
func (q *QueryBuilder[T]) OnlyTrashed() *QueryBuilder[T] {
	q.onlyTrashed = true
	q.withTrashed = false
	return q
}

// Preload eager-loads named struct relations (HasMany, HasOne, BelongsTo) in
// a single batched `WHERE fk IN (...)` query per relation (zero N+1 queries).
func (q *QueryBuilder[T]) Preload(relations ...string) *QueryBuilder[T] {
	for _, r := range relations {
		q.preloads = append(q.preloads, PreloadSpec{Path: r})
	}
	return q
}

// PreloadWith eager-loads a relation with explicit column selection, omission,
// filtering, ordering, or limits (eliminates Prisma's implicit SELECT * bloat).
func (q *QueryBuilder[T]) PreloadWith(relation string, opts ...PreloadOption) *QueryBuilder[T] {
	spec := PreloadSpec{Path: relation}
	for _, o := range opts {
		if o != nil {
			o(&spec)
		}
	}
	q.preloads = append(q.preloads, spec)
	return q
}

// Debug logs the exact generated SQL and arguments for this single query
// without enabling global verbose logging.
func (q *QueryBuilder[T]) Debug() *QueryBuilder[T] {
	q.debug = true
	return q
}

// Cache caches the results of All and First for ttl. Transaction-bound
// and ForUpdate reads bypass both cache lookup and publication.
func (q *QueryBuilder[T]) Cache(ttl time.Duration, customKey ...string) *QueryBuilder[T] {
	q.cacheTTL = ttl
	if len(customKey) > 0 {
		q.cacheKey = customKey[0]
	}
	return q
}

// WithCacheStore sets a specific cache.Store for this query.
func (q *QueryBuilder[T]) WithCacheStore(store cache.Store) *QueryBuilder[T] {
	q.cacheStore = store
	return q
}

func (q *QueryBuilder[T]) activeCacheStore(ctx context.Context) cache.Store {
	if q.cacheTTL <= 0 || q.forUpdate || inTransaction(ctx) {
		return nil
	}
	if q.cacheStore != nil {
		return q.cacheStore
	}
	return q.engine.cacheStore
}

// Explain executes `EXPLAIN` (or `EXPLAIN ANALYZE` when analyze is true) on the
// generated SQL query and returns the database query plan lines.
func (q *QueryBuilder[T]) Explain(ctx context.Context, analyze ...bool) ([]string, error) {
	if q.schemaErr != nil {
		return nil, q.schemaErr
	}
	sqlStr, args := q.buildSelectSQL(false)
	prefix := "EXPLAIN "
	if len(analyze) > 0 && analyze[0] {
		if q.engine.dialect.Name() == "sqlite" {
			prefix = "EXPLAIN QUERY PLAN "
		} else {
			prefix = "EXPLAIN ANALYZE "
		}
	} else if q.engine.dialect.Name() == "sqlite" {
		prefix = "EXPLAIN QUERY PLAN "
	}
	rows, err := q.engine.queryRows(ctx, !q.forUpdate, q.schema.Table, "explain", prefix+sqlStr, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var plan []string
	cols, _ := rows.Columns()
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		parts := make([]string, len(vals))
		for i, v := range vals {
			parts[i] = fmt.Sprint(v)
		}
		plan = append(plan, strings.Join(parts, " | "))
	}
	return plan, rows.Err()
}

// ToSQL renders the SELECT query and ordered bound arguments for inspection/debugging.
func (q *QueryBuilder[T]) ToSQL() (string, []any) {
	return q.buildSelectSQL(false)
}

func (q *QueryBuilder[T]) buildSelectSQL(countOnly bool) (string, []any) {
	if countOnly && (len(q.groupBy) > 0 || q.havingExpr != "") {
		// Preserve projected aliases referenced by HAVING. Without a projection,
		// selecting every model column would violate strict GROUP BY rules.
		grouped := *q
		if len(grouped.selectCols) == 0 {
			grouped.selectCols = []string{"COUNT(*) AS group_size"}
		}
		grouped.orders = nil
		grouped.hasLimit, grouped.hasOffset, grouped.forUpdate = false, false, false
		sql, args := grouped.buildSelectSQL(false)
		return "SELECT COUNT(*) FROM (" + sql + ") forest_groups", args
	}
	d := q.engine.dialect
	var b strings.Builder
	var args []any
	argIdx := 0

	b.WriteString("SELECT ")
	if countOnly {
		b.WriteString("COUNT(*)")
	} else if len(q.selectCols) > 0 {
		quoted := make([]string, len(q.selectCols))
		for i, c := range q.selectCols {
			if strings.ContainsAny(c, " (.*") {
				quoted[i] = c
			} else {
				quoted[i] = d.QuoteIdent(c)
			}
		}
		b.WriteString(strings.Join(quoted, ", "))
	} else {
		cols := make([]string, 0, len(q.schema.Columns))
		for _, c := range q.schema.Columns {
			if q.omitCols != nil && q.omitCols[strings.ToLower(c.Column)] {
				continue
			}
			cols = append(cols, d.QuoteIdent(q.schema.Table)+"."+d.QuoteIdent(c.Column))
		}
		b.WriteString(strings.Join(cols, ", "))
	}

	b.WriteString(" FROM ")
	if q.fromRaw != "" {
		b.WriteString(q.fromRaw)
	} else {
		b.WriteString(d.QuoteIdent(q.schema.Table))
	}
	if tt, ok := d.(TimeTravelDialect); ok {
		if q.asOfVersion != "" {
			if clause := tt.TimeTravelVersionClause(q.asOfVersion); clause != "" {
				b.WriteByte(' ')
				b.WriteString(clause)
			}
		} else if !q.asOfTime.IsZero() {
			if clause := tt.TimeTravelTimestampClause(q.asOfTime); clause != "" {
				b.WriteByte(' ')
				b.WriteString(clause)
			}
		}
	}

	for _, j := range q.joins {
		b.WriteByte(' ')
		b.WriteString(j)
	}

	whereSQL, whereArgs, nextIdx := q.buildWhereClause(argIdx)
	if whereSQL != "" {
		b.WriteString(" WHERE ")
		b.WriteString(whereSQL)
		args = append(args, whereArgs...)
		argIdx = nextIdx
	}

	if !countOnly {
		if len(q.groupBy) > 0 {
			quoted := make([]string, len(q.groupBy))
			for i, c := range q.groupBy {
				quoted[i] = d.QuoteIdent(c)
			}
			b.WriteString(" GROUP BY ")
			b.WriteString(strings.Join(quoted, ", "))
		}
		if q.havingExpr != "" {
			rebound, next := rebindPlaceholders(d, q.havingExpr, argIdx)
			b.WriteString(" HAVING ")
			b.WriteString(rebound)
			args = append(args, q.havingArgs...)
			argIdx = next
		}
		if len(q.orders) > 0 {
			parts := make([]string, len(q.orders))
			for i, o := range q.orders {
				if o.vectorOp != "" && len(o.args) == 1 {
					argIdx++
					parts[i] = fmt.Sprintf("(%s %s %s) %s",
						quoteColRef(d, o.table, o.col), o.vectorOp, d.Placeholder(argIdx), string(o.dir))
					args = append(args, o.args[0])
				} else {
					parts[i] = quoteColRef(d, o.table, o.col) + " " + string(o.dir)
				}
			}
			b.WriteString(" ORDER BY ")
			b.WriteString(strings.Join(parts, ", "))
		}
		if q.hasLimit || q.hasOffset {
			if pd, ok := d.(PaginationDialect); ok {
				clause, pArgs, next := pd.RenderPagination(q.limit, q.offset, q.hasLimit, q.hasOffset, argIdx)
				b.WriteString(clause)
				args = append(args, pArgs...)
				argIdx = next
			} else {
				if q.hasLimit {
					argIdx++
					b.WriteString(" LIMIT ")
					b.WriteString(d.Placeholder(argIdx))
					args = append(args, q.limit)
				}
				if q.hasOffset {
					argIdx++
					b.WriteString(" OFFSET ")
					b.WriteString(d.Placeholder(argIdx))
					args = append(args, q.offset)
				}
			}
		}
		if q.forUpdate {
			b.WriteString(" FOR UPDATE")
		}
	}

	return b.String(), args
}

func (q *QueryBuilder[T]) buildWhereClause(startIdx int) (string, []any, int) {
	d := q.engine.dialect
	var parts []string
	var args []any
	idx := startIdx

	// Automatic soft-delete filtering
	if q.schema != nil && q.schema.DeletedAt != nil {
		colRef := d.QuoteIdent(q.schema.Table) + "." + d.QuoteIdent(q.schema.DeletedAt.Column)
		if q.onlyTrashed {
			parts = append(parts, colRef+" IS NOT NULL")
		} else if !q.withTrashed {
			parts = append(parts, colRef+" IS NULL")
		}
	}

	for i, w := range q.wheres {
		var rendered string
		var wArgs []any
		var next int
		if w.ast != nil {
			rendered, wArgs, next = w.ast.toSQL(d, idx)
		} else {
			rendered, next = rebindPlaceholders(d, w.expr, idx)
			wArgs = w.args
		}
		idx = next
		args = append(args, wArgs...)
		if len(parts) == 0 && i == 0 {
			parts = append(parts, "("+rendered+")")
		} else {
			parts = append(parts, w.conj+" ("+rendered+")")
		}
	}

	filter := strings.Join(parts, " ")
	if q.seek != nil {
		sql, bound, next := q.seek.toSQL(d, idx)
		if filter != "" {
			sql = "(" + filter + ") AND (" + sql + ")"
		}
		return sql, append(args, bound...), next
	}
	return filter, args, idx
}

// All executes the query and returns all matching entities (with Cache, Preload relations & AfterFind hooks).
func (q *QueryBuilder[T]) All(ctx context.Context) ([]T, error) {
	if q.schemaErr != nil {
		return nil, q.schemaErr
	}
	query, args := q.buildSelectSQL(false)
	store := q.activeCacheStore(ctx)
	var cKey string
	if store != nil {
		cKey = ormCacheKey(q.schema.Table, query, args, q.cacheKey)
		if raw, ok, err := store.Get(ctx, cKey); err == nil && ok {
			var cached []T
			if json.Unmarshal(raw, &cached) == nil {
				return cached, nil
			}
		}
	}

	if q.debug && q.engine.logger != nil {
		q.engine.logger.Info("orm debug sql", "table", q.schema.Table, "sql", query, "args", args)
	}
	rows, err := q.engine.queryRows(ctx, !q.forUpdate, q.schema.Table, "select", query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	sliceVal, err := scanRowsInto(rows, q.schema)
	if err != nil {
		return nil, err
	}
	if err := runAfterFindSlice(ctx, sliceVal); err != nil {
		return nil, err
	}

	if len(q.preloads) > 0 && sliceVal.Len() > 0 {
		for _, spec := range q.preloads {
			if err := q.engine.preloadRelation(ctx, q.schema, sliceVal, spec); err != nil {
				return nil, err
			}
		}
	}

	out, ok := sliceVal.Interface().([]T)
	if !ok {
		return nil, fmt.Errorf("orm: internal type mismatch scanning %s", q.schema.Table)
	}
	if store != nil {
		if raw, mErr := json.Marshal(out); mErr == nil {
			_ = store.Set(ctx, cKey, raw, q.cacheTTL)
		}
	}
	return out, nil
}

// First returns the first matching record, or ErrNotFound if none exist.
func (q *QueryBuilder[T]) First(ctx context.Context) (*T, error) {
	clone := *q
	clone.limit = 1
	clone.hasLimit = true
	items, err := clone.All(ctx)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, ErrNotFound
	}
	return &items[0], nil
}

// FirstOrNil returns the first matching record, or (nil, nil) if none exist.
func (q *QueryBuilder[T]) FirstOrNil(ctx context.Context) (*T, error) {
	item, err := q.First(ctx)
	if err == ErrNotFound {
		return nil, nil
	}
	return item, err
}

// Count returns the number of matching rows or groups after HAVING, ignoring paging.
func (q *QueryBuilder[T]) Count(ctx context.Context) (int64, error) {
	if q.schemaErr != nil {
		return 0, q.schemaErr
	}
	query, args := q.buildSelectSQL(true)
	var total int64
	if err := q.engine.queryRowSQL(ctx, q.schema.Table, "count", query, args...).Scan(&total); err != nil {
		return 0, err
	}
	return total, nil
}

// Exists reports whether at least one matching row exists.
func (q *QueryBuilder[T]) Exists(ctx context.Context) (bool, error) {
	n, err := q.Count(ctx)
	return n > 0, err
}

// Paginate returns a paginated slice along with total counts and page metadata.
func (q *QueryBuilder[T]) Paginate(ctx context.Context, page, perPage int) (*Page[T], error) {
	page, perPage, offset, err := pageWindow(page, perPage)
	if err != nil {
		return nil, err
	}
	total, err := q.Count(ctx)
	if err != nil {
		return nil, err
	}
	clone := *q
	clone.Limit(perPage).Offset(offset)
	items, err := clone.pageItems(ctx)
	if err != nil {
		return nil, err
	}
	totalPages := 0
	if total > 0 {
		totalPages = int(1 + (total-1)/int64(perPage))
	}
	return &Page[T]{
		Items:      items,
		Total:      total,
		Page:       page,
		PerPage:    perPage,
		TotalPages: totalPages,
		HasNext:    page < totalPages,
		HasPrev:    page > 1,
	}, nil
}

// CursorPaginate follows a unique column in its ORDER BY direction (ascending
// by default). Pass nil for the first page. For tied keys use KeysetPaginate.
func (q *QueryBuilder[T]) CursorPaginate(ctx context.Context, cursorCol string, afterCursor any, limit int) (*CursorPage[T], error) {
	if q.schemaErr != nil {
		return nil, q.schemaErr
	}
	if cursorCol == "" {
		if q.schema.PK == nil {
			return nil, fmt.Errorf("orm: CursorPaginate requires cursorCol or a primary key")
		}
		cursorCol = q.schema.PK.Column
	}
	clone := *q
	if len(clone.orders) == 0 {
		clone.OrderBy(cursorCol, Asc)
	}
	order := clone.orders[0]
	if order.col != cursorCol {
		return nil, fmt.Errorf("orm: order by cursor column %q first or use KeysetPaginate", cursorCol)
	}
	colSchema, err := clone.cursorColumn(order)
	if err != nil {
		return nil, err
	}
	if afterCursor != nil {
		clone.seek = seekAfter(clone.orders[:1], []any{afterCursor})
	}
	items, hasMore, err := clone.lookAhead(ctx, limit)
	if err != nil {
		return nil, err
	}
	var nextCursor any
	if hasMore && len(items) > 0 {
		lastVal := reflect.ValueOf(items[len(items)-1])
		nextCursor = fieldValue(lastVal, colSchema.FieldIndex).Interface()
	}
	return &CursorPage[T]{
		Items:      items,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

// Update performs a bulk UPDATE on all rows matching the query's WHERE clauses.
func (q *QueryBuilder[T]) Update(ctx context.Context, values map[string]any) (int64, error) {
	if q.schemaErr != nil {
		return 0, q.schemaErr
	}
	if len(values) == 0 {
		return 0, nil
	}
	d := q.engine.dialect
	var sets []string
	var args []any
	idx := 0

	// Stamp UpdatedAt automatically if present and not explicitly provided.
	if q.schema.UpdatedAt != nil {
		if _, ok := values[q.schema.UpdatedAt.Column]; !ok {
			idx++
			sets = append(sets, fmt.Sprintf("%s = %s", d.QuoteIdent(q.schema.UpdatedAt.Column), d.Placeholder(idx)))
			args = append(args, time.Now().UTC())
		}
	}
	for col, val := range values {
		idx++
		sets = append(sets, fmt.Sprintf("%s = %s", d.QuoteIdent(col), d.Placeholder(idx)))
		args = append(args, val)
	}

	var b strings.Builder
	b.WriteString("UPDATE ")
	b.WriteString(d.QuoteIdent(q.schema.Table))
	b.WriteString(" SET ")
	b.WriteString(strings.Join(sets, ", "))

	whereSQL, whereArgs, _ := q.buildWhereClause(idx)
	if whereSQL != "" {
		b.WriteString(" WHERE ")
		b.WriteString(whereSQL)
		args = append(args, whereArgs...)
	}

	res, err := q.engine.execSQL(ctx, q.schema.Table, "update", b.String(), args...)
	return res.RowsAffected, err
}

// Delete removes matching rows (soft-deleting via DeletedAt if the model supports it).
func (q *QueryBuilder[T]) Delete(ctx context.Context) (int64, error) {
	if q.schemaErr != nil {
		return 0, q.schemaErr
	}
	if q.schema.DeletedAt != nil {
		return q.Update(ctx, map[string]any{q.schema.DeletedAt.Column: time.Now().UTC()})
	}
	return q.ForceDelete(ctx)
}

// ForceDelete permanently deletes matching rows regardless of soft-delete configuration.
func (q *QueryBuilder[T]) ForceDelete(ctx context.Context) (int64, error) {
	if q.schemaErr != nil {
		return 0, q.schemaErr
	}
	d := q.engine.dialect
	clone := *q
	clone.withTrashed = true
	var b strings.Builder
	b.WriteString("DELETE FROM ")
	b.WriteString(d.QuoteIdent(q.schema.Table))

	whereSQL, whereArgs, _ := clone.buildWhereClause(0)
	if whereSQL != "" {
		b.WriteString(" WHERE ")
		b.WriteString(whereSQL)
	}

	res, err := q.engine.execSQL(ctx, q.schema.Table, "delete", b.String(), whereArgs...)
	return res.RowsAffected, err
}

/* ───────────────────────── Eager Relation Preloading ───────────────────────── */

func (e *Engine) preloadRelation(ctx context.Context, parentSchema *ModelSchema, parents reflect.Value, spec PreloadSpec) error {
	relName, nestedPath, hasNested := strings.Cut(spec.Path, ".")
	rel, ok := parentSchema.Relations[relName]
	if !ok {
		return fmt.Errorf("orm: unknown relation %q on %s", relName, parentSchema.GoType.Name())
	}
	targetSchema, err := schemaForType(rel.TargetType)
	if err != nil {
		return err
	}

	// Many-to-Many relation preloading via single batched INNER JOIN on joinTable
	if rel.Kind == RelationManyToMany {
		return e.preloadManyToMany(ctx, parentSchema, targetSchema, rel, parents, nestedPath, hasNested)
	}

	// Determine join columns: parentKeyCol -> targetKeyCol
	var parentKeyCol, targetKeyCol *ColumnSchema
	switch rel.Kind {
	case RelationHasMany, RelationHasOne:
		parentKeyCol = parentSchema.ByColumn[rel.References]
		targetKeyCol = targetSchema.ByColumn[rel.ForeignKey]
	case RelationBelongsTo:
		parentKeyCol = parentSchema.ByColumn[rel.ForeignKey]
		targetKeyCol = targetSchema.ByColumn[rel.References]
	}
	if parentKeyCol == nil {
		return fmt.Errorf("orm: preload %s.%s: missing parent column %q", parentSchema.Table, relName, rel.References)
	}
	if targetKeyCol == nil {
		return fmt.Errorf("orm: preload %s.%s: missing target column %q on %s", parentSchema.Table, relName, rel.ForeignKey, targetSchema.Table)
	}

	// Collect deduplicated non-zero parent keys
	var keys []any
	seen := make(map[string]bool)
	for i := 0; i < parents.Len(); i++ {
		kv := fieldValue(parents.Index(i), parentKeyCol.FieldIndex)
		if !kv.IsValid() || kv.IsZero() {
			continue
		}
		if kv.Kind() == reflect.Pointer {
			if kv.IsNil() {
				continue
			}
			kv = kv.Elem()
		}
		kStr := fmt.Sprint(kv.Interface())
		if !seen[kStr] {
			seen[kStr] = true
			keys = append(keys, kv.Interface())
		}
	}
	if len(keys) == 0 {
		return nil
	}

	// Build single batched query with optional Select/Omit/Filter/Order/Limit
	d := e.dialect
	var cols []string
	if len(spec.SelectCols) > 0 && !hasNested {
		hasJoinCol := false
		for _, c := range spec.SelectCols {
			if strings.EqualFold(c, targetKeyCol.Column) {
				hasJoinCol = true
			}
			cols = append(cols, d.QuoteIdent(c))
		}
		if !hasJoinCol {
			cols = append(cols, d.QuoteIdent(targetKeyCol.Column))
		}
	} else {
		for _, c := range targetSchema.Columns {
			if !hasNested && spec.OmitCols != nil && spec.OmitCols[strings.ToLower(c.Column)] && c.Column != targetKeyCol.Column {
				continue
			}
			cols = append(cols, d.QuoteIdent(c.Column))
		}
	}

	args := append([]any(nil), keys...)
	phs := make([]string, len(keys))
	for i := range keys {
		phs[i] = d.Placeholder(i + 1)
	}
	argIdx := len(args)

	var b strings.Builder
	b.WriteString("SELECT ")
	b.WriteString(strings.Join(cols, ", "))
	b.WriteString(" FROM ")
	b.WriteString(d.QuoteIdent(targetSchema.Table))
	b.WriteString(" WHERE ")
	b.WriteString(d.QuoteIdent(targetKeyCol.Column))
	b.WriteString(" IN (")
	b.WriteString(strings.Join(phs, ", "))
	b.WriteByte(')')
	if targetSchema.DeletedAt != nil {
		b.WriteString(" AND ")
		b.WriteString(d.QuoteIdent(targetSchema.DeletedAt.Column))
		b.WriteString(" IS NULL")
	}
	if !hasNested {
		for _, f := range spec.Filters {
			rendered, fArgs, next := f.toSQL(d, argIdx)
			b.WriteString(" AND (")
			b.WriteString(rendered)
			b.WriteByte(')')
			args = append(args, fArgs...)
			argIdx = next
		}
		if len(spec.Orders) > 0 {
			parts := make([]string, len(spec.Orders))
			for i, o := range spec.Orders {
				parts[i] = d.QuoteIdent(o.col) + " " + string(o.dir)
			}
			b.WriteString(" ORDER BY ")
			b.WriteString(strings.Join(parts, ", "))
		}
		if spec.Limit > 0 {
			argIdx++
			b.WriteString(" LIMIT ")
			b.WriteString(d.Placeholder(argIdx))
			args = append(args, spec.Limit)
		}
	}

	rows, err := e.querySQL(ctx, targetSchema.Table, "preload:"+relName, b.String(), args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	children, err := scanRowsInto(rows, targetSchema)
	if err != nil {
		return err
	}
	if err := runAfterFindSlice(ctx, children); err != nil {
		return err
	}

	// Recursively preload nested dot-paths (e.g. "Posts.Comments") before attaching to parents
	if hasNested && children.Len() > 0 {
		childSpec := spec
		childSpec.Path = nestedPath
		if err := e.preloadRelation(ctx, targetSchema, children, childSpec); err != nil {
			return err
		}
	}

	// Group children by targetKey
	grouped := make(map[string][]reflect.Value)
	for i := 0; i < children.Len(); i++ {
		child := children.Index(i)
		kv := fieldValue(child, targetKeyCol.FieldIndex)
		if kv.Kind() == reflect.Pointer && !kv.IsNil() {
			kv = kv.Elem()
		}
		kStr := fmt.Sprint(kv.Interface())
		grouped[kStr] = append(grouped[kStr], child)
	}

	// Attach children onto each parent
	for i := 0; i < parents.Len(); i++ {
		parent := parents.Index(i)
		kv := fieldValue(parent, parentKeyCol.FieldIndex)
		if kv.Kind() == reflect.Pointer {
			if kv.IsNil() {
				continue
			}
			kv = kv.Elem()
		}
		matched := grouped[fmt.Sprint(kv.Interface())]
		if len(matched) == 0 {
			continue
		}
		relField := fieldValue(parent, rel.FieldIndex)
		switch rel.Kind {
		case RelationHasMany:
			slice := reflect.MakeSlice(relField.Type(), 0, len(matched))
			for _, m := range matched {
				if rel.IsPointer {
					p := reflect.New(rel.TargetType)
					p.Elem().Set(m)
					slice = reflect.Append(slice, p)
				} else {
					slice = reflect.Append(slice, m)
				}
			}
			relField.Set(slice)
		case RelationHasOne, RelationBelongsTo:
			m := matched[0]
			if rel.IsPointer {
				p := reflect.New(rel.TargetType)
				p.Elem().Set(m)
				relField.Set(p)
			} else {
				relField.Set(m)
			}
		}
	}

	return nil
}

func (e *Engine) preloadManyToMany(
	ctx context.Context,
	parentSchema *ModelSchema,
	targetSchema *ModelSchema,
	rel *RelationSchema,
	parents reflect.Value,
	nestedPath string,
	hasNested bool,
) error {
	parentKeyCol := parentSchema.ByColumn[rel.References]
	if parentKeyCol == nil {
		return fmt.Errorf("orm: manyToMany %s.%s: missing parent column %q", parentSchema.Table, rel.FieldName, rel.References)
	}
	targetPK := targetSchema.PK
	if targetPK == nil {
		return fmt.Errorf("orm: manyToMany %s.%s: target %s has no primary key", parentSchema.Table, rel.FieldName, targetSchema.Table)
	}

	var keys []any
	seen := make(map[string]bool)
	for i := 0; i < parents.Len(); i++ {
		kv := fieldValue(parents.Index(i), parentKeyCol.FieldIndex)
		if !kv.IsValid() || kv.IsZero() {
			continue
		}
		kStr := fmt.Sprint(kv.Interface())
		if !seen[kStr] {
			seen[kStr] = true
			keys = append(keys, kv.Interface())
		}
	}
	if len(keys) == 0 {
		return nil
	}

	d := e.dialect
	tTbl := d.QuoteIdent(targetSchema.Table)
	jTbl := d.QuoteIdent(rel.JoinTable)
	cols := make([]string, 0, len(targetSchema.Columns)+1)
	cols = append(cols, jTbl+"."+d.QuoteIdent(rel.ForeignKey)+" AS "+d.QuoteIdent("_forest_parent_fk"))
	for _, c := range targetSchema.Columns {
		cols = append(cols, tTbl+"."+d.QuoteIdent(c.Column))
	}
	phs := make([]string, len(keys))
	for i := range keys {
		phs[i] = d.Placeholder(i + 1)
	}

	query := fmt.Sprintf("SELECT %s FROM %s INNER JOIN %s ON %s.%s = %s.%s WHERE %s.%s IN (%s)",
		strings.Join(cols, ", "),
		tTbl, jTbl,
		jTbl, d.QuoteIdent(rel.JoinKey),
		tTbl, d.QuoteIdent(targetPK.Column),
		jTbl, d.QuoteIdent(rel.ForeignKey),
		strings.Join(phs, ", "),
	)
	if targetSchema.DeletedAt != nil {
		query += fmt.Sprintf(" AND %s.%s IS NULL", tTbl, d.QuoteIdent(targetSchema.DeletedAt.Column))
	}

	rows, err := e.querySQL(ctx, targetSchema.Table, "preload_m2m:"+rel.FieldName, query, keys...)
	if err != nil {
		return err
	}
	defer rows.Close()

	colNames, err := rows.Columns()
	if err != nil {
		return err
	}

	grouped := make(map[string][]reflect.Value)
	allChildren := reflect.MakeSlice(reflect.SliceOf(targetSchema.GoType), 0, 8)
	for rows.Next() {
		var parentFK any
		elemPtr := reflect.New(targetSchema.GoType)
		elem := elemPtr.Elem()
		dests := make([]any, len(colNames))
		for i, cn := range colNames {
			if cn == "_forest_parent_fk" {
				dests[i] = &parentFK
				continue
			}
			col := targetSchema.ByColumn[strings.ToLower(cn)]
			if col == nil {
				var discard any
				dests[i] = &discard
				continue
			}
			dests[i] = fieldValue(elem, col.FieldIndex).Addr().Interface()
		}
		if err := rows.Scan(dests...); err != nil {
			return err
		}
		kStr := fmt.Sprint(parentFK)
		grouped[kStr] = append(grouped[kStr], elem)
		allChildren = reflect.Append(allChildren, elem)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if hasNested && allChildren.Len() > 0 {
		if err := e.preloadRelation(ctx, targetSchema, allChildren, PreloadSpec{Path: nestedPath}); err != nil {
			return err
		}
	}

	for i := 0; i < parents.Len(); i++ {
		parent := parents.Index(i)
		kv := fieldValue(parent, parentKeyCol.FieldIndex)
		matched := grouped[fmt.Sprint(kv.Interface())]
		if len(matched) == 0 {
			continue
		}
		relField := fieldValue(parent, rel.FieldIndex)
		slice := reflect.MakeSlice(relField.Type(), 0, len(matched))
		for _, m := range matched {
			if rel.IsPointer {
				p := reflect.New(rel.TargetType)
				p.Elem().Set(m)
				slice = reflect.Append(slice, p)
			} else {
				slice = reflect.Append(slice, m)
			}
		}
		relField.Set(slice)
	}
	return nil
}
