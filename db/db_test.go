package db

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A method call on this stub would panic. A mismatched pool must never reach it.
type inertTx struct{ pgx.Tx }

func TestWithTxRejectsOtherPools(t *testing.T) {
	pool := new(pgxpool.Pool)
	tx := new(inertTx)
	ctx := context.WithValue(t.Context(), txCtxKey{}, &poolTransaction{pool: pool, tx: tx})
	if err := WrapPool(pool).WithTx(ctx, func(c context.Context) error {
		if active, ok := TxFromContext(c); !ok || active != tx || WrapPool(pool).Q(c) != tx {
			t.Fatal("lost original transaction")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	other := WrapPool(new(pgxpool.Pool))
	check := func(err error) {
		t.Helper()
		if !errors.Is(err, ErrTransactionMismatch) {
			t.Fatalf("got %v", err)
		}
	}
	check(other.WithTx(ctx, func(context.Context) error { t.Fatal("unexpected callback"); return nil }))
	_, err := other.Q(ctx).Exec(ctx, "DELETE FROM permits")
	check(err)
	_, err = other.Q(ctx).Query(ctx, "SELECT 1")
	check(err)
	check(other.Q(ctx).QueryRow(ctx, "SELECT 1").Scan(new(int)))
}
