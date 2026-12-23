// Package workflow provides an advanced workflow engine with dynamic features.
package workflow

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/nuulabhq/goforest/trace"
)

var idCounter uint64

func nextUniqueID(prefix string) string {
	seq := atomic.AddUint64(&idCounter, 1)
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), seq)
}

// Workflow represents a workflow definition.
type Workflow struct {
	ID          string
	Name        string
	Version     string
	Steps       []Step
	OnError     ErrorHandler
	OnComplete  CompleteHandler
	persistence *Persistence
}

// Persistence returns the persistence set with Builder.WithPersistence, or nil.
func (w *Workflow) Persistence() *Persistence { return w.persistence }

// ErrorHandler handles workflow errors.
type ErrorHandler func(ctx context.Context, state *State, err error) error

// CompleteHandler is called on workflow completion.
type CompleteHandler func(ctx context.Context, state *State)

// New creates a new workflow builder.
func New(name string) *Builder {
	return &Builder{
		workflow: &Workflow{
			ID:      nextUniqueID(name),
			Name:    name,
			Version: "1.0.0",
			Steps:   make([]Step, 0),
		},
	}
}

// Builder provides fluent API for building workflows.
type Builder struct {
	workflow *Workflow
}

// Version sets the workflow version.
func (b *Builder) Version(v string) *Builder {
	b.workflow.Version = v
	return b
}

// OnError sets the error handler.
func (b *Builder) OnError(handler ErrorHandler) *Builder {
	b.workflow.OnError = handler
	return b
}

// OnComplete sets the completion handler.
func (b *Builder) OnComplete(handler CompleteHandler) *Builder {
	b.workflow.OnComplete = handler
	return b
}

// WithPersistence enables durable execution for runs of this workflow. It
// takes precedence over the Engine's persistence for those runs.
func (b *Builder) WithPersistence(p *Persistence) *Builder {
	b.workflow.persistence = p
	return b
}

// Add appends any Step (for example one built with Action, If, Loop or Parallel).
func (b *Builder) Add(steps ...Step) *Builder {
	b.workflow.Steps = append(b.workflow.Steps, steps...)
	return b
}

// Step adds an action step.
func (b *Builder) Step(name string, handler ActionHandler) *ActionBuilder {
	step := Action(name, handler)
	b.workflow.Steps = append(b.workflow.Steps, step)
	return &ActionBuilder{builder: b, step: step}
}

// If adds a conditional step.
func (b *Builder) If(name string, condition Condition) *ConditionBuilder {
	step := If(name, condition)
	b.workflow.Steps = append(b.workflow.Steps, step)
	return &ConditionBuilder{builder: b, step: step}
}

// Loop adds a loop step.
func (b *Builder) Loop(name string) *LoopBuilder {
	step := Loop(name)
	b.workflow.Steps = append(b.workflow.Steps, step)
	return &LoopBuilder{builder: b, step: step}
}

// Parallel adds parallel execution.
func (b *Builder) Parallel(name string, steps ...Step) *ParallelBuilder {
	step := Parallel(name, steps...)
	b.workflow.Steps = append(b.workflow.Steps, step)
	return &ParallelBuilder{builder: b, step: step}
}

// AwaitSignal adds a signal await step.
func (b *Builder) AwaitSignal(name, signalName string) *AwaitBuilder {
	step := AwaitSignal(name, signalName)
	b.workflow.Steps = append(b.workflow.Steps, step)
	return &AwaitBuilder{builder: b, step: step}
}

// AwaitApproval adds a human approval step.
func (b *Builder) AwaitApproval(name string, approvers []string) *AwaitBuilder {
	step := AwaitApproval(name, approvers)
	b.workflow.Steps = append(b.workflow.Steps, step)
	return &AwaitBuilder{builder: b, step: step}
}

// Sleep adds a delay step.
func (b *Builder) Sleep(name string, duration time.Duration) *Builder {
	b.workflow.Steps = append(b.workflow.Steps, Sleep(name, duration))
	return b
}

// SubWorkflow adds a sub-workflow step.
func (b *Builder) SubWorkflow(name string, workflow *Workflow) *SubWorkflowBuilder {
	step := SubWorkflow(name, workflow)
	b.workflow.Steps = append(b.workflow.Steps, step)
	return &SubWorkflowBuilder{builder: b, step: step}
}

// Checkpoint adds a checkpoint for durability.
func (b *Builder) Checkpoint(name string) *Builder {
	b.workflow.Steps = append(b.workflow.Steps, Checkpoint(name))
	return b
}

// Build returns the workflow.
func (b *Builder) Build() *Workflow {
	return b.workflow
}

// ActionBuilder builds action steps.
type ActionBuilder struct {
	builder *Builder
	step    *ActionStep
}

// Retry sets retry policy.
func (ab *ActionBuilder) Retry(policy *RetryPolicy) *ActionBuilder {
	ab.step.Retry(policy)
	return ab
}

// Compensate sets compensation handler for saga pattern.
func (ab *ActionBuilder) Compensate(handler func(ctx context.Context, state *State) error) *ActionBuilder {
	ab.step.Compensate(handler)
	return ab
}

// Timeout sets step timeout.
func (ab *ActionBuilder) Timeout(d time.Duration) *ActionBuilder {
	ab.step.Timeout(d)
	return ab
}

// Then continues building.
func (ab *ActionBuilder) Then() *Builder {
	return ab.builder
}

// ConditionBuilder builds conditional steps.
type ConditionBuilder struct {
	builder *Builder
	step    *ConditionStep
}

// Then sets the true branch.
func (cb *ConditionBuilder) Then(steps ...Step) *ConditionBuilder {
	cb.step.Then(steps...)
	return cb
}

// ElseIf adds an else-if branch.
func (cb *ConditionBuilder) ElseIf(condition Condition, steps ...Step) *ConditionBuilder {
	cb.step.ElseIf(condition, steps...)
	return cb
}

// Else sets the false branch.
func (cb *ConditionBuilder) Else(steps ...Step) *ConditionBuilder {
	cb.step.Else(steps...)
	return cb
}

// End ends the conditional block.
func (cb *ConditionBuilder) End() *Builder {
	return cb.builder
}

// LoopBuilder builds loop steps.
type LoopBuilder struct {
	builder *Builder
	step    *LoopStep
}

// ForEach iterates over a collection.
func (lb *LoopBuilder) ForEach(key string) *LoopBuilder {
	lb.step.ForEach(key)
	return lb
}

// While loops while condition is true.
func (lb *LoopBuilder) While(condition Condition) *LoopBuilder {
	lb.step.While(condition)
	return lb
}

// MaxIterations limits iterations.
func (lb *LoopBuilder) MaxIterations(n int) *LoopBuilder {
	lb.step.MaxIterations(n)
	return lb
}

// BreakWhen sets break condition.
func (lb *LoopBuilder) BreakWhen(condition Condition) *LoopBuilder {
	lb.step.BreakWhen(condition)
	return lb
}

// Do sets the loop body.
func (lb *LoopBuilder) Do(steps ...Step) *LoopBuilder {
	lb.step.Do(steps...)
	return lb
}

// End ends the loop block.
func (lb *LoopBuilder) End() *Builder {
	return lb.builder
}

// ParallelBuilder builds parallel steps.
type ParallelBuilder struct {
	builder *Builder
	step    *ParallelStep
}

// WaitFor sets wait strategy.
func (pb *ParallelBuilder) WaitFor(strategy WaitStrategy) *ParallelBuilder {
	pb.step.WaitFor(strategy)
	return pb
}

// WaitForCount waits for N successful branches.
func (pb *ParallelBuilder) WaitForCount(n int) *ParallelBuilder {
	pb.step.WaitForCount(n)
	return pb
}

// Then continues building.
func (pb *ParallelBuilder) Then() *Builder {
	return pb.builder
}

// AwaitBuilder builds await steps.
type AwaitBuilder struct {
	builder *Builder
	step    *AwaitStep
}

// Timeout sets the await timeout.
func (ab *AwaitBuilder) Timeout(d time.Duration) *AwaitBuilder {
	ab.step.Timeout(d)
	return ab
}

// OnTimeout sets timeout action.
func (ab *AwaitBuilder) OnTimeout(action string) *AwaitBuilder {
	ab.step.OnTimeout(action)
	return ab
}

// Then continues building.
func (ab *AwaitBuilder) Then() *Builder {
	return ab.builder
}

// SubWorkflowBuilder builds sub-workflow steps.
type SubWorkflowBuilder struct {
	builder *Builder
	step    *SubWorkflowStep
}

// WithInput sets sub-workflow input.
func (sb *SubWorkflowBuilder) WithInput(input map[string]any) *SubWorkflowBuilder {
	sb.step.WithInput(input)
	return sb
}

// Then continues building.
func (sb *SubWorkflowBuilder) Then() *Builder {
	return sb.builder
}

// ============ Retry Policy ============

// RetryPolicy defines retry behavior.
//
// MaxAttempts is the total number of attempts; values ≤ 0 mean one attempt.
// Multiplier ≤ 0 means a constant delay (InitialDelay between attempts).
type RetryPolicy struct {
	MaxAttempts  int
	InitialDelay time.Duration
	MaxDelay     time.Duration
	Multiplier   float64
	RetryOn      func(error) bool
}

// NewRetryPolicy creates a new retry policy.
func NewRetryPolicy() *RetryPolicy {
	return &RetryPolicy{
		MaxAttempts:  3,
		InitialDelay: 1 * time.Second,
		MaxDelay:     30 * time.Second,
		Multiplier:   2.0,
	}
}

// Exponential sets exponential backoff.
func (p *RetryPolicy) Exponential(initial, max time.Duration) *RetryPolicy {
	p.InitialDelay = initial
	p.MaxDelay = max
	return p
}

// Attempts sets max attempts.
func (p *RetryPolicy) Attempts(n int) *RetryPolicy {
	p.MaxAttempts = n
	return p
}

// OnError sets error filter.
func (p *RetryPolicy) OnError(filter func(error) bool) *RetryPolicy {
	p.RetryOn = filter
	return p
}

// Execute runs fn with retries, honoring FatalError (no retry) and
// RetryableError (explicit RetryAfter). When all attempts fail, the returned
// error wraps the last attempt's error ("max retries exceeded after N
// attempt(s): ..."). When ctx ends during a backoff, the error wraps both
// ctx.Err() and the last attempt's error.
func (p *RetryPolicy) Execute(ctx context.Context, fn func() (any, error)) (any, error) {
	attempts := p.MaxAttempts
	if attempts <= 0 {
		attempts = 1
	}
	multiplier := p.Multiplier
	if multiplier <= 0 {
		multiplier = 1
	}

	var lastErr error
	delay := p.InitialDelay
	span := trace.FromContext(ctx)

	for attempt := 0; attempt < attempts; attempt++ {
		result, err := fn()
		if err == nil {
			if attempt > 0 {
				span.SetAttr("attempts", attempt+1)
			}
			return result, nil
		}
		span.SetAttr("attempts", attempt+1)

		lastErr = err

		if IsFatal(err) {
			return nil, err
		}
		if p.RetryOn != nil && !p.RetryOn(err) {
			return nil, err
		}

		if attempt < attempts-1 {
			waitDelay := delay
			if re, ok := IsRetryable(err); ok && re.RetryAfter > 0 {
				waitDelay = re.RetryAfter
			}
			span.AddEvent("retry", map[string]any{
				trace.AttrAttempt: attempt + 1, trace.AttrMaxRetries: attempts,
				trace.AttrError: err.Error(), "delay_ms": waitDelay.Milliseconds(),
			})

			timer := time.NewTimer(waitDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, fmt.Errorf("retry aborted after %d attempt(s): %w (last error: %w)", attempt+1, ctx.Err(), lastErr)
			case <-timer.C:
			}

			delay = time.Duration(float64(delay) * multiplier)
			if p.MaxDelay > 0 && delay > p.MaxDelay {
				delay = p.MaxDelay
			}
		}
	}

	return nil, fmt.Errorf("max retries exceeded after %d attempt(s): %w", attempts, lastErr)
}
