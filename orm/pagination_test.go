package orm_test

import (
	"encoding/base64"
	"errors"
	"math"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/orm"
)

type ranking struct {
	ID    int64
	Score int
}

func (ranking) TableName() string { return "rankings" }

func TestGroupedPageCountsQualifiedGroups(t *testing.T) {
	mock := &mockExecutor{}
	query := orm.Query[ranking](orm.New(mock, orm.PostgresDialect{})).
		Select("score", "COUNT(*) AS samples").
		Where("id > ?", 4).GroupBy("score").Having("COUNT(*) > ?", 2).
		OrderBy("score", orm.Desc).Offset(90).Limit(5)
	if _, err := query.Paginate(t.Context(), 2, 4); err != nil {
		t.Fatal(err)
	}
	count, read := mock.calls[0], mock.calls[1]
	if count.SQL != `SELECT COUNT(*) FROM (SELECT "score", COUNT(*) AS samples FROM "rankings" WHERE (id > $1) GROUP BY "score" HAVING COUNT(*) > $2) forest_groups` ||
		!reflect.DeepEqual(count.Args, []any{4, 2}) {
		t.Fatalf("count lost predicates or included pagination: %+v", count)
	}
	if !strings.Contains(read.SQL, `ORDER BY "score" DESC LIMIT $3 OFFSET $4`) || !reflect.DeepEqual(read.Args, []any{4, 2, 4, 4}) {
		t.Fatal(read)
	}
}

func TestSimplePaginationAndCacheIsolation(t *testing.T) {
	mock := &mockExecutor{onQuery: func(sql string, args []any) (orm.Rows, error) {
		offset := args[1].(int)
		data := [][]any{{int64(1)}, {int64(2)}, {int64(3)}, {int64(4)}}
		return &memRows{cols: []string{"id"}, data: data[offset:min(len(data), offset+args[0].(int))]}, nil
	}}
	db := orm.New(mock, orm.PostgresDialect{}, orm.WithCacheStore(cache.NewMemory()))
	q := orm.Query[ranking](db).OrderBy("id", orm.Asc).Cache(time.Minute, "rank")
	for _, n := range []int{1, 2, 1} {
		p, err := q.SimplePaginate(t.Context(), n, 2)
		if err != nil || len(p.Items) != 2 || p.Items[0].ID != int64(2*n-1) ||
			p.HasNext != (n == 1) || p.HasPrev != (n == 2) {
			t.Fatalf("page %d: %+v, %v", n, p, err)
		}
	}
	if len(mock.calls) != 2 || mock.calls[0].Op != "query" || !reflect.DeepEqual(mock.calls[1].Args, []any{3, 2}) {
		t.Fatalf("expected one read per distinct page and no count, got %+v", mock.calls)
	}
	p, err := q.SimplePaginate(t.Context(), 0, -1)
	if err != nil || p.Page != 1 || p.PerPage != 20 || p.HasNext || p.HasPrev {
		t.Fatal(p, err)
	}
	if _, err := q.Paginate(t.Context(), math.MaxInt, 10); err == nil {
		t.Fatal("accepted overflowing offset")
	}
	if _, err := q.SimplePaginate(t.Context(), 1, math.MaxInt); err == nil {
		t.Fatal("accepted overflowing lookahead")
	}
}

func TestDescendingCursorWithDisjunction(t *testing.T) {
	mock := &mockExecutor{}
	q := orm.Query[ranking](orm.New(mock, orm.PostgresDialect{})).
		Where("score = ?", 2).OrWhere("score = ?", 6).
		OrderByExpr(orm.TableColumn[int64]("rankings", "id").Desc())
	if _, err := q.CursorPaginate(t.Context(), "", 7, 2); err != nil {
		t.Fatal(err)
	}
	call := mock.calls[0]
	if !strings.Contains(call.SQL, `WHERE ((score = $1) OR (score = $2)) AND ("rankings"."id" < $3) ORDER BY "rankings"."id" DESC LIMIT $4`) ||
		!reflect.DeepEqual(call.Args, []any{2, 6, 7, 3}) {
		t.Fatal(call)
	}
}

func TestMixedKeysetBindingsAcrossDialects(t *testing.T) {
	for _, d := range []orm.Dialect{orm.PostgresDialect{}, orm.SQLiteDialect{}, orm.MySQLDialect{}, orm.MSSQLDialect{}, orm.OracleDialect{}} {
		t.Run(d.Name(), func(t *testing.T) {
			mock := &mockExecutor{onQuery: func(sql string, args []any) (orm.Rows, error) {
				return &memRows{cols: []string{"score", "id"}, data: [][]any{{8, int64(1)}, {8, int64(2)}}}, nil
			}}
			q := orm.Query[ranking](orm.New(mock, d)).Where("score >= ?", 4).
				OrderBy("score", orm.Desc).OrderBy("id", orm.Asc)
			first, err := q.KeysetPaginate(t.Context(), "", 1)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := q.KeysetPaginate(t.Context(), first.NextCursor, 1); err != nil {
				t.Fatal(err)
			}
			call := mock.calls[1]
			score, id := d.QuoteIdent("score"), d.QuoteIdent("id")
			if !strings.Contains(call.SQL, score+" < "+d.Placeholder(2)) ||
				!strings.Contains(call.SQL, score+" = "+d.Placeholder(3)) ||
				!strings.Contains(call.SQL, id+" > "+d.Placeholder(4)) ||
				len(call.Args) < 5 || !reflect.DeepEqual(call.Args[:4], []any{4, 8, 8, int64(1)}) {
				t.Fatal(call)
			}
		})
	}
}

func TestKeysetTypedCursorsAndInvalidInputs(t *testing.T) {
	const largeID int64 = 9007199254740993
	at := time.Date(2026, 3, 31, 23, 59, 59, 123456789, time.UTC)
	mock := &mockExecutor{onQuery: func(sql string, args []any) (orm.Rows, error) {
		return &memRows{cols: []string{"id", "created_at"}, data: [][]any{{largeID, at}, {int64(8), at}}}, nil
	}}
	db := orm.New(mock, orm.PostgresDialect{})
	q := orm.Query[Post](db).OrderBy("created_at", orm.Desc)
	first, err := q.KeysetPaginate(t.Context(), "", 1)
	if err != nil || first.NextCursor == "" || first.PrevCursor != "" || first.Items[0].ID != largeID {
		t.Fatal(first, err)
	}
	if !strings.Contains(mock.calls[0].SQL, `ORDER BY "created_at" DESC, "id" DESC LIMIT $1`) {
		t.Fatal(mock.calls[0])
	}
	second, err := q.KeysetPaginate(t.Context(), first.NextCursor, 1)
	if err != nil || second.PrevCursor == "" ||
		!reflect.DeepEqual(mock.calls[1].Args, []any{at, at, largeID, 2}) {
		t.Fatal(second, err, mock.calls)
	}
	if _, err := q.KeysetPaginate(t.Context(), second.PrevCursor, 1); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(mock.calls[2].SQL, `ORDER BY "created_at" ASC, "id" ASC`) {
		t.Fatal(mock.calls[2])
	}
	if sql, _ := q.ToSQL(); !strings.HasSuffix(sql, `ORDER BY "created_at" DESC`) {
		t.Fatalf("builder mutated: %s", sql)
	}

	for _, token := range []string{
		"%%%",
		base64.RawURLEncoding.EncodeToString([]byte(`{"order":["created_at DESC","id DESC"],"values":[null,7]}`)),
		base64.RawURLEncoding.EncodeToString([]byte(`{"order":["created_at DESC","id DESC"],"values":["2026-03-31T23:59:59Z",true]}`)),
	} {
		if _, err := q.KeysetPaginate(t.Context(), token, 1); !errors.Is(err, orm.ErrInvalidCursor) {
			t.Fatalf("invalid token %q: %v", token, err)
		}
	}
	if _, err := orm.Query[Post](db).OrderBy("created_at", orm.Asc).KeysetPaginate(t.Context(), first.NextCursor, 1); !errors.Is(err, orm.ErrInvalidCursor) {
		t.Fatalf("accepted changed order: %v", err)
	}
	for _, bad := range []*orm.QueryBuilder[Post]{
		orm.Query[Post](db).Select("title"),
		orm.Query[Post](db).Omit("id"),
		orm.Query[Post](db).OrderBy("unknown", orm.Desc),
		orm.Query[Post](db).GroupBy("title"),
		orm.Query[Post](db).Offset(2),
	} {
		if _, err := bad.KeysetPaginate(t.Context(), "", 10); err == nil {
			t.Fatalf("expected invalid keyset query")
		}
	}
	if len(mock.calls) != 3 {
		t.Fatalf("invalid input reached database: %+v", mock.calls)
	}
}

func TestPaginationLinks(t *testing.T) {
	base, err := url.Parse("/trails?tag=pine&tag=oak&sort=best+first&p=2#list")
	if err != nil {
		t.Fatal(err)
	}
	original := base.String()
	links := (orm.Page[ranking]{Page: 2, TotalPages: 4, HasNext: true, HasPrev: true}).Links(base, "p")
	page := func(n string) string {
		return "/trails?p=" + n + "&sort=best+first&tag=pine&tag=oak#list"
	}
	if links != (orm.PageLinks{First: page("1"), Prev: page("1"), Next: page("3"), Last: page("4")}) {
		t.Fatalf("lost query or fragment: %+v", links)
	}
	simple := (orm.SimplePage[ranking]{Page: 1, HasNext: true}).Links(base, "p")
	if simple.Last != "" || simple.Prev != "" || !strings.Contains(simple.Next, "p=2") {
		t.Fatal(simple)
	}
	if base.String() != original {
		t.Fatal("URL mutated")
	}
	base, _ = url.Parse("/trails?after=12&park=1")
	next := (orm.CursorPage[ranking]{HasMore: true, NextCursor: int64(19)}).Links(base, "after")
	if next.First != "/trails?park=1" || next.Next != "/trails?after=19&park=1" {
		t.Fatal(next)
	}
	both := (orm.KeysetPage[ranking]{PrevCursor: "p", NextCursor: "n"}).Links(base, "after")
	if both.Prev != "/trails?after=p&park=1" || both.Next != "/trails?after=n&park=1" {
		t.Fatal(both)
	}
}

func TestPostgresPagination(t *testing.T) {
	dsn := os.Getenv("FOREST_TEST_POSTGRES_URL")
	if dsn == "" {
		t.Skip("set FOREST_TEST_POSTGRES_URL for PostgreSQL integration")
	}
	ctx := t.Context()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MinConns, cfg.MaxConns = 0, 1
	cfg.ConnConfig.RuntimeParams["search_path"] = "pg_temp"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `CREATE TEMP TABLE rankings (id BIGINT PRIMARY KEY, score INTEGER NOT NULL);
		INSERT INTO rankings VALUES (1, 8), (2, 9), (3, 8), (4, 9), (5, 9), (6, 5), (7, 8), (8, 1)`); err != nil {
		t.Fatal(err)
	}
	db := orm.NewPGXPool(pool)
	grouped := orm.Query[ranking](db).GroupBy("score").Having("COUNT(*) >= ?", 2)
	if count, err := grouped.Count(ctx); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	page, err := grouped.Select("score", "COUNT(*) AS id").OrderBy("score", orm.Desc).Paginate(ctx, 2, 1)
	if err != nil || page.Total != 2 || page.TotalPages != 2 || len(page.Items) != 1 || page.Items[0].Score != 8 {
		t.Fatal(page, err)
	}
	simple, err := orm.Query[ranking](db).OrderBy("id", orm.Desc).SimplePaginate(ctx, 2, 4)
	if err != nil || simple.HasNext || !simple.HasPrev || len(simple.Items) != 4 || simple.Items[0].ID != 4 {
		t.Fatal(simple, err)
	}
	q := orm.Query[ranking](db).OrderBy("id", orm.Desc)
	a, err := q.CursorPaginate(ctx, "id", nil, 2)
	if err != nil || a.NextCursor != int64(7) {
		t.Fatal(a, err)
	}
	b, err := q.CursorPaginate(ctx, "id", a.NextCursor, 2)
	if err != nil || len(b.Items) != 2 || b.Items[0].ID != 6 || b.NextCursor != int64(5) {
		t.Fatal(b, err)
	}

	// Score ties cross a page boundary, with opposite directions on the two keys.
	top := orm.Query[ranking](db).Where("score = ?", 8).OrWhere("score = ?", 9).OrderBy("score", orm.Desc).OrderBy("id", orm.Asc)
	check := func(token string, prev, next bool, want ...int64) *orm.KeysetPage[ranking] {
		t.Helper()
		p, err := top.KeysetPaginate(ctx, token, 2)
		if err != nil {
			t.Fatal(err)
		}
		var got []int64
		for _, row := range p.Items {
			got = append(got, row.ID)
		}
		if !slices.Equal(got, want) || (p.PrevCursor != "") != prev || (p.NextCursor != "") != next {
			t.Fatalf("items %v, want %v, page %+v", got, want, p)
		}
		return p
	}
	first := check("", false, true, 2, 4)
	middle := check(first.NextCursor, true, true, 5, 1)
	last := check(middle.NextCursor, true, false, 3, 7)
	back := check(last.PrevCursor, true, true, 5, 1)
	check(back.PrevCursor, false, true, 2, 4)
}
