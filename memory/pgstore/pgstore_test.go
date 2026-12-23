package pgstore_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nuulabhq/goforest/memory"
	"github.com/nuulabhq/goforest/memory/pgstore"
	"github.com/nuulabhq/goforest/memory/storetest"
)

// These tests need a Postgres with pgvector, e.g.
//
//	docker run -d -p 5432:5432 -e POSTGRES_PASSWORD=pg pgvector/pgvector:pg17
//	FOREST_TEST_POSTGRES_URL=postgres://postgres:pg@localhost:5432/postgres go test ./pkg/memory/pgstore
func testURL(t *testing.T) string {
	url := os.Getenv("FOREST_TEST_POSTGRES_URL")
	if url == "" {
		t.Skip("FOREST_TEST_POSTGRES_URL not set")
	}
	return url
}

// newStore creates a store on a fresh table and drops it after the test.
func newStore(t *testing.T, dims int) *pgstore.Store {
	s, _ := newStoreTable(t, dims)
	return s
}

func newStoreTable(t *testing.T, dims int) (*pgstore.Store, string) {
	url := testURL(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	table := fmt.Sprintf("gfmem_test_%d", time.Now().UnixNano())
	s, err := pgstore.New(ctx, pgstore.Config{Pool: pool, Table: table, Dimensions: dims})
	if err != nil {
		pool.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, suffix := range []string{"", "_events", "_schema"} {
			_, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS "+table+suffix)
		}
		pool.Close()
	})
	return s, table
}

func TestConformanceHNSW(t *testing.T) {
	storetest.Run(t, func(t *testing.T) memory.Store { return newStore(t, 3) })
}

func TestConformanceUntypedVector(t *testing.T) {
	storetest.Run(t, func(t *testing.T) memory.Store { return newStore(t, 0) })
}

func TestMigrateIsIdempotent(t *testing.T) {
	url := testURL(t)
	ctx := context.Background()
	_, table := newStoreTable(t, 3)
	for i := 0; i < 2; i++ {
		s2, err := pgstore.New(ctx, pgstore.Config{URL: url, Table: table, Dimensions: 3})
		if err != nil {
			t.Fatalf("re-migrate: %v", err)
		}
		s2.Close()
	}
}

func TestEngineOnPostgres(t *testing.T) {
	s := newStore(t, 3)
	ctx := context.Background()
	e := memory.New(memory.Config{Store: s})
	u := memory.Scope{UserID: "pg-user"}
	res, err := e.Add(ctx, memory.AddRequest{Text: "Prefers tea over coffee", Scope: u})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Update(ctx, res.Results[0].ID, "Prefers green tea over coffee", nil); err != nil {
		t.Fatal(err)
	}
	hits, err := e.Search(ctx, memory.SearchRequest{Query: "tea", Scope: u})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Text != "Prefers green tea over coffee" {
		t.Fatalf("hits: %+v", hits)
	}
	evs, err := e.History(ctx, res.Results[0].ID)
	if err != nil || len(evs) != 2 {
		t.Fatalf("history: %v %+v", err, evs)
	}
}

func TestInvalidConfig(t *testing.T) {
	ctx := context.Background()
	if _, err := pgstore.New(ctx, pgstore.Config{URL: "postgres://x", Table: "bad;name"}); err == nil {
		t.Fatal("expected invalid table error")
	}
	if _, err := pgstore.New(ctx, pgstore.Config{}); err == nil {
		t.Fatal("expected missing URL error")
	}
}
