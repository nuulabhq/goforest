package workflow

import (
	"context"
	"sync"
	"time"
)

// State holds the workflow execution state.
//
// The exported maps (Data, StepResults, Checkpoints) are kept for
// compatibility and JSON encoding, but they are plain maps: when a run has
// parallel branches, read and write them through the concurrency-safe
// accessors (Get, Set, Delete, Update, GetResult, SetResult, ...) instead of
// indexing the maps directly. All built-in steps use the accessors.
type State struct {
	ID            string         `json:"id"`
	WorkflowID    string         `json:"workflow_id"`
	WorkflowName  string         `json:"workflow_name,omitempty"`
	CurrentStep   int            `json:"current_step"`
	Status        Status         `json:"status"`
	Data          map[string]any `json:"data"`
	StepResults   map[string]any `json:"step_results"`
	Checkpoints   map[string]int `json:"checkpoints"`
	Errors        []string       `json:"errors"`
	StartedAt     time.Time      `json:"started_at"`
	CompletedAt   time.Time      `json:"completed_at,omitempty"`
	Compensations []Compensation `json:"compensations,omitempty"`
	// TraceID and SpanID identify the workflow span of the run's first
	// execution (set when tracing is enabled). A resumed run continues that
	// trace.
	TraceID string `json:"trace_id,omitempty"`
	SpanID  string `json:"span_id,omitempty"`
	mu      sync.RWMutex
	engine  *Engine
}

// Status represents workflow execution status.
type Status string

const (
	StatusPending          Status = "pending"
	StatusRunning          Status = "running"
	StatusPaused           Status = "paused"
	StatusAwaitingSignal   Status = "awaiting_signal"
	StatusAwaitingApproval Status = "awaiting_approval"
	StatusCompleted        Status = "completed"
	StatusFailed           Status = "failed"
	// StatusCompensating is a transient status while saga compensations run.
	// A run never ends in it: it moves to StatusCompensated (all compensations
	// succeeded) or StatusFailed (at least one compensation failed).
	StatusCompensating Status = "compensating"
	// StatusCompensated is the terminal status of a failed run whose
	// compensations all ran successfully.
	StatusCompensated Status = "compensated"
)

// IsTerminal reports whether s is a final status (completed, failed or compensated).
func (s Status) IsTerminal() bool {
	switch s {
	case StatusCompleted, StatusFailed, StatusCompensated:
		return true
	}
	return false
}

// Compensation represents a compensation action for the saga pattern.
//
// Only StepName is persisted. Handler is a Go func and is rebuilt from the
// workflow definition (the Compensate handler of the action step with the
// same name) when a persisted run is resumed.
type Compensation struct {
	StepName string                                        `json:"step_name"`
	Handler  func(ctx context.Context, state *State) error `json:"-"`
}

func (s *State) ensureMapsLocked() {
	if s.Data == nil {
		s.Data = make(map[string]any)
	}
	if s.StepResults == nil {
		s.StepResults = make(map[string]any)
	}
	if s.Checkpoints == nil {
		s.Checkpoints = make(map[string]int)
	}
}

// Get returns the value stored under key in Data. Safe for concurrent use.
func (s *State) Get(key string) (any, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.Data[key]
	return v, ok
}

// Value returns the value stored under key in Data, or nil. Safe for concurrent use.
func (s *State) Value(key string) any {
	v, _ := s.Get(key)
	return v
}

// Set stores value under key in Data. Safe for concurrent use.
func (s *State) Set(key string, value any) {
	s.mu.Lock()
	s.ensureMapsLocked()
	s.Data[key] = value
	s.mu.Unlock()
}

// Delete removes key from Data. Safe for concurrent use.
func (s *State) Delete(key string) {
	s.mu.Lock()
	delete(s.Data, key)
	s.mu.Unlock()
}

// Update runs fn with exclusive access to Data, for atomic read-modify-write
// sequences (for example incrementing a counter from parallel branches). fn
// must not call other State methods.
func (s *State) Update(fn func(data map[string]any)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureMapsLocked()
	fn(s.Data)
}

// GetResult returns the stored result of the named step. Safe for concurrent use.
func (s *State) GetResult(step string) (any, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.StepResults[step]
	return v, ok
}

// SetResult stores a step result. Safe for concurrent use.
func (s *State) SetResult(step string, value any) {
	s.mu.Lock()
	s.ensureMapsLocked()
	s.StepResults[step] = value
	s.mu.Unlock()
}

// DataCopy returns a shallow copy of Data. Safe for concurrent use.
func (s *State) DataCopy() map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return copyAnyMap(s.Data)
}

// ResultsCopy returns a shallow copy of StepResults. Safe for concurrent use.
func (s *State) ResultsCopy() map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return copyAnyMap(s.StepResults)
}

// GetStatus returns the current status. Safe for concurrent use.
func (s *State) GetStatus() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.Status
}

func (s *State) setStatus(st Status) {
	s.mu.Lock()
	s.Status = st
	s.mu.Unlock()
}

// AddError appends a message to Errors. Safe for concurrent use.
func (s *State) AddError(msg string) {
	s.mu.Lock()
	s.Errors = append(s.Errors, msg)
	s.mu.Unlock()
}

// StateSnapshot is a race-free copy of workflow execution state.
type StateSnapshot struct {
	ID            string         `json:"id"`
	WorkflowID    string         `json:"workflow_id"`
	WorkflowName  string         `json:"workflow_name,omitempty"`
	CurrentStep   int            `json:"current_step"`
	Status        Status         `json:"status"`
	Data          map[string]any `json:"data"`
	StepResults   map[string]any `json:"step_results"`
	Checkpoints   map[string]int `json:"checkpoints"`
	Errors        []string       `json:"errors"`
	StartedAt     time.Time      `json:"started_at"`
	CompletedAt   time.Time      `json:"completed_at,omitempty"`
	Compensations []Compensation `json:"compensations,omitempty"`
	TraceID       string         `json:"trace_id,omitempty"`
	SpanID        string         `json:"span_id,omitempty"`
}

// Snapshot returns a thread-safe copy of the workflow state.
func (s *State) Snapshot() StateSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return StateSnapshot{
		ID:            s.ID,
		WorkflowID:    s.WorkflowID,
		WorkflowName:  s.WorkflowName,
		CurrentStep:   s.CurrentStep,
		Status:        s.Status,
		Data:          copyAnyMap(s.Data),
		StepResults:   copyAnyMap(s.StepResults),
		Checkpoints:   copyIntMap(s.Checkpoints),
		Errors:        append([]string(nil), s.Errors...),
		StartedAt:     s.StartedAt,
		CompletedAt:   s.CompletedAt,
		Compensations: append([]Compensation(nil), s.Compensations...),
		TraceID:       s.TraceID,
		SpanID:        s.SpanID,
	}
}

func stateFromSnapshot(snap *StateSnapshot) *State {
	st := &State{
		ID:            snap.ID,
		WorkflowID:    snap.WorkflowID,
		WorkflowName:  snap.WorkflowName,
		CurrentStep:   snap.CurrentStep,
		Status:        snap.Status,
		Data:          snap.Data,
		StepResults:   snap.StepResults,
		Checkpoints:   snap.Checkpoints,
		Errors:        snap.Errors,
		StartedAt:     snap.StartedAt,
		CompletedAt:   snap.CompletedAt,
		Compensations: snap.Compensations,
		TraceID:       snap.TraceID,
		SpanID:        snap.SpanID,
	}
	st.ensureMapsLocked()
	return st
}

func copyAnyMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func copyIntMap(src map[string]int) map[string]int {
	if src == nil {
		return nil
	}
	dst := make(map[string]int, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}
