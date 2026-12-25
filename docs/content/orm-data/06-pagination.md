# Cursor pagination and streaming

Build a repeatable list endpoint and a bounded export. Verify which record becomes the next cursor and when Forest closes the result set.

## Choose a continuation rule

Start with the controls your reader needs. A page number lets someone jump straight to page 12. A cursor lets someone continue after the last row they saw even if newer rows arrive ahead of it.

| What the reader sees | Query method | Result |
| --- | --- | --- |
| Page 3 of 18 | [Paginate](/reference/orm#QueryBuilder.Paginate) | A count plus the items, total pages and navigation flags |
| Numbered pages with no total | [SimplePaginate](/reference/orm#QueryBuilder.SimplePaginate) | One extra row determines `HasNext` |
| Load more by unique ID | [CursorPaginate](/reference/orm#QueryBuilder.CursorPaginate) | A scalar `NextCursor` and `HasMore` |
| Previous and next in a sorted list with ties | [KeysetPaginate](/reference/orm#QueryBuilder.KeysetPaginate) | URL-safe `PrevCursor` and `NextCursor` tokens |

**Version note.** Forest v0.6.0 adds simple pages, bidirectional keysets, links and fixes for descending cursors and grouped totals. The earlier v0.5.0 release supports ordinary numbered pages and ascending scalar cursors. [Upgrade to v0.6.0](/docs/upgrading#v060-cli-and-application-updates) to run the newer examples.

For an ascending integer key and a page size of two, suppose the database returns IDs 4, 7 and 9. Return 4 and 7. The extra 9 tells you that there is more data. Set the next cursor to **7**, so the next predicate is `id > 7`. Using 9 would lose the first item of the second page.

## Implement a feed and a file export

A web feed and a nightly export need the same selection rules. Build the filtered query in a function so the two paths stay aligned. Parse a cursor into an integer at the HTTP boundary. Keep the distinction between an absent cursor and an integer value all the way to the builder.

```go
package example

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"

	"github.com/nuulabhq/goforest/orm"
)

type Trail struct {
	ID     int64  `orm:"primaryKey" json:"id"`
	ParkID int64  `json:"park_id"`
	Name   string `json:"name"`
}

func trailsFor(engine *orm.Engine, parkID int64) *orm.QueryBuilder[Trail] {
	return orm.Query[Trail](engine).WhereEq("park_id", parkID)
}

func Feed(ctx context.Context, engine *orm.Engine, parkID int64, after string, size int) (*orm.CursorPage[Trail], error) {
	if size < 1 || size > 100 {
		return nil, errors.New("size must be between 1 and 100")
	}
	var cursor any
	if after != "" {
		n, err := strconv.ParseInt(after, 10, 64)
		if err != nil || n <= 0 {
			return nil, errors.New("invalid trail cursor")
		}
		cursor = n
	}
	return trailsFor(engine, parkID).CursorPaginate(ctx, "id", cursor, size)
}

func Export(ctx context.Context, engine *orm.Engine, parkID int64, dst io.Writer) error {
	out := json.NewEncoder(dst)
	for row, err := range trailsFor(engine, parkID).OrderBy("id", orm.Asc).Stream(ctx) {
		if err != nil {
			return err
		}
		if err := out.Encode(row); err != nil {
			return err
		}
	}
	return nil
}
```

Call `Feed(ctx, engine, 7, "", 2)` first. When `HasMore` is true, use `page.Links(c.Request().URL, "after").Next` to build the next URL. The cursor comes from the last retained entity. Include `id` in any explicit projection so the builder can read it.

For a numbered administrative view, switch the last line to `trailsFor(engine, parkID).OrderBy("id", orm.Asc).Paginate(ctx, page, size)` and return `*orm.Page[Trail]`. Forest normalizes page numbers below one to one and nonpositive sizes to 20. It issues a separate count statement. When rows change between those calls the total and the visible slice may describe slightly different moments. An index beginning with `park_id` followed by `id` is a useful candidate to evaluate on either path.

The export emits one JSON object per line. A failed write immediately stops iteration. Write to a temporary object or file first when publishing a complete export, so that a broken connection cannot leave a partial file advertised as the final result.

## Observe the two requests

Save `paging_test.go` in a module with Forest and run `go test -v paging_test.go`. The test executor implements just the read operation. It returns predetermined rows and records the actual SQL that Forest supplies.

```go
package example_test

import (
    "context"
    "strings"
    "testing"

    "github.com/nuulabhq/goforest/datalake"
    "github.com/nuulabhq/goforest/orm"
)

type Trail struct {
    ID int64 `orm:"primaryKey"`
}

type fixture struct {
    orm.Executor
    sql string
    args []any
}

func (f *fixture) Query(_ context.Context, sql string, args ...any) (orm.Rows, error) {
    f.sql, f.args = sql, args
    data := [][]any{{int64(4)}, {int64(7)}, {int64(9)}}
    if len(args) > 1 {
        data = data[2:]
    }
    return datalake.NewResultSet([]string{"id"}, data), nil
}

func TestTrailFeed(t *testing.T) {
    rows := &fixture{}
    db := orm.New(rows, orm.PostgresDialect{})
    first, err := orm.Query[Trail](db).CursorPaginate(t.Context(), "id", nil, 2)
    if err != nil { t.Fatal(err) }
    if len(first.Items) != 2 || first.NextCursor != int64(7) ||
        !first.HasMore || !strings.Contains(rows.sql, "LIMIT $1") || len(rows.args) != 1 || rows.args[0] != 3 {
        t.Fatal(first, rows.sql)
    }
    last, err := orm.Query[Trail](db).CursorPaginate(t.Context(), "id", first.NextCursor, 2)
    if err != nil { t.Fatal(err) }
    if last.HasMore || len(last.Items) != 1 || last.Items[0].ID != 9 ||
        len(rows.args) != 2 || rows.args[0] != int64(7) {
        t.Fatal(last, rows.args)
    }
    t.Log(rows.sql, rows.args)
}
```

## Read newest first

To continue by descending ID, order by the cursor column first. A page of IDs 8 and 7 should continue with 6 and 5. The builder uses `id < 7` for the second page. An ascending order uses `>`. With no explicit order, the default is ascending.

```go
first, err := trailsFor(engine, 7).OrderBy("id", orm.Desc).
    CursorPaginate(ctx, "id", nil, 2)
if err != nil {
    return err
}
if first.HasMore {
    second, err := trailsFor(engine, 7).OrderBy("id", orm.Desc).
        CursorPaginate(ctx, "id", first.NextCursor, 2)
    if err != nil {
        return err
    }
    fmt.Println(second.Items)
}
```

In v0.5.0 the predicate always uses `>`. On that release, use an explicit `Where("id < ?", lastID).OrderBy("id", orm.Desc).Limit(size)` to continue descending.

## Navigate ties in both directions

Suppose two trails named Cedar sit on opposite sides of a page boundary. Continuing with `name > 'Cedar'` skips the second one. Use a two-part sort to keep the remaining Cedar trail in the list. The next row must have a later name, or the same name and a higher ID.

| Page | Name | ID |
| --- | --- | --- |
| 1 | Alder | 12 |
| 1 | Cedar | 4 |
| 2 | Cedar | 19 |
| 2 | Elm | 3 |

The following handler uses the earlier `Trail` model and `trailsFor` function. Supply the authorized park ID from the surrounding application. Import the root Forest package as `forest` in addition to the imports above.

```go
func ListTrails(c *forest.Ctx, engine *orm.Engine, parkID int64) error {
    size, err := c.QueryInt("size", 20)
    if err != nil || size < 1 || size > 100 {
        return forest.BadRequest("size must be between 1 and 100")
    }
    page, err := trailsFor(engine, parkID).
        OrderBy("name", orm.Asc).
        OrderBy("id", orm.Asc).
        KeysetPaginate(c.Context(), c.Query("cursor"), size)
    if errors.Is(err, orm.ErrInvalidCursor) {
        return forest.BadRequest("invalid trail cursor")
    }
    if err != nil {
        return err
    }
    return c.OK(map[string]any{
        "items": page.Items,
        "links": page.Links(c.Request().URL),
    })
}
```

1. Request `/parks/7/trails?size=2` without a cursor. The empty string starts the first page.
2. Follow `links.next`. The token carries both Cedar and 4. The next two IDs are 19 and 3.
3. Follow `links.prev` from that response. Forest reverses the SQL comparison and ordering, then returns the items in the original display order, 12 and 4.

When no ordered column is declared unique, Forest appends the model's primary key in the direction of the last sort. With no order specified, it uses the primary key ascending. Specify the tie breaker yourself for a mixed order such as `score DESC, id ASC`. Select every order column, including the tie breaker. Use stable, non-null values. A change to a trail name during navigation can move the row across the boundary.

Keyset pagination operates on individual model rows. A join must preserve the uniqueness of the order keys. Use [numbered pagination for grouped reports](/docs/orm-data/aggregates#count-the-right-thing). An offset, `GROUP BY` or `HAVING` on a keyset query returns an error.

## Build links without a count

Use `SimplePaginate` for a numbered list where a count would be expensive. A page size of 20 reads up to 21 rows. If the extra row exists, the response includes a next link. Large offsets can still be expensive because the database has to skip earlier rows.

```go
page, err := trailsFor(engine, parkID).OrderBy("id", orm.Asc).
    SimplePaginate(ctx, 2, 20)
if err != nil {
    return err
}
links := page.Links(c.Request().URL)
return c.OK(map[string]any{"items": page.Items, "links": links})
```

When more results exist, `/parks/7/trails?page=2&size=20` returns the following links.

```json
{
  "first": "/parks/7/trails?page=1&size=20",
  "prev": "/parks/7/trails?page=1&size=20",
  "next": "/parks/7/trails?page=3&size=20"
}
```

`Links` copies the URL and replaces just the pagination parameter. Filters, repeated parameters and the fragment are preserved. Pass a second argument such as `"trail_page"` for two independently paginated lists. The defaults are `page` for numbered pages and `cursor` for cursors. Only `Paginate` can calculate a last link. Missing destinations are omitted from JSON.

## Set the HTTP contract

Parse a scalar cursor into the same type you selected. Pass a keyset token through unchanged. Forest checks its shape, order and value types, and returns `orm.ErrInvalidCursor` for malformed tokens. Tokens encode readable sort values without a signature. Keep secrets out of sort keys. Reapply authorization and filters on every request. Clear the cursor when filters or sort order change.

Cap the page size before building the query. Pagination scopes a custom cache key to the SQL and bound values for each page. Include any additional tenant or authorization context in the key. To invalidate a whole feed, rotate the key prefix or use a short expiry.

To exercise both directions and the grouped totals with real data, set `FOREST_TEST_POSTGRES_URL` to a test PostgreSQL database and run `go test ./orm -run TestPostgresPagination -count=1 -v` in the checkout. The test uses a temporary table on a single connection.

## Stream an export

For an export with a single consumer, [Stream](/reference/orm#QueryBuilder.Stream) yields an item and error for each iteration. Check the error inside the loop, including the last iteration. Use the request context to stop work on disconnect.

```go
for trail, err := range orm.Query[Trail](db).OrderBy("id", orm.Asc).Stream(ctx) {
    if err != nil { return err }
    if err := encoder.Encode(trail); err != nil { return err }
}
```

Breaking the loop returns from the iterator and runs its deferred `rows.Close()`. The underlying executor can still have buffered the whole response, as the fixture does. Measure the actual driver when sizing a worker. Use `StreamBatches` when the destination accepts groups of records. Test early termination with `go test ./orm -run TestORMStreamIteratorsAndReusableScopes -v` from the Forest checkout.
