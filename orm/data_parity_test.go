package orm_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/orm"
)

func TestReadReplicasPrimaryRoutingAndPingSeed(t *testing.T) {
	now := time.Now().UTC()
	makeUsersRow := func() (orm.Rows, error) {
		return &memRows{
			cols: []string{"id", "created_at", "updated_at", "email", "name", "role"},
			data: [][]any{{int64(1), now, now, "a@forest.dev", "Alice", "member"}},
		}, nil
	}

	primary := &mockExecutor{onQuery: func(string, []any) (orm.Rows, error) { return makeUsersRow() }}
	rep1 := &mockExecutor{onQuery: func(string, []any) (orm.Rows, error) { return makeUsersRow() }}
	rep2 := &mockExecutor{onQuery: func(string, []any) (orm.Rows, error) { return makeUsersRow() }}

	eng := orm.New(primary, orm.PostgresDialect{}, orm.WithReadReplicas(rep1, rep2))
	ctx := context.Background()

	// Two non-transactional reads round-robin across rep1 and rep2 (primary gets 0 reads!)
	if _, err := orm.Query[User](eng).All(ctx); err != nil {
		t.Fatalf("read 1: %v", err)
	}
	if _, err := orm.Query[User](eng).All(ctx); err != nil {
		t.Fatalf("read 2: %v", err)
	}
	if len(rep1.calls) != 1 || len(rep2.calls) != 1 || len(primary.calls) != 0 {
		t.Fatalf("expected reads routed 1:1 to replicas (0 primary); got p=%d r1=%d r2=%d",
			len(primary.calls), len(rep1.calls), len(rep2.calls))
	}

	// Reads inside a Transaction must hit Primary for read-your-own-writes consistency!
	if err := eng.Transaction(ctx, func(txCtx context.Context) error {
		_, err := orm.Query[User](eng).All(txCtx)
		return err
	}); err != nil {
		t.Fatalf("tx read: %v", err)
	}
	var primarySawSelect bool
	for _, c := range primary.calls {
		if c.Op == "query" {
			primarySawSelect = true
		}
	}
	if !primarySawSelect {
		t.Fatalf("expected transactional SELECT to execute on primary")
	}

	// Ping & Seed
	if err := eng.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	var seeded bool
	if err := eng.Seed(ctx, orm.SeederFunc{
		Label: "default-admin",
		Fn: func(_ context.Context, _ *orm.Engine) error {
			seeded = true
			return nil
		},
	}); err != nil || !seeded {
		t.Fatalf("Seed failed: seeded=%v err=%v", seeded, err)
	}
}

func TestORMQueryCacheAndOptimisticLocking(t *testing.T) {
	now := time.Now().UTC()
	var dbQueries int
	var updateRowsAffected int64 = 1
	var lastUpdateSQL string

	mock := &mockExecutor{
		onQuery: func(string, []any) (orm.Rows, error) {
			dbQueries++
			return &memRows{
				cols: []string{"id", "created_at", "updated_at", "email", "name", "role"},
				data: [][]any{{int64(1), now, now, "cache@forest.dev", "Cached", "member"}},
			}, nil
		},
		onExec: func(sql string, _ []any) (orm.ExecResult, error) {
			lastUpdateSQL = sql
			return orm.ExecResult{RowsAffected: updateRowsAffected}, nil
		},
	}

	memCache := cache.NewMemory()
	eng := orm.New(mock, orm.PostgresDialect{}, orm.WithCacheStore(memCache))
	ctx := context.Background()

	// 1. Query Cache: 1st call hits DB, 2nd call hits Forest cache.Store with 0 DB calls
	r1, err := orm.Query[User](eng).Cache(time.Minute).All(ctx)
	if err != nil || len(r1) != 1 {
		t.Fatalf("cached query 1: %v", err)
	}
	r2, err := orm.Query[User](eng).Cache(time.Minute).All(ctx)
	if err != nil || len(r2) != 1 || dbQueries != 1 {
		t.Fatalf("expected 2nd cached query to skip DB (dbQueries=%d): %v", dbQueries, err)
	}

	// 2. Optimistic Locking (orm:"version")
	type Account struct {
		ID      int64 `orm:"primaryKey,autoIncrement"`
		Balance int64 `orm:"notNull"`
		Version int64 `orm:"version,notNull"`
	}
	accRepo := orm.NewRepository[Account](eng)
	acc := &Account{ID: 10, Balance: 500, Version: 1}
	if err := accRepo.Update(ctx, acc); err != nil {
		t.Fatalf("Update v1->v2: %v", err)
	}
	if acc.Version != 2 {
		t.Fatalf("expected version incremented to 2, got %d", acc.Version)
	}
	if !strings.Contains(lastUpdateSQL, `AND "version" = $`) {
		t.Fatalf("expected optimistic lock WHERE version check, got: %s", lastUpdateSQL)
	}

	// Simulate concurrent modification (0 rows affected) -> ErrOptimisticLock
	updateRowsAffected = 0
	if err := accRepo.Update(ctx, acc); !errors.Is(err, orm.ErrOptimisticLock) {
		t.Fatalf("expected ErrOptimisticLock, got %v", err)
	}
}

func TestManyToManyPreloadAndNamedConnectionsDI(t *testing.T) {
	type Tag struct {
		ID   int64  `orm:"primaryKey,autoIncrement"`
		Name string `orm:"notNull,unique"`
	}
	type Article struct {
		ID    int64  `orm:"primaryKey,autoIncrement"`
		Title string `orm:"notNull"`
		Tags  []Tag  `orm:"manyToMany:Tag,joinTable:article_tags,foreignKey:article_id,joinKey:tag_id"`
	}

	var m2mSQL string
	mock := &mockExecutor{
		onQuery: func(sql string, _ []any) (orm.Rows, error) {
			if strings.Contains(sql, `INNER JOIN "article_tags"`) {
				m2mSQL = sql
				return &memRows{
					cols: []string{"_forest_parent_fk", "id", "name"},
					data: [][]any{
						{int64(1), int64(10), "golang"},
						{int64(1), int64(11), "orm"},
					},
				}, nil
			}
			return &memRows{
				cols: []string{"id", "title"},
				data: [][]any{{int64(1), "Forest M2M"}},
			}, nil
		},
	}

	eng := orm.New(mock, orm.PostgresDialect{})
	articles, err := orm.Query[Article](eng).Preload("Tags").All(context.Background())
	if err != nil {
		t.Fatalf("ManyToMany Preload failed: %v", err)
	}
	if len(articles) != 1 || len(articles[0].Tags) != 2 || articles[0].Tags[0].Name != "golang" {
		t.Fatalf("unexpected ManyToMany result: %+v (sql=%s)", articles, m2mSQL)
	}

	// Multi-Database Named Connections via Forest DI (ForFeatureNamed)
	analyticsMock := &mockExecutor{}
	analyticsEng := orm.New(analyticsMock, orm.PostgresDialect{})

	type MetricEvent struct {
		ID   int64  `orm:"primaryKey,autoIncrement"`
		Name string `orm:"notNull"`
	}

	app := forest.New([]*forest.Module{
		orm.ConnectionsModule(map[string]*orm.Engine{
			"primary":   eng,
			"analytics": analyticsEng,
		}),
		forest.NewModule("analytics").Providers(orm.ForFeatureNamed[MetricEvent]("analytics")),
	})
	if err := app.Init(context.Background()); err != nil {
		t.Fatalf("app.Init multi-db: %v", err)
	}
	repo := forest.MustResolve[*orm.Repository[MetricEvent]](app.Container())
	if repo.Engine() != analyticsEng {
		t.Fatalf("expected MetricEvent repository bound to analytics engine")
	}
}
