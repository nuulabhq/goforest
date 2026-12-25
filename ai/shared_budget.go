package ai

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// AtomicBudgetState serializes updates for each tenant, including creation.
// Its callback receives nil on first use. Errors must roll back the update.
// A dedicated postgres.Store bucket per billing window implements this interface.
type AtomicBudgetState interface {
	UpdateContext(context.Context, string, func([]byte) ([]byte, error)) error
}

// SharedTenantBudgetStore stores one balance and its unresolved holds per tenant.
// Bind State to a dedicated, immutable billing window for the life of the store.
type SharedTenantBudgetStore struct{ State AtomicBudgetState }

type openHold struct {
	Limit    Budget
	Proposed BudgetCharge
	Created  time.Time
}

type sharedAccount struct {
	Balance TenantBalance
	Open    map[string]openHold
}

func (s SharedTenantBudgetStore) update(ctx context.Context, tenant string, fn func(*sharedAccount) error) error {
	if s.State == nil || strings.TrimSpace(tenant) == "" {
		return errors.New("ai: atomic budget state and tenant required")
	}
	return s.State.UpdateContext(ctx, tenant, func(raw []byte) ([]byte, error) {
		acc := sharedAccount{Open: map[string]openHold{}}
		if raw != nil {
			if err := json.Unmarshal(raw, &acc); err != nil {
				return nil, err
			}
			if acc.Open == nil {
				return nil, errors.New("ai: invalid budget ledger")
			}
		}
		if err := fn(&acc); err != nil {
			return nil, err
		}
		return json.Marshal(&acc)
	})
}

type sharedReservation struct {
	store      SharedTenantBudgetStore
	tenant, id string
}

func (s SharedTenantBudgetStore) Reserve(ctx context.Context, tenant string, limit Budget, proposed BudgetCharge) (BudgetReservation, error) {
	var nonce [16]byte
	rand.Read(nonce[:])
	id := hex.EncodeToString(nonce[:])
	err := s.update(ctx, tenant, func(acc *sharedAccount) error {
		// Apply exactly the process-local accounting rules inside the storage transaction.
		ledger := MemoryTenantBudgetStore{balances: map[string]TenantBalance{tenant: acc.Balance}}
		hold, err := ledger.Reserve(ctx, tenant, limit, proposed)
		if err != nil {
			return err
		}
		acc.Balance = ledger.Balance(tenant)
		acc.Open[id] = openHold{limit, hold.(*memoryReservation).proposed, time.Now().UTC()}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &sharedReservation{s, tenant, id}, nil
}

func (r *sharedReservation) Settle(ctx context.Context, actual BudgetCharge) error {
	return r.store.Reconcile(ctx, r.tenant, r.id, actual)
}

// Reconcile settles a verified open attempt, even after a restart. Unknown
// or already settled IDs are no-ops. Overages are committed before returning
// ErrBudgetExceeded, so further reservations see the true spend.
func (s SharedTenantBudgetStore) Reconcile(ctx context.Context, tenant, id string, actual BudgetCharge) error {
	var exceeded error
	err := s.update(ctx, tenant, func(acc *sharedAccount) error {
		h, ok := acc.Open[id]
		if !ok {
			return nil
		}
		ledger := MemoryTenantBudgetStore{balances: map[string]TenantBalance{tenant: acc.Balance}}
		hold := memoryReservation{store: &ledger, tenant: tenant, limit: h.Limit, proposed: h.Proposed}
		err := hold.Settle(ctx, actual)
		if err != nil && !errors.Is(err, ErrBudgetExceeded) {
			return err
		}
		exceeded = err
		acc.Balance = ledger.Balance(tenant)
		delete(acc.Open, id)
		return nil
	})
	if err != nil {
		return err
	}
	return exceeded
}

// OpenReservation reports an unsettled attempt to an authorized operator.
type OpenReservation struct {
	ID       string
	Proposed BudgetCharge
	Created  time.Time
}

// Inspect reads a consistent snapshot under the same lock as reservations.
func (s SharedTenantBudgetStore) Inspect(ctx context.Context, tenant string) (TenantBalance, []OpenReservation, error) {
	var balance TenantBalance
	var holds []OpenReservation
	err := s.update(ctx, tenant, func(acc *sharedAccount) error {
		balance = acc.Balance
		for id, h := range acc.Open {
			holds = append(holds, OpenReservation{id, h.Proposed, h.Created})
		}
		return nil
	})
	return balance, holds, err
}
