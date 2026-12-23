package postgres

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestSnapshots(t *testing.T) {
	dsn := os.Getenv("FOREST_TEST_POSTGRES_URL")
	if dsn == "" {
		t.Skip("needs PostgreSQL")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := Store{pool, "test"}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	id := t.Name()
	defer s.Delete(ctx, id)
	if err := s.Save(ctx, id, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(id, func(d []byte) ([]byte, error) { return append(d, '2'), nil }); err != nil {
		t.Fatal(err)
	}
	if b, err := s.Load(ctx, id); err != nil || string(b) != "one2" {
		t.Fatal(string(b), err)
	}
}
