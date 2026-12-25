package postgres

import (
	"errors"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"os"
	"sync"
	"sync/atomic"
	"testing"
)

func TestIndependentAIWorkers(t *testing.T) {
	dsn := os.Getenv("FOREST_TEST_POSTGRES_URL")
	if dsn == "" {
		t.Skip("set FOREST_TEST_POSTGRES_URL")
	}
	ctx := t.Context()
	var workers []Store
	for range 2 {
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		workers = append(workers, Store{Pool: pool})
	}
	if err := workers[0].Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tenant := t.Name()
	const window = "forest.budget.test"
	const approvals = "forest.approval.test"
	for _, kind := range []string{window, approvals} {
		s := workers[0].Bucket(kind)
		if err := s.Delete(ctx, tenant); err != nil {
			t.Fatal(err)
		}
		defer s.Delete(ctx, tenant)
	}
	var claimed, held atomic.Int32
	a := Approvals{workers[0].Bucket(approvals)}
	if err := a.Save(ctx, &ai.ApprovalRecord{ID: tenant, Version: 1, Status: ai.ApprovalPending}); err != nil {
		t.Fatal(err)
	}
	proposed := ai.BudgetCharge{Usage: core.Usage{TotalTokens: 10}}
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			w := workers[i%2]
			err := (Approvals{w.Bucket(approvals)}).CompareAndSwap(ctx, 1, &ai.ApprovalRecord{ID: tenant, Version: 2, Status: ai.ApprovalExecuting})
			if err == nil {
				claimed.Add(1)
			} else if !errors.Is(err, ai.ErrApprovalResolved) {
				t.Error(err)
			}
			ledger := ai.SharedTenantBudgetStore{State: w.Bucket(window)}
			_, err = ledger.Reserve(ctx, tenant, ai.Budget{MaxTotalTokens: 10}, proposed)
			if err == nil {
				held.Add(1)
			} else if !errors.Is(err, ai.ErrBudgetExceeded) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if claimed.Load() != 1 || held.Load() != 1 {
		t.Fatal(claimed.Load(), held.Load())
	}
	recovered := ai.SharedTenantBudgetStore{State: workers[1].Bucket(window)}
	balance, holds, err := recovered.Inspect(ctx, tenant)
	if err != nil || len(holds) != 1 || balance.Held.Usage.TotalTokens != 10 {
		t.Fatal(balance, holds, err)
	}
	for range 2 {
		if err := recovered.Reconcile(ctx, tenant, holds[0].ID, ai.BudgetCharge{Usage: core.Usage{TotalTokens: 7}}); err != nil {
			t.Fatal(err)
		}
	}
	balance, holds, err = recovered.Inspect(ctx, tenant)
	if err != nil || len(holds) != 0 || balance.Spent.Usage.TotalTokens != 7 || balance.Held.Usage.TotalTokens != 0 {
		t.Fatal(balance, holds, err)
	}
}
