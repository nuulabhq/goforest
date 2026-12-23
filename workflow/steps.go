package workflow

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/trace"
)

// Step is the interface for all workflow steps.
type Step interface {
	Execute(ctx context.Context, state *State) error
	Name() string
	Type() StepType
}

// StepType identifies the kind of step.
type StepType string

const (
	StepTypeAction      StepType = "action"
	StepTypeCondition   StepType = "condition"
	StepTypeLoop        StepType = "loop"
	StepTypeParallel    StepType = "parallel"
	StepTypeAwait       StepType = "await"
	StepTypeSleep       StepType = "sleep"
	StepTypeSubWorkflow StepType = "subworkflow"
	StepTypeCheckpoint  StepType = "checkpoint"
)

// stepContainer is implemented by steps that contain nested steps. It lets the
// engine find nested action steps (for example to rebuild compensations).
type stepContainer interface {
	childSteps() []Step
}

// ============ Action Step ============

// ActionHandler is a step handler function.
type ActionHandler func(ctx context.Context, state *State) (any, error)

// ActionStep is a simple action step.
type ActionStep struct {
	name         string
	handler      ActionHandler
	retryPolicy  *RetryPolicy
	compensation func(ctx context.Context, state *State) error
	timeout      time.Duration
}

// Action creates a standalone action step, for use inside If, Loop and
// Parallel blocks. It supports the same options as Builder.Step.
func Action(name string, handler ActionHandler) *ActionStep {
	return &ActionStep{name: name, handler: handler}
}

// Retry sets the retry policy.
func (s *ActionStep) Retry(policy *RetryPolicy) *ActionStep {
	s.retryPolicy = policy
	return s
}

// Compensate sets the saga compensation handler.
func (s *ActionStep) Compensate(handler func(ctx context.Context, state *State) error) *ActionStep {
	s.compensation = handler
	return s
}

// Timeout sets the step timeout (covering all retry attempts).
func (s *ActionStep) Timeout(d time.Duration) *ActionStep {
	s.timeout = d
	return s
}

func (s *ActionStep) Name() string   { return s.name }
func (s *ActionStep) Type() StepType { return StepTypeAction }

func (s *ActionStep) Execute(ctx context.Context, state *State) error {
	if s.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.timeout)
		defer cancel()
	}

	var result any
	var err error

	if s.retryPolicy != nil {
		result, err = s.retryPolicy.Execute(ctx, func() (any, error) {
			return s.handler(ctx, state)
		})
	} else {
		result, err = s.handler(ctx, state)
	}

	if err != nil {
		return err
	}
	trace.FromContext(ctx).SetOutput(result)

	state.mu.Lock()
	state.ensureMapsLocked()
	state.StepResults[s.name] = result
	if s.compensation != nil {
		state.Compensations = append(state.Compensations, Compensation{
			StepName: s.name,
			Handler:  s.compensation,
		})
	}
	state.mu.Unlock()

	return nil
}

// ============ Condition Step ============

// Condition is a predicate function. Use the State accessors (Get, GetResult)
// inside conditions that may run concurrently with parallel branches.
type Condition func(state *State) bool

// ConditionStep implements conditional branching.
type ConditionStep struct {
	name      string
	condition Condition
	thenSteps []Step
	elseSteps []Step
	elifConds []Condition
	elifSteps [][]Step
}

// If creates a standalone conditional step. Chain Then, ElseIf and Else.
func If(name string, condition Condition) *ConditionStep {
	return &ConditionStep{name: name, condition: condition}
}

// Then sets the true branch.
func (s *ConditionStep) Then(steps ...Step) *ConditionStep {
	s.thenSteps = steps
	return s
}

// ElseIf adds an else-if branch.
func (s *ConditionStep) ElseIf(condition Condition, steps ...Step) *ConditionStep {
	s.elifConds = append(s.elifConds, condition)
	s.elifSteps = append(s.elifSteps, steps)
	return s
}

// Else sets the false branch.
func (s *ConditionStep) Else(steps ...Step) *ConditionStep {
	s.elseSteps = steps
	return s
}

func (s *ConditionStep) Name() string   { return s.name }
func (s *ConditionStep) Type() StepType { return StepTypeCondition }

func (s *ConditionStep) childSteps() []Step {
	all := append([]Step(nil), s.thenSteps...)
	for _, b := range s.elifSteps {
		all = append(all, b...)
	}
	return append(all, s.elseSteps...)
}

func (s *ConditionStep) Execute(ctx context.Context, state *State) error {
	var stepsToRun []Step
	matched := false
	branch := "then"

	if s.condition(state) {
		stepsToRun = s.thenSteps
		matched = true
	} else {
		for i, cond := range s.elifConds {
			if cond(state) {
				stepsToRun = s.elifSteps[i]
				matched = true
				branch = fmt.Sprintf("elif[%d]", i)
				break
			}
		}
		if !matched {
			stepsToRun = s.elseSteps
			branch = "else"
		}
	}
	trace.FromContext(ctx).SetAttr("branch", branch)

	for _, step := range stepsToRun {
		if err := runStep(ctx, step, state, -1); err != nil {
			return err
		}
	}
	return nil
}

// ============ Loop Step ============

// LoopStep implements loops.
type LoopStep struct {
	name           string
	steps          []Step
	forEachKey     string
	whileCondition Condition
	maxIterations  int
	breakCondition Condition
}

// Loop creates a standalone loop step. Chain ForEach or While, Do, and the
// optional MaxIterations and BreakWhen.
func Loop(name string) *LoopStep {
	return &LoopStep{name: name}
}

// ForEach iterates over the []any stored in Data[key].
func (s *LoopStep) ForEach(key string) *LoopStep {
	s.forEachKey = key
	return s
}

// While loops while condition is true.
func (s *LoopStep) While(condition Condition) *LoopStep {
	s.whileCondition = condition
	return s
}

// MaxIterations limits iterations.
func (s *LoopStep) MaxIterations(n int) *LoopStep {
	s.maxIterations = n
	return s
}

// BreakWhen sets the break condition, checked after each iteration.
func (s *LoopStep) BreakWhen(condition Condition) *LoopStep {
	s.breakCondition = condition
	return s
}

// Do sets the loop body.
func (s *LoopStep) Do(steps ...Step) *LoopStep {
	s.steps = steps
	return s
}

func (s *LoopStep) Name() string       { return s.name }
func (s *LoopStep) Type() StepType     { return StepTypeLoop }
func (s *LoopStep) childSteps() []Step { return s.steps }

func (s *LoopStep) Execute(ctx context.Context, state *State) error {
	iteration := 0
	defer func() { trace.FromContext(ctx).SetAttr("iterations", iteration) }()

	if s.forEachKey != "" {
		rawItems, _ := state.Get(s.forEachKey)
		items, ok := rawItems.([]any)
		if !ok {
			return fmt.Errorf("forEach key '%s' is not an array", s.forEachKey)
		}

		for i, item := range items {
			if s.maxIterations > 0 && iteration >= s.maxIterations {
				break
			}
			if err := ctx.Err(); err != nil {
				return err
			}

			state.Update(func(d map[string]any) {
				d["_index"] = i
				d["_item"] = item
			})

			for _, step := range s.steps {
				if err := runStep(ctx, step, state, -1); err != nil {
					return err
				}
			}

			if s.breakCondition != nil && s.breakCondition(state) {
				break
			}
			iteration++
		}
		return nil
	}

	for {
		if s.maxIterations > 0 && iteration >= s.maxIterations {
			break
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.whileCondition != nil && !s.whileCondition(state) {
			break
		}

		state.Set("_iteration", iteration)

		for _, step := range s.steps {
			if err := runStep(ctx, step, state, -1); err != nil {
				return err
			}
		}

		if s.breakCondition != nil && s.breakCondition(state) {
			break
		}
		iteration++
	}

	return nil
}

// ============ Parallel Step ============

// WaitStrategy defines how to wait for parallel steps.
type WaitStrategy int

const (
	WaitAll WaitStrategy = iota
	WaitAny
	WaitCount
)

// ParallelStep executes steps in parallel. Branches share the run's State:
// use the State accessors (Get, Set, Update, SetResult) in branch handlers.
// The step always waits for every branch goroutine to return before it
// returns; with WaitAny and WaitCount the remaining branches are cancelled
// (via their context) once the strategy is satisfied.
type ParallelStep struct {
	name         string
	steps        []Step
	waitStrategy WaitStrategy
	waitCount    int
}

// Parallel creates a standalone parallel step.
func Parallel(name string, steps ...Step) *ParallelStep {
	return &ParallelStep{name: name, steps: steps}
}

// WaitFor sets the wait strategy.
func (s *ParallelStep) WaitFor(strategy WaitStrategy) *ParallelStep {
	s.waitStrategy = strategy
	return s
}

// WaitForCount continues once n branches have succeeded (n ≤ 0 behaves like WaitAll).
func (s *ParallelStep) WaitForCount(n int) *ParallelStep {
	s.waitStrategy = WaitCount
	s.waitCount = n
	return s
}

func (s *ParallelStep) Name() string       { return s.name }
func (s *ParallelStep) Type() StepType     { return StepTypeParallel }
func (s *ParallelStep) childSteps() []Step { return s.steps }

type branchResult struct {
	name string
	err  error
}

func (s *ParallelStep) Execute(ctx context.Context, state *State) error {
	if len(s.steps) == 0 {
		return nil
	}

	results := make(chan branchResult, len(s.steps))

	branchCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	// Never return while a branch goroutine may still touch the state.
	defer func() {
		cancel()
		wg.Wait()
	}()

	for _, step := range s.steps {
		wg.Add(1)
		go func(st Step) {
			defer wg.Done()
			err := runStep(branchCtx, st, state, -1)
			results <- branchResult{st.Name(), err}
		}(step)
	}

	completed, succeeded := 0, 0
	var firstError error

	for completed < len(s.steps) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case result := <-results:
			completed++
			if result.err != nil {
				if firstError == nil {
					firstError = fmt.Errorf("branch '%s': %w", result.name, result.err)
				}
			} else {
				succeeded++
			}

			switch s.waitStrategy {
			case WaitAny:
				if result.err == nil {
					return nil
				}
			case WaitCount:
				if s.waitCount > 0 && succeeded >= s.waitCount {
					return nil
				}
			}
		}
	}

	return firstError
}

// ============ Await Step ============

// AwaitType defines what to wait for.
type AwaitType int

const (
	AwaitTypeSignal AwaitType = iota
	AwaitTypeApproval
)

// AwaitStep waits for external events (a run-scoped signal or an approval).
type AwaitStep struct {
	name       string
	signalName string
	approvers  []string
	awaitType  AwaitType
	timeout    time.Duration
	onTimeout  string
}

// AwaitSignal creates a standalone step that waits for signalName.
func AwaitSignal(name, signalName string) *AwaitStep {
	return &AwaitStep{name: name, signalName: signalName, awaitType: AwaitTypeSignal}
}

// AwaitApproval creates a standalone step that waits for all approvers.
func AwaitApproval(name string, approvers []string) *AwaitStep {
	return &AwaitStep{name: name, approvers: approvers, awaitType: AwaitTypeApproval}
}

// Timeout sets the await timeout.
func (s *AwaitStep) Timeout(d time.Duration) *AwaitStep {
	s.timeout = d
	return s
}

// OnTimeout sets the action stored in Data["_timeout_action"] on timeout.
func (s *AwaitStep) OnTimeout(action string) *AwaitStep {
	s.onTimeout = action
	return s
}

func (s *AwaitStep) Name() string   { return s.name }
func (s *AwaitStep) Type() StepType { return StepTypeAwait }

func (s *AwaitStep) Execute(ctx context.Context, state *State) error {
	span := trace.FromContext(ctx)
	if s.awaitType == AwaitTypeApproval {
		span.SetAttr("approvers", s.approvers)
		span.AddEvent("await.approval", map[string]any{"approvers": s.approvers, "timeout": s.timeout})
	} else {
		span.SetAttr("signal", s.signalName)
		span.AddEvent("await.signal", map[string]any{"signal": s.signalName, "timeout": s.timeout})
	}

	state.mu.Lock()
	state.ensureMapsLocked()
	if s.awaitType == AwaitTypeApproval {
		state.Status = StatusAwaitingApproval
		state.Data["_awaiting_approvers"] = s.approvers
	} else {
		state.Status = StatusAwaitingSignal
		state.Data["_awaiting_signal"] = s.signalName
	}
	state.mu.Unlock()

	waitCtx := ctx
	if s.timeout > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, s.timeout)
		defer cancel()
	}

	markTimeout := func() {
		name := "await.cancelled"
		if waitCtx.Err() == context.DeadlineExceeded {
			name = "await.timeout"
		}
		span.AddEvent(name, map[string]any{"on_timeout": s.onTimeout})
		if s.onTimeout != "" {
			state.Set("_timeout_action", s.onTimeout)
		}
	}
	resume := func() {
		state.mu.Lock()
		if state.Status == StatusAwaitingApproval || state.Status == StatusAwaitingSignal {
			state.Status = StatusRunning
		}
		state.mu.Unlock()
	}

	if state.engine != nil {
		if s.awaitType == AwaitTypeApproval {
			ch := state.engine.approvals.RequestApproval(state.ID, s.approvers)
			select {
			case <-waitCtx.Done():
				state.engine.approvals.Cancel(state.ID, ch)
				markTimeout()
				return waitCtx.Err()
			case approved := <-ch:
				if !approved {
					span.AddEvent("approval.rejected", nil)
					return NewFatalError("approval rejected")
				}
				span.AddEvent("approval.granted", nil)
				resume()
				return nil
			}
		}

		data, err := state.engine.signals.WaitRun(waitCtx, state.ID, s.signalName)
		if err != nil {
			markTimeout()
			return err
		}
		span.AddEvent("signal.received", map[string]any{"signal": s.signalName})
		span.SetOutput(data)
		state.SetResult(s.name, data)
		resume()
		return nil
	}

	// Standalone fallback (no Engine attached)
	if s.timeout > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.timeout):
			markTimeout()
			return fmt.Errorf("await timed out after %v", s.timeout)
		}
	}

	return nil
}

// ============ Sleep Step ============

// SleepStep pauses execution.
type SleepStep struct {
	name     string
	duration time.Duration
}

// Sleep creates a standalone delay step.
func Sleep(name string, duration time.Duration) *SleepStep {
	return &SleepStep{name: name, duration: duration}
}

func (s *SleepStep) Name() string   { return s.name }
func (s *SleepStep) Type() StepType { return StepTypeSleep }

func (s *SleepStep) Execute(ctx context.Context, state *State) error {
	timer := time.NewTimer(s.duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// ============ SubWorkflow Step ============

// SubWorkflowStep executes a nested workflow on the parent run's engine. The
// child run id is "<parentRunID>-<stepName>", so signals, approvals and
// hooks can target it through the same Engine.
type SubWorkflowStep struct {
	name     string
	workflow *Workflow
	input    map[string]any
}

// SubWorkflow creates a standalone sub-workflow step.
func SubWorkflow(name string, wf *Workflow) *SubWorkflowStep {
	return &SubWorkflowStep{name: name, workflow: wf}
}

// WithInput sets the sub-workflow input.
func (s *SubWorkflowStep) WithInput(input map[string]any) *SubWorkflowStep {
	s.input = input
	return s
}

func (s *SubWorkflowStep) Name() string   { return s.name }
func (s *SubWorkflowStep) Type() StepType { return StepTypeSubWorkflow }

// ChildRunID returns the run id the sub-workflow gets inside parentRunID.
func (s *SubWorkflowStep) ChildRunID(parentRunID string) string {
	return fmt.Sprintf("%s-%s", parentRunID, s.name)
}

func (s *SubWorkflowStep) Execute(ctx context.Context, state *State) error {
	subState := &State{
		ID:           s.ChildRunID(state.ID),
		WorkflowID:   s.workflow.ID,
		WorkflowName: s.workflow.Name,
		Status:       StatusRunning,
		Data:         make(map[string]any),
		StepResults:  make(map[string]any),
		Checkpoints:  make(map[string]int),
		StartedAt:    time.Now(),
	}
	for k, v := range s.input {
		subState.Data[k] = v
	}

	engine := state.engine
	if engine == nil {
		engine = NewEngine(nil)
	}
	trace.FromContext(ctx).SetAttr("child_run_id", subState.ID)
	result, err := engine.ExecuteWithState(ctx, s.workflow, subState)

	if result != nil {
		state.SetResult(s.name, result.ResultsCopy())
	}
	return err
}

// ============ Checkpoint Step ============

// CheckpointStep saves progress for durability.
type CheckpointStep struct {
	name string
}

// Checkpoint creates a standalone checkpoint step.
func Checkpoint(name string) *CheckpointStep {
	return &CheckpointStep{name: name}
}

func (s *CheckpointStep) Name() string   { return s.name }
func (s *CheckpointStep) Type() StepType { return StepTypeCheckpoint }

func (s *CheckpointStep) Execute(ctx context.Context, state *State) error {
	state.mu.Lock()
	state.ensureMapsLocked()
	state.Checkpoints[s.name] = state.CurrentStep
	state.mu.Unlock()
	return nil
}
