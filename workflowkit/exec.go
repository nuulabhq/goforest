package workflowkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/workflow"
)

// Trace attributes set on workflow-kit spans (in addition to run_id, step, ...).
const (
	AttrKitRunID      = "workflow_kit.run_id"
	AttrKitTenant     = "workflow_kit.tenant_id"
	AttrKitWorkflowID = "workflow_kit.workflow_id"
	AttrKitVersion    = "workflow_kit.version"
	AttrKitTrigger    = "workflow_kit.trigger"
	AttrKitEvent      = "workflow_kit.event"
	AttrKitTest       = "workflow_kit.test"
	AttrKitNodeID     = "workflow_kit.node_id"
	AttrKitNodeType   = "workflow_kit.node_type"
	AttrKitAction     = "workflow_kit.action"
	AttrKitBranch     = "workflow_kit.branch"
	AttrKitMemoized   = "workflow_kit.memoized"
)

// ErrBusy is returned when MaxActiveRuns runs are already executing.
var ErrBusy = errors.New("workflowkit: too many active runs")

type runOptions struct {
	test       bool
	skipDelays bool
	retryOf    string
	seed       map[string]any
	resume     *workflow.State // resuming after a restart
	run        *Run            // the run record when resuming
}

// activeRun is a run executing in this process.
type activeRun struct {
	k         *Kit
	def       *Definition
	ev        *Event
	evMap     map[string]any
	opts      runOptions
	mu        sync.Mutex
	run       *Run
	cancel    context.CancelFunc
	cancelled atomic.Bool
	done      chan struct{}
	saveMu    sync.Mutex
	nodeSets  map[*nodeStep][]map[string]bool // condition branch node sets
}

// startRun validates def, records a run and executes it in the background.
func (k *Kit) startRun(def *Definition, trigger string, ev *Event, opts runOptions) (*Run, error) {
	if issues := Validate(def, k.reg); HasErrors(issues) {
		return nil, &ValidationError{Message: "the workflow has errors and can't run", Issues: issues}
	}
	plan, err := newGraph(def).plan()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrValidation, err)
	}
	k.mu.Lock()
	if k.closing {
		k.mu.Unlock()
		return nil, fmt.Errorf("%w: shutting down", ErrBusy)
	}
	if len(k.active) >= k.cfg.MaxActiveRuns {
		k.mu.Unlock()
		return nil, ErrBusy
	}
	k.mu.Unlock()

	snapshot := *def
	now := k.now().UTC()
	run := opts.run
	if run == nil {
		run = &Run{
			ID: randomID("run_", 10), TenantID: def.TenantID, WorkflowID: def.ID, WorkflowName: def.Name,
			WorkflowVersion: def.Version, Status: RunRunning, Trigger: trigger, Event: ev,
			Nodes: map[string]*NodeRun{}, Test: opts.test, RetryOf: opts.retryOf, StartedAt: now, Workflow: &snapshot,
		}
		ids := map[string]bool{}
		collectIDs(plan, ids)
		for id := range ids {
			run.Nodes[id] = &NodeRun{NodeID: id, Status: NodePending}
		}
	} else {
		for _, nr := range run.Nodes {
			if nr.Status == NodeRunning {
				nr.Status = NodePending // runs again: at-least-once
			}
		}
	}
	ar := &activeRun{k: k, def: def, ev: ev, evMap: eventMap(ev), opts: opts, run: run, done: make(chan struct{}), nodeSets: map[*nodeStep][]map[string]bool{}}
	steps := ar.compile(plan)

	state := opts.resume
	if state == nil {
		seed := map[string]any{}
		for k, v := range opts.seed {
			seed[k] = v
		}
		state = &workflow.State{
			ID: run.ID, WorkflowID: "workflow-kit:" + def.ID, WorkflowName: def.Name, Status: workflow.StatusRunning,
			Data: map[string]any{"event": ar.evMap, "tenant_id": def.TenantID}, StepResults: seed,
			Checkpoints: map[string]int{}, StartedAt: now,
		}
		for id := range seed {
			if nr := run.Nodes[id]; nr != nil {
				nr.Status = NodeCompleted
				nr.Memoized = true
				nr.Output = k.capJSON(seed[id])
			}
		}
	}
	ctx, cancel := context.WithCancel(k.baseCtx)
	ar.cancel = cancel

	k.mu.Lock()
	k.active[run.ID] = ar
	k.runsWG.Add(1)
	k.mu.Unlock()
	ar.save()
	ar.publishRun()
	go ar.execute(ctx, steps, state)
	return ar.snapshot(), nil
}

// compile turns plan items into engine steps.
func (ar *activeRun) compile(items []*planItem) []workflow.Step {
	out := make([]workflow.Step, 0, len(items))
	for _, it := range items {
		s := &nodeStep{ar: ar, node: it.Node}
		for _, b := range it.Branches {
			s.branches = append(s.branches, ar.compile(b))
			if it.Node.Type == NodeCondition {
				set := map[string]bool{}
				collectIDs(b, set)
				ar.nodeSets[s] = append(ar.nodeSets[s], set)
			}
		}
		out = append(out, s)
	}
	return out
}

func (ar *activeRun) execute(ctx context.Context, steps []workflow.Step, state *workflow.State) {
	k := ar.k
	defer k.runsWG.Done()
	defer close(ar.done)
	defer ar.cancel()
	rec := k.cfg.Recorder
	if rec == nil {
		rec = trace.GlobalRecorder()
	}
	if rec != nil {
		ctx = trace.WithRecorder(ctx, &runRecorder{next: rec, ar: ar, root: map[string]any{
			AttrKitRunID: ar.run.ID, AttrKitTenant: ar.def.TenantID, AttrKitWorkflowID: ar.def.ID,
			AttrKitVersion: ar.def.Version, AttrKitTrigger: ar.run.Trigger, AttrKitEvent: ar.ev.Name, AttrKitTest: ar.opts.test,
		}})
	}
	wf := workflow.New(ar.def.Name).Version(strconv.Itoa(ar.def.Version)).WithPersistence(k.persistence).Add(steps...).Build()
	wf.ID = "workflow-kit:" + ar.def.ID
	_, err := k.engine.ExecuteWithState(ctx, wf, state)
	ar.finish(err)
}

// finish records the run's outcome.
func (ar *activeRun) finish(err error) {
	k := ar.k
	defer func() {
		k.mu.Lock()
		delete(k.active, ar.run.ID)
		k.mu.Unlock()
	}()
	if k.isClosing() && !ar.cancelled.Load() {
		// Interrupted by shutdown: leave it running; Start resumes it.
		ar.save()
		return
	}
	now := k.now().UTC()
	ar.mu.Lock()
	r := ar.run
	switch {
	case ar.cancelled.Load():
		r.Status = RunCancelled
		r.Error = "cancelled"
	case err != nil:
		r.Status = RunFailed
		if r.Error == "" {
			r.Error = err.Error()
		}
	default:
		r.Status = RunCompleted
	}
	for _, nr := range r.Nodes {
		switch nr.Status {
		case NodePending:
			nr.Status = NodeSkipped
		case NodeRunning, NodeSleeping, NodeWaiting:
			if r.Status == RunCancelled {
				nr.Status = NodeCancelled
			} else {
				nr.Status = NodeFailed
			}
			nr.EndedAt = now
		}
	}
	r.EndedAt = now
	r.DurationMs = now.Sub(r.StartedAt).Milliseconds()
	status := r.Status
	ar.mu.Unlock()
	ar.save()
	ar.publishRun()
	if status == RunCompleted {
		_ = k.store.DeleteState(context.Background(), ar.run.ID)
	}
	select {
	case k.retainCh <- ar.run.WorkflowID:
	default:
	}
}

func (ar *activeRun) snapshot() *Run {
	ar.mu.Lock()
	defer ar.mu.Unlock()
	data, _ := json.Marshal(ar.run)
	var cp Run
	_ = json.Unmarshal(data, &cp)
	return &cp
}

func (ar *activeRun) save() {
	r := ar.snapshot()
	if err := ar.k.store.PutRun(context.Background(), r); err != nil {
		ar.k.logf("workflow-kit: save run %s: %v", r.ID, err)
	}
}

func (ar *activeRun) publishRun() {
	r := ar.snapshot()
	s := r.Summary()
	ar.k.broker.publish(Update{Type: "run.updated", TenantID: r.TenantID, WorkflowID: r.WorkflowID, RunID: r.ID, Run: &s})
}

// updateNode changes a node's record, saves the run and publishes the change.
func (ar *activeRun) updateNode(id string, fn func(nr *NodeRun)) {
	ar.mu.Lock()
	nr := ar.run.Nodes[id]
	if nr == nil {
		nr = &NodeRun{NodeID: id, Status: NodePending}
		ar.run.Nodes[id] = nr
	}
	fn(nr)
	if !ar.run.Terminal() {
		running, waiting := false, false
		for _, n := range ar.run.Nodes {
			switch n.Status {
			case NodeRunning:
				running = true
			case NodeSleeping, NodeWaiting:
				waiting = true
			}
		}
		if waiting && !running {
			ar.run.Status = RunWaiting
		} else {
			ar.run.Status = RunRunning
		}
	}
	cp := *nr
	r := ar.run
	sum := r.Summary()
	ar.mu.Unlock()
	ar.save()
	ar.k.broker.publish(Update{Type: "node.updated", TenantID: r.TenantID, WorkflowID: r.WorkflowID, RunID: r.ID, Node: &cp, Run: &sum})
}

// persist saves the engine state so a restart resumes after this node.
func (ar *activeRun) persist(st *workflow.State) {
	ar.saveMu.Lock()
	defer ar.saveMu.Unlock()
	if err := ar.k.persistence.Save(context.Background(), st); err != nil {
		ar.k.logf("workflow-kit: persist run %s: %v", st.ID, err)
	}
}

func (ar *activeRun) scope(st *workflow.State) map[string]any {
	steps := map[string]any{}
	for id, v := range st.ResultsCopy() {
		steps[id] = map[string]any{"output": v}
	}
	return map[string]any{
		"event":    ar.evMap,
		"steps":    steps,
		"run":      map[string]any{"id": ar.run.ID, "started_at": ar.run.StartedAt.Format(time.RFC3339Nano)},
		"workflow": map[string]any{"id": ar.def.ID, "name": ar.def.Name, "version": float64(ar.def.Version)},
		"tenant":   map[string]any{"id": ar.def.TenantID},
	}
}

// runChild runs a nested step inside its own span.
func (ar *activeRun) runChild(ctx context.Context, s workflow.Step, st *workflow.State) error {
	if !trace.Enabled(ctx) {
		return s.Execute(ctx, st)
	}
	ctx, span := trace.Start(ctx, trace.KindStep, s.Name(), trace.WithAttrs(map[string]any{
		trace.AttrRunID: ar.run.ID, trace.AttrStep: s.Name(), trace.AttrStepType: string(s.Type()),
	}))
	err := s.Execute(ctx, st)
	span.End(err)
	return err
}

// ============ node steps ============

// nodeStep runs one workflow-kit node on the engine.
type nodeStep struct {
	ar       *activeRun
	node     *Node
	branches [][]workflow.Step
}

func (s *nodeStep) Name() string {
	if s.node.Name != "" {
		return s.node.Name
	}
	if s.node.Action != "" {
		return s.node.Action
	}
	return s.node.ID
}

func (s *nodeStep) Type() workflow.StepType {
	switch s.node.Type {
	case NodeCondition:
		return workflow.StepTypeCondition
	case NodeParallel:
		return workflow.StepTypeParallel
	case NodeDelay:
		return workflow.StepTypeSleep
	case NodeWait:
		return workflow.StepTypeAwait
	}
	return workflow.StepTypeAction
}

func (s *nodeStep) Execute(ctx context.Context, st *workflow.State) error {
	n := s.node
	span := trace.FromContext(ctx)
	attrs := map[string]any{AttrKitNodeID: n.ID, AttrKitNodeType: n.Type, trace.AttrRunID: s.ar.run.ID}
	if n.Action != "" {
		attrs[AttrKitAction] = n.Action
	}
	span.SetAttrs(attrs)
	if n.Disabled && n.Type != NodeCondition && n.Type != NodeParallel {
		s.ar.updateNode(n.ID, func(nr *NodeRun) { nr.Status = NodeSkipped })
		span.SetAttr("skipped", "disabled")
		return nil
	}
	switch n.Type {
	case NodeAction:
		return s.action(ctx, st, span)
	case NodeCondition:
		return s.condition(ctx, st, span)
	case NodeParallel:
		return s.parallel(ctx, st)
	case NodeDelay:
		return s.delay(ctx, st)
	case NodeWait:
		return s.wait(ctx, st)
	}
	return workflow.NewFatalError("unknown node type " + n.Type)
}

// memoized marks a node completed from a stored result.
func (s *nodeStep) memoized(st *workflow.State, span *trace.Span) bool {
	v, ok := st.GetResult(s.node.ID)
	if !ok {
		return false
	}
	span.SetAttr(AttrKitMemoized, true)
	s.ar.updateNode(s.node.ID, func(nr *NodeRun) {
		if nr.Status != NodeCompleted && nr.Status != NodeFailed {
			nr.Status = NodeCompleted
			nr.Memoized = true
			nr.Output = s.ar.k.capJSON(v)
		}
	})
	return true
}

func (s *nodeStep) fail(ctx context.Context, msg string) error {
	n := s.node
	now := s.ar.k.now().UTC()
	status := NodeFailed
	if ctx.Err() != nil {
		status = NodeCancelled
		if s.ar.k.isClosing() && !s.ar.cancelled.Load() {
			return ctx.Err() // interrupted: leave the node as is
		}
	}
	s.ar.updateNode(n.ID, func(nr *NodeRun) {
		nr.Status = status
		nr.Error = msg
		nr.EndedAt = now
	})
	if status == NodeFailed {
		s.ar.mu.Lock()
		if s.ar.run.FailedNode == "" {
			s.ar.run.FailedNode = n.ID
			s.ar.run.Error = fmt.Sprintf("%s: %s", s.Name(), msg)
		}
		s.ar.mu.Unlock()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.New(msg)
}

func (s *nodeStep) complete(st *workflow.State, out any, branch string) {
	now := s.ar.k.now().UTC()
	st.SetResult(s.node.ID, out)
	s.ar.persist(st)
	s.ar.updateNode(s.node.ID, func(nr *NodeRun) {
		nr.Status = NodeCompleted
		nr.Output = s.ar.k.capJSON(out)
		nr.Error = ""
		nr.Branch = branch
		nr.EndedAt = now
		if nr.StartedAt.IsZero() {
			nr.StartedAt = now
		}
	})
}

func (s *nodeStep) action(ctx context.Context, st *workflow.State, span *trace.Span) error {
	if s.memoized(st, span) {
		return nil
	}
	n, ar, k := s.node, s.ar, s.ar.k
	a, ok := k.reg.Get(n.Action)
	if !ok {
		return s.fail(ctx, fmt.Sprintf("action %q is not available", n.Action))
	}
	scope := ar.scope(st)
	input, _ := Resolve(normalize(n.Inputs), scope).(map[string]any)
	if input == nil {
		input = map[string]any{}
	}
	applyDefaults(a.Input, input)
	masked := maskSecrets(a.Input, input)
	span.SetInput(masked)
	start := k.now().UTC()
	ar.updateNode(n.ID, func(nr *NodeRun) {
		nr.Status = NodeRunning
		nr.StartedAt = start
		nr.Input = k.capJSON(masked)
		nr.Error = ""
	})
	policy, timeout := ar.policyFor(n, a)
	steps := map[string]any{}
	for id, v := range st.ResultsCopy() {
		steps[id] = v
	}
	var lastErr error
	out, err := policy.Execute(ctx, func() (any, error) {
		var attempt int
		ar.updateNode(n.ID, func(nr *NodeRun) {
			nr.Attempts++
			attempt = nr.Attempts
		})
		actx := ctx
		cancel := func() {}
		if timeout > 0 {
			actx, cancel = context.WithTimeout(ctx, timeout)
		}
		defer cancel()
		call := &Call{Kind: a.Kind, Input: input, Event: ar.ev, Steps: steps, Run: CallRun{
			ID: ar.run.ID, WorkflowID: ar.def.ID, TenantID: ar.def.TenantID, NodeID: n.ID, Attempt: attempt, Test: ar.opts.test,
		}}
		var out any
		var err error
		if a.Remote != nil {
			out, err = k.remote.invoke(actx, a.Remote, call)
		} else {
			out, err = safeHandle(actx, a.Handler, call)
		}
		if err != nil && ctx.Err() == nil && errors.Is(actx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("timed out after %s", timeout)
		}
		if err != nil {
			lastErr = err
			ar.updateNode(n.ID, func(nr *NodeRun) { nr.Error = err.Error() })
		}
		return out, err
	})
	if err != nil {
		msg := err.Error()
		if lastErr != nil {
			msg = lastErr.Error()
		}
		if n.OnError == "continue" && ctx.Err() == nil {
			span.AddEvent("error.continued", map[string]any{trace.AttrError: msg})
			now := k.now().UTC()
			st.SetResult(n.ID, map[string]any{"error": msg})
			ar.persist(st)
			ar.updateNode(n.ID, func(nr *NodeRun) {
				nr.Status = NodeFailed
				nr.Error = msg
				nr.Output = k.capJSON(map[string]any{"error": msg})
				nr.EndedAt = now
			})
			return nil
		}
		return s.fail(ctx, msg)
	}
	out = normalize(out)
	if a.Output != nil {
		if errs := ValidateValue(a.Output, out); len(errs) > 0 {
			span.AddEvent("output.schema_mismatch", map[string]any{trace.AttrError: errs[0].Error()})
		}
	}
	span.SetOutput(out)
	s.complete(st, out, "")
	return nil
}

// policyFor returns the node's retry policy and per-attempt timeout.
func (ar *activeRun) policyFor(n *Node, a *Action) (*workflow.RetryPolicy, time.Duration) {
	rc := n.Retry
	if rc == nil {
		rc = a.Retry
	}
	p := &workflow.RetryPolicy{MaxAttempts: 3, InitialDelay: time.Second, MaxDelay: 5 * time.Minute, Multiplier: 2}
	if ar.opts.test && rc == nil {
		p.MaxAttempts = 1
	}
	if rc != nil {
		p.MaxAttempts = max(1, min(rc.Attempts, maxRetryAttempt))
		if d, err := ParseDuration(rc.Backoff); err == nil {
			p.InitialDelay = d
		}
		if d, err := ParseDuration(rc.MaxBackoff); err == nil {
			p.MaxDelay = d
		}
	}
	timeout := 5 * time.Minute
	for _, t := range []string{n.StepTimeout, a.Timeout} {
		if t != "" {
			if d, err := ParseDuration(t); err == nil && d > 0 {
				timeout = d
				break
			}
		}
	}
	return p, timeout
}

func safeHandle(ctx context.Context, h Handler, call *Call) (out any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = workflow.WrapFatal(fmt.Errorf("action panicked: %v", r))
		}
	}()
	return h(ctx, call)
}

func (s *nodeStep) condition(ctx context.Context, st *workflow.State, span *trace.Span) error {
	n, ar := s.node, s.ar
	var result bool
	if v, ok := st.GetResult(n.ID); ok {
		if m, ok := v.(map[string]any); ok {
			result, _ = m["result"].(bool)
		}
		span.SetAttr(AttrKitMemoized, true)
	} else {
		ar.updateNode(n.ID, func(nr *NodeRun) {
			nr.Status = NodeRunning
			nr.StartedAt = ar.k.now().UTC()
		})
		var err error
		result, err = n.Condition.Evaluate(ar.scope(st))
		if err != nil {
			return s.fail(ctx, err.Error())
		}
	}
	branch, idx := HandleTrue, 0
	if !result {
		branch, idx = HandleFalse, 1
	}
	span.SetAttr(AttrKitBranch, branch)
	s.complete(st, map[string]any{"result": result}, branch)
	// Nodes only on the branch not taken are skipped now, so the canvas shows it live.
	if sets := ar.nodeSets[s]; len(sets) == 2 {
		taken, other := sets[idx], sets[1-idx]
		for id := range other {
			if !taken[id] {
				ar.updateNode(id, func(nr *NodeRun) {
					if nr.Status == NodePending {
						nr.Status = NodeSkipped
					}
				})
			}
		}
	}
	if idx < len(s.branches) {
		for _, child := range s.branches[idx] {
			if err := ar.runChild(ctx, child, st); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *nodeStep) parallel(ctx context.Context, st *workflow.State) error {
	n, ar := s.node, s.ar
	ar.updateNode(n.ID, func(nr *NodeRun) {
		nr.Status = NodeRunning
		if nr.StartedAt.IsZero() {
			nr.StartedAt = ar.k.now().UTC()
		}
	})
	lctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make([]error, len(s.branches))
	var wg sync.WaitGroup
	for i, lane := range s.branches {
		wg.Add(1)
		go func(i int, lane []workflow.Step) {
			defer wg.Done()
			c := lctx
			var span *trace.Span
			if trace.Enabled(c) {
				c, span = trace.Start(c, trace.KindInternal, fmt.Sprintf("lane %d", i+1), trace.WithAttrs(map[string]any{
					trace.AttrRunID: ar.run.ID, AttrKitNodeID: n.ID, "lane": i + 1,
				}))
			}
			for _, child := range lane {
				if err := ar.runChild(c, child, st); err != nil {
					errs[i] = err
					span.End(err)
					cancel()
					return
				}
			}
			span.End(nil)
		}(i, lane)
	}
	wg.Wait()
	var first error
	for i, err := range errs {
		if err != nil && (first == nil || errors.Is(first, context.Canceled)) {
			first = fmt.Errorf("lane %d: %w", i+1, err)
		}
	}
	if first != nil {
		if ctx.Err() != nil {
			return s.fail(ctx, first.Error())
		}
		now := ar.k.now().UTC()
		ar.updateNode(n.ID, func(nr *NodeRun) {
			nr.Status = NodeFailed
			nr.Error = first.Error()
			nr.EndedAt = now
		})
		return first
	}
	now := ar.k.now().UTC()
	ar.updateNode(n.ID, func(nr *NodeRun) {
		nr.Status = NodeCompleted
		nr.EndedAt = now
	})
	return nil
}

// deadline returns the stored wake time of a node, or stores compute().
func (s *nodeStep) deadline(st *workflow.State, key string, compute func() (time.Time, error)) (time.Time, error) {
	if v, ok := st.Get(key); ok {
		if str, ok := v.(string); ok {
			if t, err := time.Parse(time.RFC3339Nano, str); err == nil {
				return t, nil
			}
		}
	}
	t, err := compute()
	if err != nil {
		return time.Time{}, err
	}
	st.Set(key, t.UTC().Format(time.RFC3339Nano))
	s.ar.persist(st)
	return t, nil
}

func (s *nodeStep) delay(ctx context.Context, st *workflow.State) error {
	if s.memoized(st, trace.FromContext(ctx)) {
		return nil
	}
	n, ar, k := s.node, s.ar, s.ar.k
	wake, err := s.deadline(st, "_wfkit_wake:"+n.ID, func() (time.Time, error) {
		if n.Delay != "" {
			d, err := ParseDuration(n.Delay)
			return k.now().Add(d), err
		}
		raw := formatValue(Resolve(n.Until, ar.scope(st)))
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}, fmt.Errorf("until %q is not an RFC 3339 time", raw)
		}
		return t, nil
	})
	if err != nil {
		return s.fail(ctx, err.Error())
	}
	if ar.opts.skipDelays {
		wake = k.now()
	}
	start := k.now().UTC()
	ar.updateNode(n.ID, func(nr *NodeRun) {
		nr.Status = NodeSleeping
		nr.WakeAt = wake.UTC()
		if nr.StartedAt.IsZero() {
			nr.StartedAt = start
		}
	})
	trace.FromContext(ctx).SetAttr("wake_at", wake.UTC().Format(time.RFC3339))
	if d := time.Until(wake); d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return s.fail(ctx, "cancelled while sleeping")
		case <-t.C:
		}
	}
	s.complete(st, map[string]any{"slept_until": wake.UTC().Format(time.RFC3339)}, "")
	return nil
}

// waiter is a run waiting for an event.
type waiter struct {
	tenant string
	event  string
	match  *Condition
	scope  map[string]any
	ch     chan *Event
}

func (s *nodeStep) wait(ctx context.Context, st *workflow.State) error {
	span := trace.FromContext(ctx)
	if s.memoized(st, span) {
		return nil
	}
	n, ar, k := s.node, s.ar, s.ar.k
	deadline, err := s.deadline(st, "_wfkit_deadline:"+n.ID, func() (time.Time, error) {
		d, err := ParseDuration(n.Timeout)
		return k.now().Add(d), err
	})
	if err != nil {
		return s.fail(ctx, err.Error())
	}
	if ar.opts.skipDelays {
		deadline = k.now()
	}
	w := &waiter{tenant: ar.def.TenantID, event: n.Event, match: n.Match, scope: ar.scope(st), ch: make(chan *Event, 1)}
	k.mu.Lock()
	k.waiters[w.tenant] = append(k.waiters[w.tenant], w)
	k.mu.Unlock()
	defer k.removeWaiter(w)
	start := k.now().UTC()
	ar.updateNode(n.ID, func(nr *NodeRun) {
		nr.Status = NodeWaiting
		nr.WakeAt = deadline.UTC()
		if nr.StartedAt.IsZero() {
			nr.StartedAt = start
		}
	})
	span.AddEvent("wait_for_event", map[string]any{"event": n.Event, "deadline": deadline.UTC().Format(time.RFC3339)})
	var out map[string]any
	t := time.NewTimer(max(time.Until(deadline), 0))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return s.fail(ctx, "cancelled while waiting")
	case ev := <-w.ch:
		span.AddEvent("event.received", map[string]any{"event_id": ev.ID})
		out = map[string]any{"received": true, "event": eventMap(ev)}
	case <-t.C:
		span.AddEvent("wait.timeout", nil)
		out = map[string]any{"received": false, "event": nil}
	}
	s.complete(st, out, "")
	return nil
}

func (k *Kit) removeWaiter(w *waiter) {
	k.mu.Lock()
	defer k.mu.Unlock()
	list := k.waiters[w.tenant]
	for i, x := range list {
		if x == w {
			k.waiters[w.tenant] = append(list[:i:i], list[i+1:]...)
			break
		}
	}
	if len(k.waiters[w.tenant]) == 0 {
		delete(k.waiters, w.tenant)
	}
}

// deliver hands an event to matching waiters and returns how many resumed.
func (k *Kit) deliver(ev *Event) int {
	k.mu.Lock()
	list := append([]*waiter(nil), k.waiters[ev.TenantID]...)
	k.mu.Unlock()
	n := 0
	incoming := eventMap(ev)
	for _, w := range list {
		if !eventMatches(w.event, ev.Name) {
			continue
		}
		scope := make(map[string]any, len(w.scope)+1)
		for key, v := range w.scope {
			scope[key] = v
		}
		scope["incoming"] = incoming
		if ok, err := w.match.Evaluate(scope); err != nil || !ok {
			continue
		}
		select {
		case w.ch <- ev:
			k.removeWaiter(w)
			n++
		default:
		}
	}
	return n
}

// resumeInterrupted restarts runs that were executing when the process stopped.
func (k *Kit) resumeInterrupted(ctx context.Context) {
	for _, status := range []string{RunRunning, RunWaiting} {
		before := time.Time{}
		for {
			runs, err := k.store.ListRuns(ctx, RunFilter{Status: status, Limit: 500, Before: before})
			if err != nil || len(runs) == 0 {
				break
			}
			for _, r := range runs {
				k.resumeRun(ctx, r)
			}
			if len(runs) < 500 {
				break
			}
			before = runs[len(runs)-1].StartedAt
		}
	}
}

func (k *Kit) resumeRun(ctx context.Context, r *Run) {
	k.mu.Lock()
	_, live := k.active[r.ID]
	k.mu.Unlock()
	if live {
		return
	}
	failRun := func(msg string) {
		r.Status = RunFailed
		r.Error = msg
		r.EndedAt = k.now().UTC()
		for _, nr := range r.Nodes {
			if nr.Status == NodePending || nr.Status == NodeRunning || nr.Status == NodeSleeping || nr.Status == NodeWaiting {
				nr.Status = NodeSkipped
			}
		}
		_ = k.store.PutRun(ctx, r)
	}
	if r.Workflow == nil {
		failRun("interrupted by a restart and its workflow version is unknown")
		return
	}
	st, err := k.persistence.Load(ctx, r.ID)
	if err != nil {
		failRun("interrupted by a restart before its state was saved")
		return
	}
	if _, err := k.startRun(r.Workflow, r.Trigger, r.Event, runOptions{resume: st, run: r, test: r.Test}); err != nil {
		failRun("could not resume after a restart: " + err.Error())
	}
}

// retentionLoop trims old runs of workflows that just finished a run.
func (k *Kit) retentionLoop() {
	pending := map[string]int{}
	for {
		select {
		case <-k.baseCtx.Done():
			return
		case wfID := <-k.retainCh:
			pending[wfID]++
			if pending[wfID] < 20 {
				continue
			}
			pending[wfID] = 0
			k.trimRuns(wfID)
		}
	}
}

func (k *Kit) trimRuns(wfID string) {
	ctx := context.Background()
	keep := k.cfg.RunsPerWorkflow
	runs, err := k.store.ListRuns(ctx, RunFilter{WorkflowID: wfID, Limit: 500})
	if err != nil {
		return
	}
	var cursor time.Time
	seen := 0
	for len(runs) > 0 {
		for _, r := range runs {
			seen++
			if seen > keep && r.Terminal() {
				_ = k.store.DeleteRun(ctx, r.ID)
				_ = k.store.DeleteState(ctx, r.ID)
			}
		}
		if len(runs) < 500 {
			return
		}
		cursor = runs[len(runs)-1].StartedAt
		runs, err = k.store.ListRuns(ctx, RunFilter{WorkflowID: wfID, Limit: 500, Before: cursor})
		if err != nil {
			return
		}
	}
}

// ============ helpers ============

// capJSON encodes v for run history, replacing values over the cap with a preview.
func (k *Kit) capJSON(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		b, _ = json.Marshal(map[string]any{"_error": "not JSON-encodable: " + err.Error()})
	}
	max := k.cfg.MaxPayloadBytes
	if len(b) <= max {
		return b
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(b[cut]) {
		cut--
	}
	out, _ := json.Marshal(map[string]any{"_truncated": true, "bytes": len(b), "preview": string(b[:cut])})
	return out
}

// applyDefaults fills missing inputs from schema defaults.
func applyDefaults(s Schema, input map[string]any) {
	props, _ := s["properties"].(map[string]any)
	for k, p := range props {
		ps, _ := p.(map[string]any)
		if _, set := input[k]; !set {
			if d, ok := ps["default"]; ok {
				input[k] = d
			}
		}
	}
}

// maskSecrets hides inputs marked "x-widget": "secret" or "format": "password".
func maskSecrets(s Schema, input map[string]any) map[string]any {
	props, _ := s["properties"].(map[string]any)
	out := make(map[string]any, len(input))
	for k, v := range input {
		ps, _ := props[k].(map[string]any)
		if ps != nil && (ps["x-widget"] == "secret" || ps["format"] == "password") && v != nil && v != "" {
			out[k] = "••••••"
			continue
		}
		out[k] = v
	}
	return out
}

// runRecorder adds workflow_kit.* attributes to every span of a run and
// records the run's trace id.
type runRecorder struct {
	next trace.Recorder
	ar   *activeRun
	root map[string]any
}

func (r *runRecorder) decorate(s *trace.SpanData) {
	if s.Attrs == nil {
		s.Attrs = map[string]any{}
	}
	if s.Kind == trace.KindWorkflow && s.Attrs[trace.AttrRunID] == r.ar.run.ID {
		for k, v := range r.root {
			s.Attrs[k] = v
		}
		r.ar.mu.Lock()
		if r.ar.run.TraceID == "" {
			r.ar.run.TraceID = s.TraceID
		}
		r.ar.mu.Unlock()
		return
	}
	s.Attrs[AttrKitRunID] = r.root[AttrKitRunID]
	s.Attrs[AttrKitTenant] = r.root[AttrKitTenant]
	s.Attrs[AttrKitWorkflowID] = r.root[AttrKitWorkflowID]
	if _, ok := s.Attrs[trace.AttrRunID]; !ok {
		s.Attrs[trace.AttrRunID] = r.ar.run.ID
	}
}

func (r *runRecorder) OnStart(s trace.SpanData) { r.decorate(&s); r.next.OnStart(s) }
func (r *runRecorder) OnEnd(s trace.SpanData)   { r.decorate(&s); r.next.OnEnd(s) }
