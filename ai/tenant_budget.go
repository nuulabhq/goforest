package ai

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/core"
)

type budgetTenantKey struct{}

// WithBudgetTenant binds a trusted application tenant to a generation. Derive
// it from the authenticated principal, never from a prompt or model arguments.
func WithBudgetTenant(ctx context.Context, tenant string) context.Context {
	return context.WithValue(ctx, budgetTenantKey{}, strings.TrimSpace(tenant))
}

// TenantBudget applies a shared limit to every model attempt. Use one store
// across all services drawing from the same allowance.
type TenantBudget struct {
	Store TenantBudgetStore
	Limit Budget
}

// BudgetCharge is the debit for one attempt. Estimated charges retain the
// reservation when the provider doesn't report usable token counts.
type BudgetCharge struct {
	Usage     core.Usage
	CostUSD   float64
	Estimated bool
}

// TenantBudgetStore must atomically compare spent + held + proposed against
// limit and hold the proposed amount before returning. A store owns its billing
// window and must bind settlement to the original window.
type TenantBudgetStore interface {
	Reserve(ctx context.Context, tenant string, limit Budget, proposed BudgetCharge) (BudgetReservation, error)
}

// BudgetReservation.Settle atomically replaces a hold with the actual debit,
// even when that debit exceeds the limit. Repeated settlement must be idempotent.
type BudgetReservation interface {
	Settle(ctx context.Context, actual BudgetCharge) error
}

// TenantBalance is a point-in-time snapshot of debits and open reservations.
type TenantBalance struct {
	Spent, Held                 BudgetCharge
	Attempts, EstimatedAttempts int64
}

// MemoryTenantBudgetStore is a process-local ledger with no automatic reset.
// For multiple replicas implement TenantBudgetStore with shared transactions.
type MemoryTenantBudgetStore struct {
	mu       sync.Mutex
	balances map[string]TenantBalance
}

func (s *MemoryTenantBudgetStore) Balance(tenant string) TenantBalance {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.balances[tenant]
}

func (b BudgetCharge) add(other BudgetCharge) BudgetCharge {
	return BudgetCharge{Usage: b.Usage.Add(other.Usage), CostUSD: b.CostUSD + other.CostUSD, Estimated: b.Estimated || other.Estimated}
}

func (b BudgetCharge) valid() bool {
	u := b.Usage
	return u.InputTokens >= 0 && u.OutputTokens >= 0 && u.InputTokens <= math.MaxInt-u.OutputTokens && u.TotalTokens >= 0 && u.CacheReadTokens >= 0 && u.CacheWriteTokens >= 0 && u.ReasoningTokens >= 0 && b.CostUSD >= 0 && !math.IsInf(b.CostUSD, 0)
}

func (l Budget) validate() error {
	if l.MaxCostUSD < 0 || math.IsInf(l.MaxCostUSD, 0) || math.IsNaN(l.MaxCostUSD) || l.MaxTotalTokens < 0 || l.MaxInputTokens < 0 || l.MaxOutputTokens < 0 || l == (Budget{}) {
		return errors.New("ai: invalid tenant budget limits")
	}
	return nil
}

func (s *MemoryTenantBudgetStore) Reserve(ctx context.Context, tenant string, limit Budget, proposed BudgetCharge) (BudgetReservation, error) {
	if err := limit.validate(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if tenant == "" || !proposed.valid() {
		return nil, errors.New("ai: invalid tenant reservation")
	}
	if s.balances == nil {
		s.balances = make(map[string]TenantBalance)
	}
	proposed.Usage.TotalTokens = max(proposed.Usage.TotalTokens, proposed.Usage.InputTokens+proposed.Usage.OutputTokens)
	b := s.balances[tenant]
	total := b.Spent.add(b.Held).add(proposed)
	if !total.valid() {
		return nil, errors.New("ai: tenant budget overflow")
	}
	if err := limit.Check(total.CostUSD, total.Usage); err != nil {
		return nil, err
	}
	b.Held = b.Held.add(proposed)
	b.Attempts++
	s.balances[tenant] = b
	return &memoryReservation{store: s, tenant: tenant, limit: limit, proposed: proposed}, nil
}

type memoryReservation struct {
	store    *MemoryTenantBudgetStore
	tenant   string
	limit    Budget
	proposed BudgetCharge
	settled  bool
	err      error
}

func (r *memoryReservation) Settle(ctx context.Context, actual BudgetCharge) error {
	s := r.store
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.settled {
		return r.err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b := s.balances[r.tenant]
	actual.Usage.TotalTokens = max(actual.Usage.TotalTokens, actual.Usage.InputTokens+actual.Usage.OutputTokens)
	spent := b.Spent.add(actual)
	if !actual.valid() || !spent.valid() {
		return errors.New("ai: invalid tenant charge")
	}
	p := r.proposed
	b.Held.CostUSD = max(0, b.Held.CostUSD-p.CostUSD)
	b.Held.Usage.InputTokens -= p.Usage.InputTokens
	b.Held.Usage.OutputTokens -= p.Usage.OutputTokens
	b.Held.Usage.TotalTokens -= p.Usage.TotalTokens
	b.Held.Usage.CacheReadTokens -= p.Usage.CacheReadTokens
	b.Held.Usage.CacheWriteTokens -= p.Usage.CacheWriteTokens
	b.Held.Usage.ReasoningTokens -= p.Usage.ReasoningTokens
	if b.Held.Usage.TotalTokens == 0 && b.Held.CostUSD == 0 {
		b.Held = BudgetCharge{}
	}
	b.Spent = spent
	if actual.Estimated {
		b.EstimatedAttempts++
	}
	s.balances[r.tenant] = b
	r.settled = true
	r.err = r.limit.Check(spent.CostUSD, spent.Usage)
	return r.err
}

func (t *TenantBudget) tenant(ctx context.Context) (string, error) {
	if t == nil {
		return "", nil
	}
	id, _ := ctx.Value(budgetTenantKey{}).(string)
	if id == "" || t.Store == nil {
		return "", errors.New("ai: tenant budget requires WithBudgetTenant and a store")
	}
	return id, t.Limit.validate()
}

func (t *TenantBudget) reserve(ctx context.Context, input, output int, p *Pricing) (BudgetReservation, BudgetCharge, error) {
	if t == nil {
		return nil, BudgetCharge{}, nil
	}
	id, err := t.tenant(ctx)
	if err != nil {
		return nil, BudgetCharge{}, err
	}
	if input <= 0 || output <= 0 || input > math.MaxInt-output {
		return nil, BudgetCharge{}, errors.New("ai: tenant budget requires positive input count and output token cap")
	}
	if t.Limit.MaxCostUSD > 0 && (p == nil || p.InputPerMillion <= 0 || p.OutputPerMillion <= 0) {
		return nil, BudgetCharge{}, errors.New("ai: tenant cost budget requires positive input and output pricing for every model")
	}
	u := core.Usage{InputTokens: input, OutputTokens: output, TotalTokens: input + output}
	proposed := BudgetCharge{Usage: u}
	if p != nil {
		if p.InputPerMillion < 0 || p.OutputPerMillion < 0 || p.CachedInputPerMillion < 0 || p.CacheWritePerMillion < 0 {
			return nil, BudgetCharge{}, errors.New("ai: negative model pricing")
		}
		// Use the higher read price, plus a possible cache write, for all input.
		rate := max(p.InputPerMillion, p.CachedInputPerMillion) + p.CacheWritePerMillion
		proposed.CostUSD = (&Pricing{InputPerMillion: rate, OutputPerMillion: p.OutputPerMillion}).Calculate(u)
	}
	if !proposed.valid() {
		return nil, BudgetCharge{}, errors.New("ai: invalid model pricing")
	}
	hold, err := t.Store.Reserve(ctx, id, t.Limit, proposed)
	if err == nil && hold == nil {
		err = errors.New("ai: store did not reserve tenant budget")
	}
	return hold, proposed, err
}

// Reconcile independently of request cancellation. On a store error a durable
// implementation must keep the hold until the result is reconciled.
func settleAttempt(ctx context.Context, hold BudgetReservation, proposed BudgetCharge, p *Pricing, resp *core.ModelResponse) (BudgetCharge, error) {
	var actual BudgetCharge
	if resp != nil {
		u := resp.Usage
		u.TotalTokens = max(u.TotalTokens, u.InputTokens+u.OutputTokens)
		actual = BudgetCharge{Usage: u, CostUSD: p.Calculate(u)}
	}
	if hold == nil {
		return actual, nil
	}
	if !actual.valid() || actual.Usage.InputTokens <= 0 || actual.Usage.OutputTokens <= 0 {
		// A partial usage report must never refund unknown consumption.
		u := &actual.Usage
		u.InputTokens = max(u.InputTokens, proposed.Usage.InputTokens)
		u.OutputTokens = max(u.OutputTokens, proposed.Usage.OutputTokens)
		u.TotalTokens = max(u.TotalTokens, u.InputTokens+u.OutputTokens, proposed.Usage.TotalTokens)
		actual.CostUSD = max(proposed.CostUSD, p.Calculate(*u))
		actual.Estimated = true
	}
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := hold.Settle(settleCtx, actual); err != nil {
		return actual, fmt.Errorf("ai: settling tenant budget: %w", err)
	}
	return actual, nil
}
