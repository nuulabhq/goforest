// Package workflow provides the workflow execution engine.
package workflow

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/trace"
)

var (
	// ErrRunNotFound is returned when no live, finished or persisted run has the given id.
	ErrRunNotFound = errors.New("workflow: run not found")
	// ErrRunNotActive is returned when a run exists but is not executing in
	// this engine (it finished, or it is persisted and has not been resumed).
	ErrRunNotActive = errors.New("workflow: run is not active")
	// ErrRunAlreadyRunning is returned by Resume for a run that is already executing.
	ErrRunAlreadyRunning = errors.New("workflow: run is already running")
	// ErrRunFinished is returned by Resume for a run that completed or was compensated.
	ErrRunFinished = errors.New("workflow: run already finished")
)

// Engine executes workflows.
type Engine struct {
	persistence   *Persistence
	signals       *SignalManager
	approvals     *ApprovalManager
	hooks         *HookManager
	streams       *streamHub
	workflows     map[string]*Workflow
	workflowsByID map[string]*Workflow
	running       map[string]*State
	finished      map[string]*State
	finishedOrder []string // finished run ids, oldest first, for bounded retention
	retainRuns    int
	doneChans     map[string]chan struct{}
	controls      map[string]*runControl
	mu            sync.RWMutex
}

// NewEngine creates a new workflow engine. persistence may be nil; a
// workflow built with Builder.WithPersistence uses its own persistence.
func NewEngine(persistence *Persistence) *Engine {
	return &Engine{
		persistence:   persistence,
		signals:       NewSignalManager(),
		approvals:     NewApprovalManager(),
		hooks:         NewHookManager(),
		streams:       newStreamHub(),
		workflows:     make(map[string]*Workflow),
		workflowsByID: make(map[string]*Workflow),
		running:       make(map[string]*State),
		finished:      make(map[string]*State),
		retainRuns:    DefaultRetainedRuns,
		doneChans:     make(map[string]chan struct{}),
		controls:      make(map[string]*runControl),
	}
}

// DefaultRetainedRuns is how many finished runs an engine keeps in memory for
// GetRun, Snapshot and RunExists. Older finished runs are evicted; with
// persistence configured they can still be loaded from storage.
const DefaultRetainedRuns = 1000

// SetRetainedRuns changes how many finished runs are kept in memory (n <= 0
// keeps DefaultRetainedRuns). Excess runs are evicted immediately.
func (e *Engine) SetRetainedRuns(n int) {
	if n <= 0 {
		n = DefaultRetainedRuns
	}
	e.mu.Lock()
	e.retainRuns = n
	e.evictFinishedLocked()
	e.mu.Unlock()
}

// retainFinishedLocked records a finished run and evicts the oldest beyond
// the retention limit, so long-lived engines don't grow without bound.
// Caller holds e.mu.
func (e *Engine) retainFinishedLocked(state *State) {
	if _, seen := e.finished[state.ID]; !seen {
		e.finishedOrder = append(e.finishedOrder, state.ID)
	}
	e.finished[state.ID] = state
	e.evictFinishedLocked()
}

func (e *Engine) evictFinishedLocked() {
	for len(e.finishedOrder) > e.retainRuns {
		id := e.finishedOrder[0]
		e.finishedOrder = e.finishedOrder[1:]
		if _, live := e.running[id]; live {
			continue // resumed since it finished
		}
		delete(e.finished, id)
		delete(e.doneChans, id)
	}
}

// Register registers a workflow.
func (e *Engine) Register(workflow *Workflow) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if workflow.Name != "" {
		e.workflows[workflow.Name] = workflow
	}
	if workflow.ID != "" {
		e.workflowsByID[workflow.ID] = workflow
	}
}

func (e *Engine) lookupWorkflow(name, id string) (*Workflow, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if name != "" {
		if wf, ok := e.workflows[name]; ok {
			return wf, true
		}
	}
	if id != "" {
		if wf, ok := e.workflowsByID[id]; ok {
			return wf, true
		}
		if wf, ok := e.workflows[id]; ok {
			return wf, true
		}
	}
	return nil, false
}

// persistenceFor returns the workflow's own persistence, else the engine's.
func (e *Engine) persistenceFor(wf *Workflow) *Persistence {
	if wf != nil && wf.persistence != nil {
		return wf.persistence
	}
	return e.persistence
}

// persistences lists every distinct persistence known to the engine: its own
// first, then those of registered workflows.
func (e *Engine) persistences() []*Persistence {
	e.mu.RLock()
	defer e.mu.RUnlock()
	var out []*Persistence
	seen := map[*Persistence]bool{}
	add := func(p *Persistence) {
		if p != nil && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	add(e.persistence)
	for _, wf := range e.workflows {
		add(wf.persistence)
	}
	for _, wf := range e.workflowsByID {
		add(wf.persistence)
	}
	return out
}

func (e *Engine) loadPersisted(ctx context.Context, runID string) (*State, error) {
	ps := e.persistences()
	if len(ps) == 0 {
		return nil, fmt.Errorf("persistence not configured: %w", ErrRunNotFound)
	}
	var firstErr error
	for _, p := range ps {
		st, err := p.Load(ctx, runID)
		if err == nil {
			return st, nil
		}
		if !errors.Is(err, ErrStateNotFound) && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return nil, fmt.Errorf("%w: %s", ErrRunNotFound, runID)
}

// Start begins a workflow execution.
func (e *Engine) Start(ctx context.Context, workflowName string, input map[string]any) (string, error) {
	rh, err := e.StartRun(ctx, workflowName, input)
	if err != nil {
		return "", err
	}
	return rh.ID, nil
}

func newRunState(wf *Workflow, input map[string]any, e *Engine) *State {
	state := &State{
		ID:           nextUniqueID(wf.Name),
		WorkflowID:   wf.ID,
		WorkflowName: wf.Name,
		Status:       StatusRunning,
		Data:         input,
		StepResults:  make(map[string]any),
		Checkpoints:  make(map[string]int),
		StartedAt:    time.Now(),
		engine:       e,
	}
	if input == nil {
		state.Data = make(map[string]any)
	}
	return state
}

// Execute runs a workflow synchronously.
func (e *Engine) Execute(ctx context.Context, workflow *Workflow, input map[string]any) (*State, error) {
	return e.ExecuteWithState(ctx, workflow, newRunState(workflow, input, e))
}

// ExecuteWithState executes with existing state, starting at state.CurrentStep.
//
// The returned error is the run error (if any). If saving the final snapshot
// fails, the error also wraps ErrPersistence (errors.Join), even when the run
// itself completed.
func (e *Engine) ExecuteWithState(ctx context.Context, workflow *Workflow, state *State) (_ *State, err error) {
	state.mu.Lock()
	if state.engine == nil {
		state.engine = e
	}
	state.ensureMapsLocked()
	state.Status = StatusRunning
	state.CompletedAt = time.Time{}
	state.mu.Unlock()
	restoreCompensations(workflow, state)

	e.mu.Lock()
	e.running[state.ID] = state
	delete(e.finished, state.ID)
	if _, ok := e.controls[state.ID]; !ok {
		e.controls[state.ID] = &runControl{}
	}
	e.mu.Unlock()
	e.streams.open(state.ID)

	defer func() {
		e.mu.Lock()
		delete(e.running, state.ID)
		delete(e.controls, state.ID)
		e.retainFinishedLocked(state)
		e.signals.ClearRun(state.ID)
		e.mu.Unlock()
		e.streams.close(state.ID)
	}()

	ctx, span := startRunSpan(ctx, workflow, state)
	defer func() {
		if span != nil {
			snap := state.Snapshot()
			span.SetAttr("status", string(snap.Status))
			span.SetOutput(snap.StepResults)
		}
		span.End(err)
	}()

	persistence := e.persistenceFor(workflow)
	err = e.executeSteps(ctx, workflow, state, persistence)

	state.mu.Lock()
	state.CompletedAt = time.Now()
	hasCompensations := len(state.Compensations) > 0
	if err != nil {
		state.Errors = append(state.Errors, err.Error())
		if hasCompensations {
			state.Status = StatusCompensating
		} else {
			state.Status = StatusFailed
		}
	} else {
		state.Status = StatusCompleted
	}
	state.mu.Unlock()

	// Run compensations (saga pattern) outside the state lock, then settle on
	// a terminal status.
	if err != nil && hasCompensations {
		failures := e.runCompensations(ctx, state)
		event(ctx, "compensated", map[string]any{"failures": failures})
		if failures == 0 {
			state.setStatus(StatusCompensated)
		} else {
			state.setStatus(StatusFailed)
		}
	}

	if persistence != nil {
		if saveErr := persistence.Save(ctx, state); saveErr != nil {
			state.AddError(saveErr.Error())
			err = errors.Join(err, saveErr)
		}
	}

	if workflow.OnComplete != nil {
		workflow.OnComplete(ctx, state)
	}

	return state, err
}

func (e *Engine) executeSteps(ctx context.Context, workflow *Workflow, state *State, persistence *Persistence) error {
	state.mu.RLock()
	startStep := state.CurrentStep
	state.mu.RUnlock()

	for i := startStep; i < len(workflow.Steps); i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := e.waitIfPaused(ctx, state, persistence); err != nil {
			return err
		}

		state.mu.Lock()
		state.CurrentStep = i
		state.mu.Unlock()

		step := workflow.Steps[i]

		// Save checkpoint before executing. A failed save is recorded in
		// state.Errors (prefixed by ErrPersistence's message) and the run
		// continues; the final save error is returned by ExecuteWithState.
		if persistence != nil {
			if err := persistence.Save(ctx, state); err != nil {
				state.AddError(err.Error())
			}
		}

		err := runStep(ctx, step, state, i)
		if err != nil {
			if workflow.OnError != nil {
				if handleErr := workflow.OnError(ctx, state, err); handleErr != nil {
					return handleErr
				}
				event(ctx, "error_handled", map[string]any{trace.AttrStep: step.Name(), trace.AttrError: err.Error()})
				continue // Error was handled
			}
			return fmt.Errorf("step '%s' failed: %w", step.Name(), err)
		}
	}

	return nil
}

// runCompensations runs registered compensations in reverse order and returns
// the number that failed (including ones whose handler could not be found).
func (e *Engine) runCompensations(ctx context.Context, state *State) int {
	state.mu.RLock()
	comps := append([]Compensation(nil), state.Compensations...)
	state.mu.RUnlock()

	failures := 0
	for i := len(comps) - 1; i >= 0; i-- {
		comp := comps[i]
		cctx, span := trace.Start(ctx, trace.KindStep, "compensate "+comp.StepName, trace.WithAttrs(map[string]any{
			trace.AttrRunID: state.ID, trace.AttrStep: comp.StepName, trace.AttrStepType: "compensation",
		}))
		if comp.Handler == nil {
			failures++
			msg := fmt.Sprintf("compensation '%s' failed: handler not found in workflow definition", comp.StepName)
			state.AddError(msg)
			span.EndStatus(trace.StatusError, msg)
			continue
		}
		err := comp.Handler(cctx, state)
		if err != nil {
			failures++
			state.AddError(fmt.Sprintf("compensation '%s' failed: %v", comp.StepName, err))
		}
		span.End(err)
	}
	return failures
}

// findActionStep searches steps (recursively through If, Loop and Parallel)
// for the action step with the given name.
func findActionStep(steps []Step, name string) *ActionStep {
	for _, s := range steps {
		if a, ok := s.(*ActionStep); ok && a.name == name {
			return a
		}
		if c, ok := s.(stepContainer); ok {
			if a := findActionStep(c.childSteps(), name); a != nil {
				return a
			}
		}
	}
	return nil
}

// restoreCompensations rebuilds missing compensation handlers (for example
// after a run was loaded from persistence) from the workflow definition.
func restoreCompensations(wf *Workflow, state *State) {
	if wf == nil {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	for i := range state.Compensations {
		if state.Compensations[i].Handler != nil {
			continue
		}
		if a := findActionStep(wf.Steps, state.Compensations[i].StepName); a != nil && a.compensation != nil {
			state.Compensations[i].Handler = a.compensation
		}
	}
}

// ============ Launching, resuming, pausing ============

func (e *Engine) launch(ctx context.Context, wf *Workflow, state *State) (*RunHandle, error) {
	done := make(chan struct{})
	e.mu.Lock()
	if _, busy := e.running[state.ID]; busy {
		e.mu.Unlock()
		return nil, fmt.Errorf("%w: %s", ErrRunAlreadyRunning, state.ID)
	}
	e.running[state.ID] = state
	delete(e.finished, state.ID)
	e.doneChans[state.ID] = done
	e.controls[state.ID] = &runControl{}
	e.mu.Unlock()
	e.streams.open(state.ID)

	go func() {
		defer close(done)
		_, _ = e.ExecuteWithState(ctx, wf, state)
	}()

	return &RunHandle{ID: state.ID, engine: e, done: done}, nil
}

// Resume continues a run.
//
//   - A live run paused with Pause is unpaused (same as Unpause).
//   - A live run that is not paused returns ErrRunAlreadyRunning.
//   - Otherwise the run is loaded from persistence (the engine's, or that of
//     any registered workflow built WithPersistence) and re-executed from its
//     saved step in the background. GetRun(runID).Wait / Done track it.
//     Completed and compensated runs return ErrRunFinished; failed runs are
//     retried from the step that failed.
func (e *Engine) Resume(ctx context.Context, stateID string) error {
	_, err := e.ResumeRun(ctx, stateID)
	return err
}

// ResumeRun is Resume returning the run's handle.
func (e *Engine) ResumeRun(ctx context.Context, stateID string) (*RunHandle, error) {
	if e.IsLive(stateID) {
		if e.IsPaused(stateID) {
			if err := e.Unpause(stateID); err != nil {
				return nil, err
			}
			return e.GetRun(stateID), nil
		}
		return nil, fmt.Errorf("%w: %s", ErrRunAlreadyRunning, stateID)
	}

	state, err := e.loadPersisted(ctx, stateID)
	if err != nil {
		return nil, fmt.Errorf("failed to load state: %w", err)
	}
	if state.Status == StatusCompleted || state.Status == StatusCompensated {
		return nil, fmt.Errorf("%w: %s (%s)", ErrRunFinished, stateID, state.Status)
	}
	return e.resumeLoaded(ctx, state, -1)
}

func (e *Engine) resumeLoaded(ctx context.Context, state *State, step int) (*RunHandle, error) {
	wf, ok := e.lookupWorkflow(state.WorkflowName, state.WorkflowID)
	if !ok {
		return nil, fmt.Errorf("workflow not found: %s", state.WorkflowID)
	}
	state.mu.Lock()
	state.engine = e
	if step >= 0 {
		state.CurrentStep = step
	}
	state.Status = StatusRunning
	state.CompletedAt = time.Time{}
	state.mu.Unlock()
	restoreCompensations(wf, state)
	return e.launch(ctx, wf, state)
}

// ResumeFromCheckpoint resumes a persisted run from a checkpoint.
func (e *Engine) ResumeFromCheckpoint(ctx context.Context, stateID, checkpoint string) error {
	if e.IsLive(stateID) {
		return fmt.Errorf("%w: %s", ErrRunAlreadyRunning, stateID)
	}
	state, err := e.loadPersisted(ctx, stateID)
	if err != nil {
		return err
	}

	state.mu.RLock()
	stepIndex, ok := state.Checkpoints[checkpoint]
	state.mu.RUnlock()
	if !ok {
		return fmt.Errorf("checkpoint not found: %s", checkpoint)
	}

	_, err = e.resumeLoaded(ctx, state, stepIndex)
	return err
}

// runControl holds the cooperative pause flag of a live run.
type runControl struct {
	mu     sync.Mutex
	paused bool
	wake   chan struct{} // closed by Unpause
}

func (e *Engine) control(runID string) (*runControl, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	c, ok := e.controls[runID]
	return c, ok
}

// Pause asks a live run to pause. The engine checks the flag between steps:
// the current step finishes, then the run's status becomes "paused" (and is
// saved, if persistence is configured) until Unpause or Resume is called or
// the run's context ends. Pausing an already paused run is a no-op. Returns
// ErrRunNotFound / ErrRunNotActive when the run is not executing in this engine.
func (e *Engine) Pause(runID string) error {
	c, ok := e.control(runID)
	if !ok {
		return e.notLiveError(runID)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.paused {
		c.paused = true
		c.wake = make(chan struct{})
	}
	return nil
}

// Unpause lets a paused live run continue. Unpausing a run that is not paused
// is a no-op. Returns ErrRunNotFound / ErrRunNotActive when the run is not
// executing in this engine.
func (e *Engine) Unpause(runID string) error {
	c, ok := e.control(runID)
	if !ok {
		return e.notLiveError(runID)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.paused {
		c.paused = false
		close(c.wake)
	}
	return nil
}

// IsPaused reports whether Pause was requested for a live run (and not yet undone).
func (e *Engine) IsPaused(runID string) bool {
	c, ok := e.control(runID)
	if !ok {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.paused
}

func (e *Engine) waitIfPaused(ctx context.Context, state *State, persistence *Persistence) error {
	c, ok := e.control(state.ID)
	if !ok {
		return nil
	}
	c.mu.Lock()
	paused, wake := c.paused, c.wake
	c.mu.Unlock()
	if !paused {
		return nil
	}

	state.setStatus(StatusPaused)
	event(ctx, "paused", nil)
	if persistence != nil {
		if err := persistence.Save(ctx, state); err != nil {
			state.AddError(err.Error())
		}
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-wake:
	}
	event(ctx, "unpaused", nil)
	state.setStatus(StatusRunning)
	return nil
}

// IsLive reports whether the run is currently executing in this engine.
func (e *Engine) IsLive(runID string) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	_, ok := e.running[runID]
	return ok
}

// RunExists reports whether runID is a live or finished run of this engine,
// or has a persisted snapshot. Use it to 404 unknown runs immediately.
func (e *Engine) RunExists(ctx context.Context, runID string) bool {
	e.mu.RLock()
	_, live := e.running[runID]
	_, done := e.finished[runID]
	e.mu.RUnlock()
	if live || done {
		return true
	}
	for _, p := range e.persistences() {
		if ok, err := p.Exists(ctx, runID); err == nil && ok {
			return true
		}
	}
	return false
}

// LookupRun returns a handle for an existing run, or an error wrapping ErrRunNotFound.
func (e *Engine) LookupRun(ctx context.Context, runID string) (*RunHandle, error) {
	if !e.RunExists(ctx, runID) {
		return nil, fmt.Errorf("%w: %s", ErrRunNotFound, runID)
	}
	return e.GetRun(runID), nil
}

func (e *Engine) notLiveError(runID string) error {
	if e.RunExists(context.Background(), runID) {
		return fmt.Errorf("%w: %s", ErrRunNotActive, runID)
	}
	return fmt.Errorf("%w: %s", ErrRunNotFound, runID)
}

// ============ Signals and approvals ============

// SendSignal broadcasts a signal by name to every await step (in any run)
// that is waiting on signalName right now. It is not buffered: runs that
// reach the await step later do not receive it. Prefer SendSignalTo, which
// targets one run and buffers.
func (e *Engine) SendSignal(ctx context.Context, signalName string, data any) {
	event(ctx, "signal.broadcast", map[string]any{"signal": signalName})
	e.signals.Send(signalName, data)
}

// SendSignalTo delivers a signal to one live run. If the run is waiting on
// signalName, the await step resumes with data as its result; otherwise the
// signal is buffered (FIFO, up to MaxBufferedSignals per run and name) and
// consumed by the run's next await on that name. Buffered signals are
// discarded when the run ends.
//
// Errors: ErrRunNotFound (unknown run), ErrRunNotActive (run finished or not
// resumed in this engine), ErrSignalBufferFull.
func (e *Engine) SendSignalTo(ctx context.Context, runID, signalName string, data any) error {
	e.mu.RLock()
	_, live := e.running[runID]
	var err error
	if live {
		err = e.signals.SendTo(runID, signalName, data)
	}
	e.mu.RUnlock()
	if !live {
		return e.notLiveError(runID)
	}
	event(ctx, "signal.sent", map[string]any{trace.AttrRunID: runID, "signal": signalName, "delivered": err == nil})
	return err
}

// Approve sends approval for a workflow.
func (e *Engine) Approve(ctx context.Context, stateID string, approver string) error {
	err := e.approvals.Approve(stateID, approver)
	event(ctx, "approval.approve", map[string]any{trace.AttrRunID: stateID, "approver": approver, "ok": err == nil})
	return err
}

// Reject rejects a workflow approval.
func (e *Engine) Reject(ctx context.Context, stateID string, approver, reason string) error {
	err := e.approvals.Reject(stateID, approver, reason)
	event(ctx, "approval.reject", map[string]any{trace.AttrRunID: stateID, "approver": approver, "reason": reason, "ok": err == nil})
	return err
}

// GetState returns the live state of a running workflow.
func (e *Engine) GetState(stateID string) (*State, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	state, ok := e.running[stateID]
	return state, ok
}

// ============ Signal Manager ============

// MaxBufferedSignals caps how many undelivered signals are buffered per run
// and signal name by SendSignalTo.
const MaxBufferedSignals = 64

// ErrSignalBufferFull is returned by SendSignalTo when the buffer is full.
var ErrSignalBufferFull = errors.New("workflow: signal buffer full")

type signalKey struct{ run, name string }

// SignalManager handles workflow signals: name-wide broadcast (Wait/Send) and
// run-scoped, buffered delivery (WaitRun/SendTo).
type SignalManager struct {
	waiters    map[string][]chan any
	runWaiters map[signalKey][]chan any
	pending    map[signalKey][]any
	mu         sync.Mutex
}

// NewSignalManager creates a signal manager.
func NewSignalManager() *SignalManager {
	return &SignalManager{
		waiters:    make(map[string][]chan any),
		runWaiters: make(map[signalKey][]chan any),
		pending:    make(map[signalKey][]any),
	}
}

func removeChan(list []chan any, ch chan any) ([]chan any, bool) {
	for i, w := range list {
		if w == ch {
			return append(list[:i:i], list[i+1:]...), true
		}
	}
	return list, false
}

// Wait waits for a broadcast signal (not tied to a run).
func (sm *SignalManager) Wait(ctx context.Context, signalName string) (any, error) {
	ch := make(chan any, 1)

	sm.mu.Lock()
	sm.waiters[signalName] = append(sm.waiters[signalName], ch)
	sm.mu.Unlock()

	select {
	case <-ctx.Done():
		sm.mu.Lock()
		var removed bool
		sm.waiters[signalName], removed = removeChan(sm.waiters[signalName], ch)
		if len(sm.waiters[signalName]) == 0 {
			delete(sm.waiters, signalName)
		}
		sm.mu.Unlock()
		if !removed {
			// A sender took the waiter concurrently; the value is in ch.
			return <-ch, nil
		}
		return nil, ctx.Err()
	case data := <-ch:
		return data, nil
	}
}

// WaitRun waits for signalName addressed to runID, or any broadcast of
// signalName. A signal buffered for the run by SendTo is consumed immediately.
func (sm *SignalManager) WaitRun(ctx context.Context, runID, signalName string) (any, error) {
	key := signalKey{runID, signalName}
	sm.mu.Lock()
	if q := sm.pending[key]; len(q) > 0 {
		data := q[0]
		if len(q) == 1 {
			delete(sm.pending, key)
		} else {
			sm.pending[key] = q[1:]
		}
		sm.mu.Unlock()
		return data, nil
	}
	ch := make(chan any, 1)
	sm.runWaiters[key] = append(sm.runWaiters[key], ch)
	sm.mu.Unlock()

	select {
	case <-ctx.Done():
		sm.mu.Lock()
		var removed bool
		sm.runWaiters[key], removed = removeChan(sm.runWaiters[key], ch)
		if len(sm.runWaiters[key]) == 0 {
			delete(sm.runWaiters, key)
		}
		sm.mu.Unlock()
		if !removed {
			return <-ch, nil
		}
		return nil, ctx.Err()
	case data := <-ch:
		return data, nil
	}
}

// Send broadcasts a signal to every current waiter on signalName (Wait and
// WaitRun waiters of all runs). Nothing is buffered.
func (sm *SignalManager) Send(signalName string, data any) {
	sm.mu.Lock()
	targets := sm.waiters[signalName]
	delete(sm.waiters, signalName)
	for key, ws := range sm.runWaiters {
		if key.name == signalName {
			targets = append(targets, ws...)
			delete(sm.runWaiters, key)
		}
	}
	sm.mu.Unlock()

	for _, ch := range targets {
		ch <- data // buffered (cap 1) and removed from the lists: never blocks
	}
}

// SendTo delivers a signal to the first waiter of runID on signalName, or
// buffers it (up to MaxBufferedSignals) until the run waits.
func (sm *SignalManager) SendTo(runID, signalName string, data any) error {
	key := signalKey{runID, signalName}
	sm.mu.Lock()
	if ws := sm.runWaiters[key]; len(ws) > 0 {
		ch := ws[0]
		if len(ws) == 1 {
			delete(sm.runWaiters, key)
		} else {
			sm.runWaiters[key] = ws[1:]
		}
		sm.mu.Unlock()
		ch <- data
		return nil
	}
	defer sm.mu.Unlock()
	if len(sm.pending[key]) >= MaxBufferedSignals {
		return fmt.Errorf("%w: run %s signal %q", ErrSignalBufferFull, runID, signalName)
	}
	sm.pending[key] = append(sm.pending[key], data)
	return nil
}

// ClearRun drops signals buffered for runID.
func (sm *SignalManager) ClearRun(runID string) {
	sm.mu.Lock()
	for key := range sm.pending {
		if key.run == runID {
			delete(sm.pending, key)
		}
	}
	sm.mu.Unlock()
}

// ============ Approval Manager ============

// ApprovalManager handles human approvals.
type ApprovalManager struct {
	pending map[string]*ApprovalRequest
	mu      sync.RWMutex
}

// ApprovalRequest represents a pending approval.
type ApprovalRequest struct {
	StateID    string
	Approvers  []string
	Approved   map[string]bool
	Rejected   bool
	Reason     string
	ResponseCh chan bool
}

// NewApprovalManager creates an approval manager.
func NewApprovalManager() *ApprovalManager {
	return &ApprovalManager{
		pending: make(map[string]*ApprovalRequest),
	}
}

// RequestApproval creates an approval request.
func (am *ApprovalManager) RequestApproval(stateID string, approvers []string) chan bool {
	ch := make(chan bool, 1)

	am.mu.Lock()
	am.pending[stateID] = &ApprovalRequest{
		StateID:    stateID,
		Approvers:  approvers,
		Approved:   make(map[string]bool),
		ResponseCh: ch,
	}
	am.mu.Unlock()

	return ch
}

// Cancel removes the pending request for stateID if it is still the one
// identified by ch (for example after the await step timed out).
func (am *ApprovalManager) Cancel(stateID string, ch chan bool) {
	am.mu.Lock()
	if req, ok := am.pending[stateID]; ok && req.ResponseCh == ch {
		delete(am.pending, stateID)
	}
	am.mu.Unlock()
}

// Approve approves a request.
func (am *ApprovalManager) Approve(stateID, approver string) error {
	am.mu.Lock()
	defer am.mu.Unlock()

	req, ok := am.pending[stateID]
	if !ok {
		return fmt.Errorf("no pending approval for %s", stateID)
	}

	req.Approved[approver] = true

	allApproved := true
	for _, a := range req.Approvers {
		if !req.Approved[a] {
			allApproved = false
			break
		}
	}

	if allApproved {
		req.ResponseCh <- true
		delete(am.pending, stateID)
	}

	return nil
}

// Reject rejects a request.
func (am *ApprovalManager) Reject(stateID, approver, reason string) error {
	am.mu.Lock()
	defer am.mu.Unlock()

	req, ok := am.pending[stateID]
	if !ok {
		return fmt.Errorf("no pending approval for %s", stateID)
	}

	req.Rejected = true
	req.Reason = reason
	req.ResponseCh <- false
	delete(am.pending, stateID)

	return nil
}

// GetPending returns pending approvals.
func (am *ApprovalManager) GetPending() []*ApprovalRequest {
	am.mu.RLock()
	defer am.mu.RUnlock()

	requests := make([]*ApprovalRequest, 0, len(am.pending))
	for _, req := range am.pending {
		requests = append(requests, req)
	}
	return requests
}
