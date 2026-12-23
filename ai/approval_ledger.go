package ai

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/core"
)

// Common HITL approval ledger errors.
var (
	ErrApprovalNotFound = errors.New("ai: approval action not found")
	ErrApprovalResolved = errors.New("ai: approval action already decided")
	ErrApprovalExpired  = errors.New("ai: approval action expired")
)

// ApprovalStatus tracks the lifecycle state of a durable human-in-the-loop proposal.
type ApprovalStatus string

const (
	ApprovalPending  ApprovalStatus = "pending"
	ApprovalExecuted ApprovalStatus = "executed"
	ApprovalRejected ApprovalStatus = "rejected"
	ApprovalExpired  ApprovalStatus = "expired"
)

// ApprovalRecord persists a paused agent run awaiting human review so it can
// survive server restarts, process crashes, or multi-day approval waits.
type ApprovalRecord struct {
	ID               string            `json:"id"`
	Status           ApprovalStatus    `json:"status"`
	AgentName        string            `json:"agent_name,omitempty"`
	RequestedBy      string            `json:"requested_by,omitempty"`
	DecidedBy        string            `json:"decided_by,omitempty"`
	DecisionReason   string            `json:"decision_reason,omitempty"`
	Decisions        map[string]bool   `json:"decisions,omitempty"`
	Metadata         map[string]string `json:"metadata,omitempty"`
	PendingApprovals []PendingApproval `json:"pending_approvals"`
	Snapshot         *ToolLoopResult   `json:"snapshot"`
	FinalResult      *ToolLoopResult   `json:"final_result,omitempty"`
	CreatedAt        time.Time         `json:"created_at"`
	DecidedAt        *time.Time        `json:"decided_at,omitempty"`
	ExpiresAt        *time.Time        `json:"expires_at,omitempty"`
}

// ApprovalMeta attaches optional audit metadata and TTL to a durable approval proposal.
type ApprovalMeta struct {
	AgentName   string
	RequestedBy string
	Metadata    map[string]string
	TTL         time.Duration
}

// ApprovalStore persists ApprovalRecords across requests or restarts.
type ApprovalStore interface {
	Save(ctx context.Context, rec *ApprovalRecord) error
	Get(ctx context.Context, id string) (*ApprovalRecord, error)
	List(ctx context.Context, status ApprovalStatus) ([]*ApprovalRecord, error)
	Delete(ctx context.Context, id string) error
}

// MemoryApprovalStore is a thread-safe in-memory ApprovalStore.
type MemoryApprovalStore struct {
	mu      sync.RWMutex
	records map[string][]byte // JSON deep-copy for true persistence semantics
}

// NewMemoryApprovalStore constructs an empty MemoryApprovalStore.
func NewMemoryApprovalStore() *MemoryApprovalStore {
	return &MemoryApprovalStore{records: make(map[string][]byte)}
}

func (s *MemoryApprovalStore) Save(_ context.Context, rec *ApprovalRecord) error {
	if rec == nil || rec.ID == "" {
		return errors.New("ai: approval record ID is required")
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.records[rec.ID] = b
	s.mu.Unlock()
	return nil
}

func (s *MemoryApprovalStore) Get(_ context.Context, id string) (*ApprovalRecord, error) {
	s.mu.RLock()
	raw, ok := s.records[id]
	s.mu.RUnlock()
	if !ok {
		return nil, ErrApprovalNotFound
	}
	var rec ApprovalRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s *MemoryApprovalStore) List(_ context.Context, status ApprovalStatus) ([]*ApprovalRecord, error) {
	s.mu.RLock()
	raws := make([][]byte, 0, len(s.records))
	for _, b := range s.records {
		raws = append(raws, b)
	}
	s.mu.RUnlock()

	var out []*ApprovalRecord
	for _, b := range raws {
		var rec ApprovalRecord
		if err := json.Unmarshal(b, &rec); err != nil {
			return nil, err
		}
		if status == "" || rec.Status == status {
			out = append(out, &rec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

func (s *MemoryApprovalStore) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	delete(s.records, id)
	s.mu.Unlock()
	return nil
}

// FileApprovalStore persists each ApprovalRecord atomically as JSON files inside
// a directory on disk so paused HITL agent proposals survive server restarts.
type FileApprovalStore struct {
	dir string
	mu  sync.Mutex
}

// NewFileApprovalStore creates a disk-backed ApprovalStore rooted at dir.
func NewFileApprovalStore(dir string) (*FileApprovalStore, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("ai: create approval store dir: %w", err)
	}
	return &FileApprovalStore{dir: dir}, nil
}

func (s *FileApprovalStore) pathFor(id string) string {
	return filepath.Join(s.dir, filepath.Base(id)+".json")
}

func (s *FileApprovalStore) Save(_ context.Context, rec *ApprovalRecord) error {
	if rec == nil || rec.ID == "" {
		return errors.New("ai: approval record ID is required")
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	target := s.pathFor(rec.ID)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

func (s *FileApprovalStore) Get(_ context.Context, id string) (*ApprovalRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(s.pathFor(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrApprovalNotFound
	}
	if err != nil {
		return nil, err
	}
	var rec ApprovalRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s *FileApprovalStore) List(_ context.Context, status ApprovalStatus) ([]*ApprovalRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var out []*ApprovalRecord
	for _, ent := range entries {
		if ent.IsDir() || filepath.Ext(ent.Name()) != ".json" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.dir, ent.Name()))
		if err != nil {
			continue
		}
		var rec ApprovalRecord
		if json.Unmarshal(b, &rec) != nil {
			continue
		}
		if status == "" || rec.Status == status {
			out = append(out, &rec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

func (s *FileApprovalStore) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := os.Remove(s.pathFor(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// ApprovalLedger coordinates durable human-in-the-loop agent execution:
// when a ToolLoopAgent pauses on a gated tool, the ledger saves a durable
// ApprovalRecord (with an actionId) and later resumes the exact conversation
// when an authorized reviewer calls Decide / DecideMany.
type ApprovalLedger struct {
	store ApprovalStore
	now   func() time.Time
}

// NewApprovalLedger constructs an ApprovalLedger backed by store (defaults to MemoryApprovalStore).
func NewApprovalLedger(store ApprovalStore) *ApprovalLedger {
	if store == nil {
		store = NewMemoryApprovalStore()
	}
	return &ApprovalLedger{store: store, now: time.Now}
}

// RunOrPropose executes agent with prompt. If the run pauses awaiting approval,
// a durable ApprovalRecord is saved and returned alongside the paused result.
func (l *ApprovalLedger) RunOrPropose(
	ctx context.Context,
	agent *ToolLoopAgent,
	prompt string,
	meta ...ApprovalMeta,
) (*ToolLoopResult, *ApprovalRecord, error) {
	return l.RunMessagesOrPropose(ctx, agent, []core.ChatMessage{{Role: core.RoleUser, Content: prompt}}, meta...)
}

// RunMessagesOrPropose executes agent on messages and persists an ApprovalRecord
// if any tool call requires human approval.
func (l *ApprovalLedger) RunMessagesOrPropose(
	ctx context.Context,
	agent *ToolLoopAgent,
	messages []core.ChatMessage,
	meta ...ApprovalMeta,
) (*ToolLoopResult, *ApprovalRecord, error) {
	if agent == nil {
		return nil, nil, errors.New("ai: agent is required")
	}
	res, err := agent.GenerateMessages(ctx, messages)
	if err != nil {
		return res, nil, err
	}
	if res.StoppedBy != "approval" || len(res.PendingApprovals) == 0 {
		return res, nil, nil
	}

	var m ApprovalMeta
	if len(meta) > 0 {
		m = meta[0]
	}
	now := l.now().UTC()
	rec := &ApprovalRecord{
		ID:               newActionID(),
		Status:           ApprovalPending,
		AgentName:        m.AgentName,
		RequestedBy:      m.RequestedBy,
		Metadata:         m.Metadata,
		PendingApprovals: append([]PendingApproval(nil), res.PendingApprovals...),
		Snapshot:         res,
		CreatedAt:        now,
	}
	if m.TTL > 0 {
		exp := now.Add(m.TTL)
		rec.ExpiresAt = &exp
	}
	if err := l.store.Save(ctx, rec); err != nil {
		return res, nil, fmt.Errorf("ai: persist approval proposal: %w", err)
	}
	return res, rec, nil
}

// Decide approves or rejects all pending tool calls for actionID, resumes the
// paused agent conversation, and persists the updated ApprovalRecord.
func (l *ApprovalLedger) Decide(
	ctx context.Context,
	actionID string,
	agent *ToolLoopAgent,
	approved bool,
	decidedBy string,
	reason ...string,
) (*ApprovalRecord, error) {
	rec, err := l.store.Get(ctx, actionID)
	if err != nil {
		return nil, err
	}
	decisions := make(map[string]bool, len(rec.PendingApprovals))
	for _, pa := range rec.PendingApprovals {
		decisions[pa.ToolCall.ID] = approved
	}
	r := ""
	if len(reason) > 0 {
		r = reason[0]
	}
	return l.DecideMany(ctx, actionID, agent, decisions, decidedBy, r)
}

// DecideMany applies granular per-tool-call approval decisions to a persisted
// ApprovalRecord, resumes the agent, and saves the outcome.
func (l *ApprovalLedger) DecideMany(
	ctx context.Context,
	actionID string,
	agent *ToolLoopAgent,
	decisions map[string]bool,
	decidedBy string,
	reason string,
) (*ApprovalRecord, error) {
	if agent == nil {
		return nil, errors.New("ai: agent is required")
	}
	rec, err := l.store.Get(ctx, actionID)
	if err != nil {
		return nil, err
	}
	if rec.Status != ApprovalPending {
		return rec, fmt.Errorf("%w (status=%s)", ErrApprovalResolved, rec.Status)
	}
	now := l.now().UTC()
	if rec.ExpiresAt != nil && now.After(*rec.ExpiresAt) {
		rec.Status = ApprovalExpired
		_ = l.store.Save(ctx, rec)
		return rec, ErrApprovalExpired
	}

	resumed, err := agent.ApproveAndResume(ctx, rec.Snapshot, decisions)
	if err != nil {
		return nil, err
	}

	anyApproved := false
	for _, v := range decisions {
		if v {
			anyApproved = true
			break
		}
	}

	rec.DecidedBy = decidedBy
	rec.DecisionReason = reason
	rec.Decisions = decisions
	rec.DecidedAt = &now
	rec.FinalResult = resumed
	if resumed.StoppedBy == "approval" && len(resumed.PendingApprovals) > 0 {
		// Another gated tool call was requested in a subsequent step.
		rec.Status = ApprovalPending
		rec.PendingApprovals = append([]PendingApproval(nil), resumed.PendingApprovals...)
		rec.Snapshot = resumed
	} else if anyApproved {
		rec.Status = ApprovalExecuted
	} else {
		rec.Status = ApprovalRejected
	}

	if err := l.store.Save(ctx, rec); err != nil {
		return rec, fmt.Errorf("ai: update approval record: %w", err)
	}
	return rec, nil
}

// Get retrieves an ApprovalRecord by ID.
func (l *ApprovalLedger) Get(ctx context.Context, actionID string) (*ApprovalRecord, error) {
	return l.store.Get(ctx, actionID)
}

// Pending returns all currently pending ApprovalRecords ordered by creation time.
func (l *ApprovalLedger) Pending(ctx context.Context) ([]*ApprovalRecord, error) {
	return l.store.List(ctx, ApprovalPending)
}

// List returns ApprovalRecords matching status (or all records when status == "").
func (l *ApprovalLedger) List(ctx context.Context, status ApprovalStatus) ([]*ApprovalRecord, error) {
	return l.store.List(ctx, status)
}

func newActionID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "act_" + hex.EncodeToString(b[:])
}
