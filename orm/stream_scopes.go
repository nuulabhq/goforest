package orm

import (
	"context"
	"fmt"
	"iter"
)

// Scope is a reusable, composable query modifier (Prisma 8 custom collection /
// Laravel Scope equivalent), e.g.:
//
//	func Active[T any]() orm.Scope[T] {
//	    return func(q *orm.QueryBuilder[T]) *orm.QueryBuilder[T] {
//	        return q.WhereEq("active", true)
//	    }
//	}
type Scope[T any] func(*QueryBuilder[T]) *QueryBuilder[T]

// Scopes applies one or more reusable Scope modifiers in order.
func (q *QueryBuilder[T]) Scopes(scopes ...Scope[T]) *QueryBuilder[T] {
	cur := q
	for _, sc := range scopes {
		if sc != nil {
			if next := sc(cur); next != nil {
				cur = next
			}
		}
	}
	return cur
}

// Stream executes the query and yields matching entities one row at a time via a
// Go 1.23+ iter.Seq2[T, error] iterator without buffering the entire result set in memory.
// Ideal for CSV/NDJSON exports, background workers, and AI/RAG indexing pipelines.
func (q *QueryBuilder[T]) Stream(ctx context.Context) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		var zero T
		if q.schemaErr != nil {
			yield(zero, q.schemaErr)
			return
		}
		query, args := q.buildSelectSQL(false)
		if q.debug && q.engine.logger != nil {
			q.engine.logger.Info("orm debug sql (stream)", "table", q.schema.Table, "sql", query, "args", args)
		}
		rows, err := q.engine.queryRows(ctx, !q.forUpdate, q.schema.Table, "stream", query, args...)
		if err != nil {
			yield(zero, err)
			return
		}
		defer rows.Close()

		cols, err := rows.Columns()
		if err != nil {
			yield(zero, err)
			return
		}
		for rows.Next() {
			if err := ctx.Err(); err != nil {
				yield(zero, err)
				return
			}
			elem, err := scanSingleRow(rows, cols, q.schema)
			if err != nil {
				yield(zero, err)
				return
			}
			if hook, ok := elem.Addr().Interface().(AfterFinder); ok {
				if err := hook.AfterFind(ctx); err != nil {
					yield(zero, err)
					return
				}
			}
			item, ok := elem.Interface().(T)
			if !ok {
				yield(zero, fmt.Errorf("orm: internal type mismatch streaming %s", q.schema.Table))
				return
			}
			if !yield(item, nil) {
				return
			}
		}
		if err := rows.Err(); err != nil {
			yield(zero, err)
		}
	}
}

// StreamBatches yields slices of up to batchSize entities while streaming rows from the DB.
func (q *QueryBuilder[T]) StreamBatches(ctx context.Context, batchSize int) iter.Seq2[[]T, error] {
	if batchSize <= 0 {
		batchSize = 100
	}
	return func(yield func([]T, error) bool) {
		batch := make([]T, 0, batchSize)
		for item, err := range q.Stream(ctx) {
			if err != nil {
				yield(nil, err)
				return
			}
			batch = append(batch, item)
			if len(batch) >= batchSize {
				if !yield(batch, nil) {
					return
				}
				batch = make([]T, 0, batchSize)
			}
		}
		if len(batch) > 0 {
			yield(batch, nil)
		}
	}
}
