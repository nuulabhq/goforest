package orm_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/db"
	"github.com/nuulabhq/goforest/orm"
	_ "modernc.org/sqlite"
)

type Permit struct {
	ID   int64
	Name string
}

func permitEngine(t *testing.T) *orm.Engine {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec("CREATE TABLE permits(id INTEGER PRIMARY KEY, name TEXT); INSERT INTO permits VALUES(1,'original')"); err != nil {
		t.Fatal(err)
	}
	return orm.NewSQL(db, orm.SQLiteDialect{}, orm.WithCacheStore(cache.NewMemory()))
}

func assertPermit(t *testing.T, ctx context.Context, q *orm.QueryBuilder[Permit], name string) {
	t.Helper()
	p, err := q.First(ctx)
	if err != nil || p.Name != name {
		t.Fatalf("want %q, got %+v, err=%v", name, p, err)
	}
}

func TestTransactionRejectsOtherEngine(t *testing.T) {
	a, b := permitEngine(t), permitEngine(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	warm := orm.Query[Permit](b).Cache(time.Minute)
	assertPermit(t, ctx, warm, "original")
	check := func(err error) {
		t.Helper()
		if !errors.Is(err, orm.ErrTransactionMismatch) {
			t.Fatalf("want ErrTransactionMismatch, got %v", err)
		}
	}
	err := a.Transaction(ctx, func(tx context.Context) error {
		_, err := b.Exec(tx, "UPDATE permits SET name='wrong database'")
		check(err)
		_, err = warm.First(tx)
		check(err)
		_, err = orm.Query[Permit](b).All(tx)
		check(err)
		_, err = orm.Query[Permit](b).Count(tx)
		check(err)
		check(b.Ping(tx))
		check(b.Transaction(tx, func(context.Context) error {
			t.Fatal("callback on wrong engine")
			return nil
		}))
		return a.Transaction(tx, func(nested context.Context) error {
			check(b.Ping(nested))
			return a.Ping(nested)
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []*orm.Engine{a, b} {
		assertPermit(t, ctx, orm.Query[Permit](e), "original")
	}
}

func TestTransactionBypassesQueryCache(t *testing.T) {
	e := permitEngine(t)
	ctx := t.Context()
	store := cache.NewMemory()
	query := func(key string) *orm.QueryBuilder[Permit] {
		return orm.Query[Permit](e).WithCacheStore(store).Cache(time.Minute, key)
	}
	abort := errors.New("rollback")
	assertPermit(t, ctx, query("warm"), "original")
	err := e.Transaction(ctx, func(tx context.Context) error {
		if _, err := e.Exec(tx, "UPDATE permits SET name='uncommitted'"); err != nil {
			return err
		}
		assertPermit(t, tx, query("warm"), "uncommitted")
		assertPermit(t, tx, query("cold"), "uncommitted")
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	assertPermit(t, ctx, query("warm"), "original")
	assertPermit(t, ctx, query("cold"), "original")
	err = e.Transaction(ctx, func(tx context.Context) error {
		if _, err := e.Exec(tx, "UPDATE permits SET name='intermediate'"); err != nil {
			return err
		}
		assertPermit(t, tx, query("fresh"), "intermediate")
		_, err := e.Exec(tx, "UPDATE permits SET name='committed'")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	assertPermit(t, ctx, query("fresh"), "committed")
}

func TestForUpdateBypassesCacheAndReplicas(t *testing.T) {
	rows := func(name string) *mockExecutor {
		return &mockExecutor{onQuery: func(string, []any) (orm.Rows, error) {
			return &memRows{cols: []string{"id", "name"}, data: [][]any{{int64(1), name}}}, nil
		}}
	}
	primary, replica := rows("primary"), rows("replica")
	e := orm.New(primary, orm.PostgresDialect{}, orm.WithReadReplicas(replica), orm.WithCacheStore(cache.NewMemory()))
	q := func() *orm.QueryBuilder[Permit] { return orm.Query[Permit](e).Cache(time.Minute, "same") }
	assertPermit(t, t.Context(), q(), "replica")
	for range 2 {
		assertPermit(t, t.Context(), q().ForUpdate(), "primary")
	}
	assertPermit(t, t.Context(), q(), "replica")
	if len(primary.calls) != 2 || len(replica.calls) != 1 || !strings.HasSuffix(primary.calls[0].SQL, " FOR UPDATE") {
		t.Fatalf("unexpected queries on primary=%v, replica=%v", primary.calls, replica.calls)
	}
}

func TestQueryBudgetIncludesSingleRowScans(t *testing.T) {
	for _, limit := range []int{1, 2} {
		e := permitEngine(t)
		e.Use(orm.LintMiddleware(orm.LintConfig{DisallowUnboundedSelect: true, Strict: true}),
			orm.BudgetMiddleware(orm.BudgetConfig{MaxQueriesPerContext: limit, Strict: true}))
		ctx, counter := orm.WithQueryBudget(t.Context())
		page, err := orm.Query[Permit](e).Paginate(ctx, 1, 1)
		if limit == 1 && !errors.Is(err, orm.ErrBudgetExceeded) {
			t.Fatalf("strict limit: %v", err)
		}
		if limit == 2 && (err != nil || page.Total != 1 || len(page.Items) != 1) {
			t.Fatalf("valid budget: %+v, %v", page, err)
		}
		if counter.Count() != 2 {
			t.Fatalf("want count + select, got %d", counter.Count())
		}
		if err := e.Ping(ctx); !errors.Is(err, orm.ErrBudgetExceeded) {
			t.Fatalf("ping: %v", err)
		}
	}
	failure := errors.New("scan failed")
	primary, replica := new(mockExecutor), new(mockExecutor)
	primary.onQueryRow = func(string, []any) orm.Row { return &memRow{err: failure} }
	e := orm.New(primary, orm.PostgresDialect{}, orm.WithReadReplicas(replica))
	var observed error
	e.Use(func(ctx context.Context, evt orm.QueryEvent, next func(context.Context) error) error {
		observed = next(ctx)
		return observed
	})
	if err := orm.NewRepository[User](e).Create(t.Context(), &User{Email: "test@example.org", Name: "Park"}); !errors.Is(err, failure) || !errors.Is(observed, failure) || len(replica.calls) != 0 {
		t.Fatalf("RETURNING scan: %v, middleware: %v, replica: %v", err, observed, replica.calls)
	}
}

func TestPGXTransactionOwnership(t *testing.T) {
	dsn := os.Getenv("FOREST_TEST_POSTGRES_URL")
	if dsn == "" {
		t.Skip("set FOREST_TEST_POSTGRES_URL for PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	newPool := func() *db.DB {
		// One connection makes an accidental second Begin fail deterministically.
		pool, err := db.Connect(ctx, db.Config{URL: dsn, MaxConns: 1})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	pool, other := newPool(), newPool()
	unrelated := permitEngine(t)
	replica := new(mockExecutor)
	a := orm.NewPGXPool(pool.Pool(), orm.WithReadReplicas(replica), orm.WithCacheStore(cache.NewMemory()))
	b := orm.NewPGX(other)
	if _, err := pool.Q(ctx).Exec(ctx, "CREATE TEMP TABLE permits(id bigint PRIMARY KEY,name text); INSERT INTO permits VALUES(1,'original')"); err != nil {
		t.Fatal(err)
	}
	abort := errors.New("rollback")
	q := orm.Query[Permit](a).Cache(time.Minute)
	err := pool.WithTx(ctx, func(tx context.Context) error {
		if _, err := a.Exec(tx, "UPDATE permits SET name='outer'"); err != nil {
			return err
		}
		assertPermit(t, tx, q, "outer")
		if err := unrelated.Ping(tx); !errors.Is(err, orm.ErrTransactionMismatch) {
			t.Fatalf("unrelated engine accepted db.WithTx: %v", err)
		}
		if err := b.Ping(tx); !errors.Is(err, db.ErrTransactionMismatch) {
			t.Fatalf("wrong pool ping: %v", err)
		}
		if err := b.Transaction(tx, func(context.Context) error { t.Fatal("wrong pool savepoint"); return nil }); !errors.Is(err, orm.ErrTransactionMismatch) {
			t.Fatalf("wrong pool transaction: %v", err)
		}
		err := a.Transaction(tx, func(inner context.Context) error {
			if _, err := a.Exec(inner, "UPDATE permits SET name='inner'"); err != nil {
				return err
			}
			assertPermit(t, inner, q, "inner")
			return abort
		})
		if !errors.Is(err, abort) {
			t.Fatalf("savepoint rollback: %v", err)
		}
		assertPermit(t, tx, q, "outer")
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	err = a.Transaction(ctx, func(tx context.Context) error {
		assertPermit(t, tx, q, "original")
		if _, err := other.Q(tx).Exec(tx, "UPDATE permits SET name='other'"); !errors.Is(err, db.ErrTransactionMismatch) {
			t.Fatalf("wrong pool Exec: %v", err)
		}
		return pool.WithTx(tx, func(inner context.Context) error {
			_, err := pool.Q(inner).Exec(inner, "UPDATE permits SET name='committed'")
			return err
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(replica.calls) != 0 {
		t.Fatalf("unexpected replica reads: %+v", replica.calls)
	}
	assertPermit(t, ctx, orm.Query[Permit](orm.NewPGX(pool)), "committed")
}

func TestTransactionRejectsReplacementByMiddleware(t *testing.T) {
	primary := new(mockExecutor)
	e := orm.New(primary, orm.PostgresDialect{})
	e.Use(func(ctx context.Context, _ orm.QueryEvent, next func(context.Context) error) error {
		return next(t.Context()) // Accidentally forwarded the outer request context.
	})
	err := e.Transaction(t.Context(), func(tx context.Context) error {
		_, err := e.Exec(tx, "UPDATE permits SET name='escaped'")
		return err
	})
	if !errors.Is(err, orm.ErrTransactionMismatch) || len(primary.calls) != 2 || primary.txRolled != 1 {
		t.Fatalf("unexpected SQL after dropping transaction: %v, %v", err, primary.calls)
	}
}
