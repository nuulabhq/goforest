package ai

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"
)

// ApprovalReceipt identifies a reviewed call. Consult FinalResult.ToolResults for
// the response, including any tool-level error. Approval does not imply success.
type ApprovalReceipt struct {
	Key      string    `json:"key"`
	Tool     string    `json:"tool"`
	Reviewer string    `json:"reviewer"`
	Approved bool      `json:"approved"`
	At       time.Time `json:"at"`
}

// AtomicApprovalStore must only replace a record whose version equals expected.
// A lost race returns ErrApprovalResolved. Database implementations should check
// the affected row count of an UPDATE constrained by both ID and version.
type AtomicApprovalStore interface {
	ApprovalStore
	CompareAndSwap(ctx context.Context, expected uint64, next *ApprovalRecord) error
}

// ApprovalAuthorizer checks a trusted principal and the exact decisions immediately before the claim.
type ApprovalAuthorizer func(context.Context, *ApprovalRecord, string, map[string]bool) error

// WithAuthorizer returns a ledger with a policy evaluated for each decision.
func (l *ApprovalLedger) WithAuthorizer(check ApprovalAuthorizer) *ApprovalLedger {
	clone := *l
	clone.authorize = check
	return &clone
}

type approvalPrefix struct{}
type approvalKey struct{}

func approvalToolContext(ctx context.Context, id string) context.Context {
	if prefix, ok := ctx.Value(approvalPrefix{}).(string); ok {
		return context.WithValue(ctx, approvalKey{}, prefix+id)
	}
	return ctx
}

// ApprovalEffectKey returns a stable idempotency key for an effect in a reviewed
// step. Pass it through to the system that commits the effect.
func ApprovalEffectKey(ctx context.Context) (string, bool) {
	key, ok := ctx.Value(approvalKey{}).(string)
	return key, ok
}

func saveDecision(ctx context.Context, store AtomicApprovalStore, rec *ApprovalRecord) error {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	rec.Version++
	return store.CompareAndSwap(writeCtx, rec.Version-1, rec)
}

func (s *MemoryApprovalStore) CompareAndSwap(ctx context.Context, expected uint64, next *ApprovalRecord) error {
	if next == nil || next.ID == "" || next.Version != expected+1 {
		return ErrApprovalResolved
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, ok := s.records[next.ID]
	if !ok {
		return ErrApprovalNotFound
	}
	var current struct {
		Version uint64 `json:"version"`
	}
	if err := json.Unmarshal(raw, &current); err != nil {
		return err
	}
	if current.Version != expected {
		return ErrApprovalResolved
	}
	b, err := json.Marshal(next)
	if err == nil {
		s.records[next.ID] = b
	}
	return err
}

// The exclusive file guards only the short read/rename transaction, never a
// tool invocation. A stale lock after a process crash deliberately fails closed.
func (s *FileApprovalStore) CompareAndSwap(ctx context.Context, expected uint64, next *ApprovalRecord) error {
	if next == nil || next.ID == "" || next.Version != expected+1 {
		return ErrApprovalResolved
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	lock := s.pathFor(next.ID) + ".lock"
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return ErrApprovalResolved
	}
	if err != nil {
		return err
	}
	defer os.Remove(lock)
	if err = f.Close(); err != nil {
		return err
	}
	current, err := s.Get(ctx, next.ID)
	if err != nil {
		return err
	}
	if current.ID != next.ID || current.Version != expected {
		return ErrApprovalResolved
	}
	return s.Save(ctx, next)
}
