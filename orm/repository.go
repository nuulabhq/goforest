package orm

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/nuulabhq/goforest"
)

// Repository provides NestJS/TypeORM-style generic CRUD, query building,
// upserts, soft deletes, reusable scopes, and raw SQL scanning for entity type T.
type Repository[T any] struct {
	engine        *Engine
	schema        *ModelSchema
	schemaErr     error
	defaultScopes []Scope[T]
}

// NewRepository constructs a type-safe Repository for entity T.
func NewRepository[T any](engine *Engine) *Repository[T] {
	s, err := SchemaFor[T]()
	return &Repository[T]{
		engine:    engine,
		schema:    s,
		schemaErr: err,
	}
}

// Engine returns the underlying ORM Engine.
func (r *Repository[T]) Engine() *Engine { return r.engine }

// Schema returns the parsed ModelSchema for T.
func (r *Repository[T]) Schema() *ModelSchema { return r.schema }

// WithScopes returns a derived Repository copy that automatically applies the
// provided reusable scopes to every Query() it creates (Prisma 8 custom collections).
func (r *Repository[T]) WithScopes(scopes ...Scope[T]) *Repository[T] {
	cp := *r
	cp.defaultScopes = append(append([]Scope[T](nil), r.defaultScopes...), scopes...)
	return &cp
}

// Query starts a new fluent QueryBuilder for T (applying any repository default scopes).
func (r *Repository[T]) Query() *QueryBuilder[T] {
	q := Query[T](r.engine)
	if len(r.defaultScopes) > 0 {
		q = q.Scopes(r.defaultScopes...)
	}
	return q
}

// Scoped starts a new QueryBuilder for T with the given one-off scopes applied.
func (r *Repository[T]) Scoped(scopes ...Scope[T]) *QueryBuilder[T] {
	return r.Query().Scopes(scopes...)
}

// FindByID loads a single entity by primary key (returns ErrNotFound if missing).
func (r *Repository[T]) FindByID(ctx context.Context, id any) (*T, error) {
	if r.schemaErr != nil {
		return nil, r.schemaErr
	}
	if r.schema.PK == nil {
		return nil, fmt.Errorf("orm: model %s has no primary key", r.schema.Table)
	}
	return r.Query().WhereEq(r.schema.PK.Column, id).First(ctx)
}

// FindAll returns all active (non-deleted) entities.
func (r *Repository[T]) FindAll(ctx context.Context) ([]T, error) {
	return r.Query().All(ctx)
}

// FindOne returns the first entity matching the WHERE expression.
func (r *Repository[T]) FindOne(ctx context.Context, where string, args ...any) (*T, error) {
	return r.Query().Where(where, args...).First(ctx)
}

// Count returns the count of all active entities.
func (r *Repository[T]) Count(ctx context.Context) (int64, error) {
	return r.Query().Count(ctx)
}

// Exists reports whether an active entity with primary key id exists.
func (r *Repository[T]) Exists(ctx context.Context, id any) (bool, error) {
	if r.schemaErr != nil {
		return false, r.schemaErr
	}
	if r.schema.PK == nil {
		return false, fmt.Errorf("orm: model %s has no primary key", r.schema.Table)
	}
	return r.Query().WhereEq(r.schema.PK.Column, id).Exists(ctx)
}

// Create validates (when enabled), stamps CreatedAt/UpdatedAt, runs BeforeCreate,
// inserts the entity, populates auto-increment PKs, and runs AfterCreate.
func (r *Repository[T]) Create(ctx context.Context, entity *T) error {
	if r.schemaErr != nil {
		return r.schemaErr
	}
	if entity == nil {
		return fmt.Errorf("orm: cannot create nil entity")
	}
	if err := r.prepareCreate(ctx, entity); err != nil {
		return err
	}

	d := r.engine.dialect
	rv := reflect.ValueOf(entity).Elem()
	var cols []string
	var phs []string
	var args []any

	for _, col := range r.schema.Columns {
		if col.ReadOnly {
			continue
		}
		fv := fieldValue(rv, col.FieldIndex)
		if col.AutoIncrement && fv.IsZero() {
			continue
		}
		val, err := columnValueForWrite(col, rv)
		if err != nil {
			return err
		}
		cols = append(cols, d.QuoteIdent(col.Column))
		args = append(args, val)
		phs = append(phs, d.Placeholder(len(args)))
	}

	var b strings.Builder
	b.WriteString("INSERT INTO ")
	b.WriteString(d.QuoteIdent(r.schema.Table))
	b.WriteString(" (")
	b.WriteString(strings.Join(cols, ", "))
	b.WriteString(") VALUES (")
	b.WriteString(strings.Join(phs, ", "))
	b.WriteByte(')')

	if r.schema.PK != nil && r.schema.PK.AutoIncrement && fieldValue(rv, r.schema.PK.FieldIndex).IsZero() {
		if d.SupportsReturning() {
			b.WriteString(" RETURNING ")
			b.WriteString(d.QuoteIdent(r.schema.PK.Column))
			pkField := fieldValue(rv, r.schema.PK.FieldIndex)
			if err := r.engine.queryRowSQL(ctx, r.schema.Table, "insert", b.String(), args...).Scan(pkField.Addr().Interface()); err != nil {
				return err
			}
		} else {
			res, err := r.engine.execSQL(ctx, r.schema.Table, "insert", b.String(), args...)
			if err != nil {
				return err
			}
			assignLastInsertID(fieldValue(rv, r.schema.PK.FieldIndex), res.LastInsertID)
		}
	} else {
		if _, err := r.engine.execSQL(ctx, r.schema.Table, "insert", b.String(), args...); err != nil {
			return err
		}
	}

	return runAfterCreate(ctx, entity)
}

// CreateMany inserts a slice of entities inside a transaction (running hooks and populating PKs).
func (r *Repository[T]) CreateMany(ctx context.Context, entities []T) error {
	if len(entities) == 0 {
		return nil
	}
	return r.engine.Transaction(ctx, func(txCtx context.Context) error {
		for i := range entities {
			if err := r.Create(txCtx, &entities[i]); err != nil {
				return err
			}
		}
		return nil
	})
}

// CreateBatch inserts all entities in a single multi-row SQL INSERT statement
// (`INSERT INTO tbl (...) VALUES (...), (...), ...`) for high-throughput bulk writes
// (Drizzle / Prisma createMany performance).
func (r *Repository[T]) CreateBatch(ctx context.Context, entities []T) (int64, error) {
	if r.schemaErr != nil {
		return 0, r.schemaErr
	}
	if len(entities) == 0 {
		return 0, nil
	}

	// Determine writeable columns (skip AutoIncrement PK if all entities have zero PK)
	skipAutoPK := false
	if r.schema.PK != nil && r.schema.PK.AutoIncrement {
		allZero := true
		for i := range entities {
			if !fieldValue(reflect.ValueOf(&entities[i]).Elem(), r.schema.PK.FieldIndex).IsZero() {
				allZero = false
				break
			}
		}
		skipAutoPK = allZero
	}

	var writeCols []*ColumnSchema
	for _, col := range r.schema.Columns {
		if col.ReadOnly || (skipAutoPK && col.PrimaryKey && col.AutoIncrement) {
			continue
		}
		writeCols = append(writeCols, col)
	}

	d := r.engine.dialect
	colNames := make([]string, len(writeCols))
	for i, c := range writeCols {
		colNames[i] = d.QuoteIdent(c.Column)
	}

	var rowTuples []string
	var args []any
	for i := range entities {
		if err := r.prepareCreate(ctx, &entities[i]); err != nil {
			return 0, err
		}
		rv := reflect.ValueOf(&entities[i]).Elem()
		phs := make([]string, len(writeCols))
		for j, col := range writeCols {
			val, err := columnValueForWrite(col, rv)
			if err != nil {
				return 0, err
			}
			args = append(args, val)
			phs[j] = d.Placeholder(len(args))
		}
		rowTuples = append(rowTuples, "("+strings.Join(phs, ", ")+")")
	}

	query := fmt.Sprintf("INSERT INTO %s (%s) VALUES %s",
		d.QuoteIdent(r.schema.Table),
		strings.Join(colNames, ", "),
		strings.Join(rowTuples, ", "),
	)
	res, err := r.engine.execSQL(ctx, r.schema.Table, "insert_batch", query, args...)
	if err != nil {
		return 0, err
	}
	for i := range entities {
		if err := runAfterCreate(ctx, &entities[i]); err != nil {
			return res.RowsAffected, err
		}
	}
	return res.RowsAffected, nil
}

// FindOrCreate returns the first record matching filter, or creates & returns a new
// one via createFn if none exists. The bool reports whether a new record was created.
func (r *Repository[T]) FindOrCreate(ctx context.Context, filter Expr, createFn func() T) (*T, bool, error) {
	existing, err := r.Query().Filter(filter).FirstOrNil(ctx)
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		return existing, false, nil
	}
	entity := createFn()
	if err := r.Create(ctx, &entity); err != nil {
		return nil, false, err
	}
	return &entity, true, nil
}

// Increment atomically adds delta to numeric column col on the record with primary key id
// (Prisma `{ col: { increment: delta } }` style).
func (r *Repository[T]) Increment(ctx context.Context, id any, col string, delta int64) error {
	if r.schemaErr != nil {
		return r.schemaErr
	}
	if r.schema.PK == nil {
		return fmt.Errorf("orm: model %s has no primary key", r.schema.Table)
	}
	d := r.engine.dialect
	qCol := d.QuoteIdent(col)
	query := fmt.Sprintf("UPDATE %s SET %s = %s + %s WHERE %s = %s",
		d.QuoteIdent(r.schema.Table),
		qCol, qCol, d.Placeholder(1),
		d.QuoteIdent(r.schema.PK.Column), d.Placeholder(2),
	)
	res, err := r.engine.execSQL(ctx, r.schema.Table, "increment", query, delta, id)
	if err != nil {
		return err
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// Decrement atomically subtracts delta from numeric column col on the record with primary key id.
func (r *Repository[T]) Decrement(ctx context.Context, id any, col string, delta int64) error {
	return r.Increment(ctx, id, col, -delta)
}

// Update validates, stamps UpdatedAt, runs BeforeUpdate, updates non-PK columns
// by primary key, and runs AfterUpdate.
func (r *Repository[T]) Update(ctx context.Context, entity *T) error {
	if r.schemaErr != nil {
		return r.schemaErr
	}
	if entity == nil || r.schema.PK == nil {
		return fmt.Errorf("orm: update requires a non-nil entity with a primary key")
	}
	rv := reflect.ValueOf(entity).Elem()
	pkVal := fieldValue(rv, r.schema.PK.FieldIndex)
	if pkVal.IsZero() {
		return fmt.Errorf("orm: cannot update %s with zero primary key", r.schema.Table)
	}

	if r.schema.UpdatedAt != nil {
		stampTime(fieldValue(rv, r.schema.UpdatedAt.FieldIndex), time.Now().UTC())
	}
	if err := runBeforeUpdate(ctx, entity); err != nil {
		return err
	}
	if r.engine.validateOnWrite {
		if err := forest.Validate(entity); err != nil {
			return err
		}
	}

	d := r.engine.dialect
	var sets []string
	var args []any
	var curVersion int64
	hasVersion := r.schema.Version != nil
	if hasVersion {
		vf := fieldValue(rv, r.schema.Version.FieldIndex)
		curVersion = vf.Int()
	}

	for _, col := range r.schema.Columns {
		if col.PrimaryKey || col.CreatedAt || col.ReadOnly {
			continue
		}
		if col.IsVersion {
			args = append(args, curVersion+1)
			sets = append(sets, fmt.Sprintf("%s = %s", d.QuoteIdent(col.Column), d.Placeholder(len(args))))
			continue
		}
		val, err := columnValueForWrite(col, rv)
		if err != nil {
			return err
		}
		args = append(args, val)
		sets = append(sets, fmt.Sprintf("%s = %s", d.QuoteIdent(col.Column), d.Placeholder(len(args))))
	}
	if len(sets) == 0 {
		return nil
	}

	args = append(args, pkVal.Interface())
	whereClause := fmt.Sprintf("%s = %s", d.QuoteIdent(r.schema.PK.Column), d.Placeholder(len(args)))
	if hasVersion {
		args = append(args, curVersion)
		whereClause += fmt.Sprintf(" AND %s = %s", d.QuoteIdent(r.schema.Version.Column), d.Placeholder(len(args)))
	}

	query := fmt.Sprintf("UPDATE %s SET %s WHERE %s",
		d.QuoteIdent(r.schema.Table),
		strings.Join(sets, ", "),
		whereClause,
	)

	res, err := r.engine.execSQL(ctx, r.schema.Table, "update", query, args...)
	if err != nil {
		return err
	}
	if res.RowsAffected == 0 {
		if hasVersion {
			return ErrOptimisticLock
		}
		return ErrNotFound
	}
	if hasVersion {
		fieldValue(rv, r.schema.Version.FieldIndex).SetInt(curVersion + 1)
	}
	return runAfterUpdate(ctx, entity)
}

// Save inserts entity if its primary key is zero, or updates it otherwise.
func (r *Repository[T]) Save(ctx context.Context, entity *T) error {
	if r.schemaErr != nil {
		return r.schemaErr
	}
	if entity == nil {
		return fmt.Errorf("orm: cannot save nil entity")
	}
	if r.schema.PK != nil {
		rv := reflect.ValueOf(entity).Elem()
		if !fieldValue(rv, r.schema.PK.FieldIndex).IsZero() {
			return r.Update(ctx, entity)
		}
	}
	return r.Create(ctx, entity)
}

// Upsert inserts entity or updates non-conflict columns when conflictCols collide.
func (r *Repository[T]) Upsert(ctx context.Context, entity *T, conflictCols ...string) error {
	if r.schemaErr != nil {
		return r.schemaErr
	}
	if entity == nil {
		return fmt.Errorf("orm: cannot upsert nil entity")
	}
	if err := r.prepareCreate(ctx, entity); err != nil {
		return err
	}

	if len(conflictCols) == 0 && r.schema.PK != nil {
		conflictCols = []string{r.schema.PK.Column}
	}
	conflictSet := make(map[string]bool, len(conflictCols))
	for _, c := range conflictCols {
		conflictSet[c] = true
	}

	d := r.engine.dialect
	rv := reflect.ValueOf(entity).Elem()
	var cols []string
	var phs []string
	var updateCols []string
	var args []any

	for _, col := range r.schema.Columns {
		if col.ReadOnly {
			continue
		}
		fv := fieldValue(rv, col.FieldIndex)
		if col.AutoIncrement && fv.IsZero() {
			continue
		}
		val, err := columnValueForWrite(col, rv)
		if err != nil {
			return err
		}
		cols = append(cols, d.QuoteIdent(col.Column))
		args = append(args, val)
		phs = append(phs, d.Placeholder(len(args)))
		if !conflictSet[col.Column] && !col.PrimaryKey && !col.CreatedAt {
			updateCols = append(updateCols, col.Column)
		}
	}

	var b strings.Builder
	b.WriteString("INSERT INTO ")
	b.WriteString(d.QuoteIdent(r.schema.Table))
	b.WriteString(" (")
	b.WriteString(strings.Join(cols, ", "))
	b.WriteString(") VALUES (")
	b.WriteString(strings.Join(phs, ", "))
	b.WriteString(") ")
	b.WriteString(d.UpsertClause(conflictCols, updateCols))

	if r.schema.PK != nil && d.SupportsReturning() {
		b.WriteString(" RETURNING ")
		b.WriteString(d.QuoteIdent(r.schema.PK.Column))
		pkField := fieldValue(rv, r.schema.PK.FieldIndex)
		if err := r.engine.queryRowSQL(ctx, r.schema.Table, "upsert", b.String(), args...).Scan(pkField.Addr().Interface()); err != nil {
			return err
		}
	} else {
		if _, err := r.engine.execSQL(ctx, r.schema.Table, "upsert", b.String(), args...); err != nil {
			return err
		}
	}
	return runAfterCreate(ctx, entity)
}

// Delete removes an entity by its primary key (soft-deleting if the model has DeletedAt).
func (r *Repository[T]) Delete(ctx context.Context, entity *T) error {
	if r.schemaErr != nil {
		return r.schemaErr
	}
	if entity == nil || r.schema.PK == nil {
		return fmt.Errorf("orm: delete requires a non-nil entity with a primary key")
	}
	if err := runBeforeDelete(ctx, entity); err != nil {
		return err
	}
	rv := reflect.ValueOf(entity).Elem()
	pkVal := fieldValue(rv, r.schema.PK.FieldIndex).Interface()
	n, err := r.Query().WhereEq(r.schema.PK.Column, pkVal).Delete(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if r.schema.DeletedAt != nil {
		stampTime(fieldValue(rv, r.schema.DeletedAt.FieldIndex), time.Now().UTC())
	}
	return runAfterDelete(ctx, entity)
}

// DeleteByID removes an entity by primary key (respecting soft deletes).
func (r *Repository[T]) DeleteByID(ctx context.Context, id any) error {
	if r.schemaErr != nil {
		return r.schemaErr
	}
	if r.schema.PK == nil {
		return fmt.Errorf("orm: model %s has no primary key", r.schema.Table)
	}
	n, err := r.Query().WhereEq(r.schema.PK.Column, id).Delete(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ForceDelete permanently deletes an entity even if it uses soft deletes.
func (r *Repository[T]) ForceDelete(ctx context.Context, entity *T) error {
	if r.schemaErr != nil {
		return r.schemaErr
	}
	if entity == nil || r.schema.PK == nil {
		return fmt.Errorf("orm: force delete requires a non-nil entity with a primary key")
	}
	if err := runBeforeDelete(ctx, entity); err != nil {
		return err
	}
	rv := reflect.ValueOf(entity).Elem()
	pkVal := fieldValue(rv, r.schema.PK.FieldIndex).Interface()
	n, err := r.Query().WhereEq(r.schema.PK.Column, pkVal).ForceDelete(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return runAfterDelete(ctx, entity)
}

// Restore clears DeletedAt on a soft-deleted entity.
func (r *Repository[T]) Restore(ctx context.Context, id any) error {
	if r.schemaErr != nil {
		return r.schemaErr
	}
	if r.schema.PK == nil || r.schema.DeletedAt == nil {
		return fmt.Errorf("orm: model %s does not support soft deletes", r.schema.Table)
	}
	n, err := r.Query().OnlyTrashed().WhereEq(r.schema.PK.Column, id).Update(ctx, map[string]any{
		r.schema.DeletedAt.Column: nil,
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Raw executes an arbitrary SELECT query and scans the result rows directly into []T.
func (r *Repository[T]) Raw(ctx context.Context, query string, args ...any) ([]T, error) {
	if r.schemaErr != nil {
		return nil, r.schemaErr
	}
	rebound, _ := rebindPlaceholders(r.engine.dialect, query, 0)
	rows, err := r.engine.querySQL(ctx, r.schema.Table, "raw", rebound, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	sliceVal, err := scanRowsInto(rows, r.schema)
	if err != nil {
		return nil, err
	}
	if err := runAfterFindSlice(ctx, sliceVal); err != nil {
		return nil, err
	}
	return sliceVal.Interface().([]T), nil
}

func (r *Repository[T]) prepareCreate(ctx context.Context, entity *T) error {
	rv := reflect.ValueOf(entity).Elem()
	now := time.Now().UTC()
	if r.schema.CreatedAt != nil && fieldValue(rv, r.schema.CreatedAt.FieldIndex).IsZero() {
		stampTime(fieldValue(rv, r.schema.CreatedAt.FieldIndex), now)
	}
	if r.schema.UpdatedAt != nil && fieldValue(rv, r.schema.UpdatedAt.FieldIndex).IsZero() {
		stampTime(fieldValue(rv, r.schema.UpdatedAt.FieldIndex), now)
	}
	if r.schema.Version != nil {
		vf := fieldValue(rv, r.schema.Version.FieldIndex)
		if vf.IsZero() && vf.CanInt() {
			vf.SetInt(1)
		}
	}
	if err := runBeforeCreate(ctx, entity); err != nil {
		return err
	}
	if r.engine.validateOnWrite {
		if err := forest.Validate(entity); err != nil {
			return err
		}
	}
	return nil
}

func assignLastInsertID(fv reflect.Value, id int64) {
	if !fv.CanSet() {
		return
	}
	switch fv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		fv.SetInt(id)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if id >= 0 {
			fv.SetUint(uint64(id))
		}
	}
}
