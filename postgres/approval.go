package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/workflow"
)

// Approvals implements ai.AtomicApprovalStore. Use a dedicated bucket and
// restrict access to its data because records contain full model transcripts.
type Approvals struct{ Store }

var _ ai.AtomicApprovalStore = Approvals{}

func (s Approvals) Save(ctx context.Context, r *ai.ApprovalRecord) error {
	if r == nil || r.ID == "" {
		return errors.New("postgres: missing approval ID")
	}
	return s.UpdateContext(ctx, r.ID, func(old []byte) ([]byte, error) {
		if old != nil {
			return nil, ai.ErrApprovalResolved
		}
		return json.Marshal(r)
	})
}

func (s Approvals) CompareAndSwap(ctx context.Context, version uint64, r *ai.ApprovalRecord) error {
	if r == nil || r.ID == "" || r.Version != version+1 {
		return ai.ErrApprovalResolved
	}
	return s.UpdateContext(ctx, r.ID, func(old []byte) ([]byte, error) {
		if old == nil {
			return nil, ai.ErrApprovalNotFound
		}
		var current ai.ApprovalRecord
		if err := json.Unmarshal(old, &current); err != nil {
			return nil, err
		}
		if current.Version != version || current.ID != r.ID {
			return nil, ai.ErrApprovalResolved
		}
		return json.Marshal(r)
	})
}

func (s Approvals) Get(ctx context.Context, id string) (*ai.ApprovalRecord, error) {
	b, err := s.Load(ctx, id)
	if errors.Is(err, workflow.ErrStateNotFound) {
		return nil, ai.ErrApprovalNotFound
	}
	if err != nil {
		return nil, err
	}
	var rec ai.ApprovalRecord
	if err = json.Unmarshal(b, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s Approvals) List(ctx context.Context, status ai.ApprovalStatus) ([]*ai.ApprovalRecord, error) {
	var records []*ai.ApprovalRecord
	err := s.Each(ctx, 0, func(id string, b []byte) error {
		var rec ai.ApprovalRecord
		if err := json.Unmarshal(b, &rec); err != nil {
			return fmt.Errorf("postgres: invalid approval %q: %w", id, err)
		}
		if status == "" || rec.Status == status {
			records = append(records, &rec)
		}
		return nil
	})
	return records, err
}
