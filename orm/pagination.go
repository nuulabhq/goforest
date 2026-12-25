package orm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
)

// SimplePage holds a numbered page fetched without a count query.
type SimplePage[T any] struct {
	Items   []T  `json:"items"`
	Page    int  `json:"page"`
	PerPage int  `json:"per_page"`
	HasNext bool `json:"has_next"`
	HasPrev bool `json:"has_prev"`
}

// KeysetPage holds results in the requested order, including on backwards reads.
// Pass either nonempty cursor to the same query to follow that direction.
type KeysetPage[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
	PrevCursor string `json:"prev_cursor,omitempty"`
}

// ErrInvalidCursor identifies a malformed keyset cursor or one for a different order.
var ErrInvalidCursor = errors.New("orm: invalid keyset cursor")

func pageWindow(page, size int) (int, int, int, error) {
	page = max(1, page)
	if size < 1 {
		size = 20
	}
	if page-1 > math.MaxInt/size {
		return 0, 0, 0, fmt.Errorf("orm: page offset overflows int")
	}
	return page, size, (page - 1) * size, nil
}

// pageItems scopes even manually named cache entries to a single page. The
// caller owns this clone, so the original builder and its cache key stay intact.
func (q *QueryBuilder[T]) pageItems(ctx context.Context) ([]T, error) {
	if q.schemaErr == nil && q.cacheKey != "" && q.cacheTTL > 0 {
		sql, args := q.ToSQL()
		q.cacheKey += ":" + ormCacheKey(q.schema.Table, sql, args, "")
	}
	return q.All(ctx)
}

func (q *QueryBuilder[T]) lookAhead(ctx context.Context, limit int) ([]T, bool, error) {
	if limit < 1 {
		limit = 20
	}
	if limit == math.MaxInt {
		return nil, false, fmt.Errorf("orm: page size too large for lookahead")
	}
	items, err := q.Limit(limit + 1).pageItems(ctx)
	if err != nil {
		return nil, false, err
	}
	if len(items) > limit {
		return items[:limit:limit], true, nil
	}
	return items, false, nil
}

// SimplePaginate fetches the requested offset and one extra row for HasNext.
// Page numbers start at 1. Nonpositive sizes default to 20.
func (q *QueryBuilder[T]) SimplePaginate(ctx context.Context, page, perPage int) (*SimplePage[T], error) {
	page, perPage, offset, err := pageWindow(page, perPage)
	if err != nil {
		return nil, err
	}
	clone := *q
	items, more, err := clone.Offset(offset).lookAhead(ctx, perPage)
	if err != nil {
		return nil, err
	}
	return &SimplePage[T]{Items: items, Page: page, PerPage: perPage, HasNext: more, HasPrev: page > 1}, nil
}

// seekAfter builds a > x OR (a = x AND (b < y OR ...)), using the operator
// for each column's own sort direction. All values remain query parameters.
func seekAfter(orders []orderClause, values []any) Expr {
	var tail Expr
	for i := len(orders) - 1; i >= 0; i-- {
		o := orders[i]
		c := TableColumn[any](o.table, o.col)
		next := c.Gt(values[i])
		if o.dir == Desc {
			next = c.Lt(values[i])
		}
		if tail == nil {
			tail = next
		} else {
			tail = Or(next, And(c.Eq(values[i]), tail))
		}
	}
	return tail
}

func (q *QueryBuilder[T]) cursorColumn(o orderClause) (*ColumnSchema, error) {
	col := q.schema.ByColumn[o.col]
	if col == nil || (o.table != "" && o.table != q.schema.Table) {
		return nil, fmt.Errorf("orm: unknown cursor column %q on %s", o.col, q.schema.Table)
	}
	if o.vectorOp != "" || o.dir != Asc && o.dir != Desc {
		return nil, fmt.Errorf("orm: cursor column %q needs a plain ASC or DESC order", o.col)
	}
	selected := !q.omitCols[strings.ToLower(o.col)]
	if len(q.selectCols) != 0 {
		selected = slices.Contains(q.selectCols, "*") || slices.Contains(q.selectCols, o.col) ||
			slices.Contains(q.selectCols, q.schema.Table+".*") || slices.Contains(q.selectCols, q.schema.Table+"."+o.col)
	}
	if !selected {
		return nil, fmt.Errorf("orm: select cursor column %q to paginate", o.col)
	}
	return col, nil
}

// keysetToken carries values, never SQL. Decode into the exact model types
// before binding so a large integer key doesn't pass through a float64.
type keysetToken struct {
	Order  []string          `json:"order"`
	Values []json.RawMessage `json:"values"`
	Before bool              `json:"before,omitempty"`
}

func encodeKeyset(row reflect.Value, columns []*ColumnSchema, order []string, before bool) (string, error) {
	token := keysetToken{Order: order, Before: before}
	for _, col := range columns {
		raw, err := json.Marshal(fieldValue(row, col.FieldIndex).Interface())
		if err != nil {
			return "", fmt.Errorf("orm: encode cursor column %q: %w", col.Column, err)
		}
		if string(raw) == "null" {
			return "", fmt.Errorf("orm: NULL cursor column %q", col.Column)
		}
		token.Values = append(token.Values, raw)
	}
	raw, err := json.Marshal(token)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeKeyset(cursor string, columns []*ColumnSchema, order []string) ([]any, bool, error) {
	var token keysetToken
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || json.Unmarshal(raw, &token) != nil ||
		!slices.Equal(token.Order, order) || len(token.Values) != len(columns) {
		return nil, false, ErrInvalidCursor
	}
	values := make([]any, len(columns))
	for i, col := range columns {
		dst := reflect.New(col.GoType)
		if string(token.Values[i]) == "null" || json.Unmarshal(token.Values[i], dst.Interface()) != nil {
			return nil, false, ErrInvalidCursor
		}
		values[i] = dst.Elem().Interface()
	}
	return values, token.Before, nil
}

// KeysetPaginate follows the builder's OrderBy columns, appending the primary
// key in the final sort direction to break ties when necessary. Use selected,
// stable, non-null columns. Start with cursor "". Tokens are URL-safe and
// unsigned. Apply the same authorization and filters to every request.
func (q *QueryBuilder[T]) KeysetPaginate(ctx context.Context, cursor string, limit int) (*KeysetPage[T], error) {
	if q.schemaErr != nil {
		return nil, q.schemaErr
	}
	if q.offset != 0 || len(q.groupBy) != 0 || q.havingExpr != "" {
		return nil, fmt.Errorf("orm: keyset pagination cannot use an offset, GROUP BY or HAVING")
	}
	clone := *q
	clone.orders = slices.Clone(q.orders)
	dir := Asc
	var columns []*ColumnSchema
	var order []string
	unique := false
	for _, o := range q.orders {
		col, err := q.cursorColumn(o)
		if err != nil {
			return nil, err
		}
		if slices.Contains(columns, col) {
			return nil, fmt.Errorf("orm: duplicate cursor column %q", o.col)
		}
		dir = o.dir
		unique = unique || col.PrimaryKey || col.Unique
		columns = append(columns, col)
		order = append(order, o.col+" "+string(dir))
	}
	if !unique {
		if q.schema.PK == nil {
			return nil, fmt.Errorf("orm: KeysetPaginate requires a primary key or an ordered unique column")
		}
		tie := orderClause{col: q.schema.PK.Column, dir: dir}
		if len(q.joins) > 0 {
			tie.table = q.schema.Table
		}
		col, err := q.cursorColumn(tie)
		if err != nil {
			return nil, err
		}
		clone.orders = append(clone.orders, tie)
		columns = append(columns, col)
		order = append(order, tie.col+" "+string(dir))
	}

	backward := false
	if cursor != "" {
		values, before, err := decodeKeyset(cursor, columns, order)
		if err != nil {
			return nil, err
		}
		backward = before
		if backward {
			for i, o := range clone.orders {
				clone.orders[i].dir = Desc
				if o.dir == Desc {
					clone.orders[i].dir = Asc
				}
			}
		}
		clone.seek = seekAfter(clone.orders, values)
	}
	items, more, err := clone.lookAhead(ctx, limit)
	if err != nil {
		return nil, err
	}
	page := &KeysetPage[T]{Items: items}
	if len(items) == 0 {
		return page, nil
	}
	hasPrev, hasNext := cursor != "", more
	if backward {
		slices.Reverse(items)
		hasPrev, hasNext = more, true
	}
	if hasNext {
		page.NextCursor, err = encodeKeyset(reflect.ValueOf(&items[len(items)-1]).Elem(), columns, order, false)
		if err != nil {
			return nil, err
		}
	}
	if hasPrev {
		page.PrevCursor, err = encodeKeyset(reflect.ValueOf(&items[0]).Elem(), columns, order, true)
		if err != nil {
			return nil, err
		}
	}
	return page, nil
}
