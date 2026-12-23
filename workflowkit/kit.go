package workflowkit

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/workflow"
)

// Config configures a Kit. Every field is optional.
type Config struct {
	// Store persists workflows and runs. Default: an in-memory store.
	Store Store
	// Engine executes runs. Default: a new engine.
	Engine *workflow.Engine
	// Cron schedules cron-triggered workflows. When nil the kit runs its own
	// scheduler while started.
	Cron *workflow.Cron
	// Registry holds the actions and event types. Default: a new registry.
	Registry *Registry
	// TokenSecret signs tenant tokens. When empty a random secret is used
	// and tokens stop working when the process restarts.
	TokenSecret []byte
	// HTTPClient calls remote action endpoints. Default: 60s timeout.
	HTTPClient *http.Client
	// MaxPayloadBytes caps each node input and output kept in run history
	// (default 16 KiB). Steps always receive full values.
	MaxPayloadBytes int
	// RunsPerWorkflow is how many runs are kept per workflow (default 500).
	RunsPerWorkflow int
	// MaxActiveRuns bounds concurrently executing runs (default 2000).
	MaxActiveRuns int
	// Recorder receives trace spans. Default: trace.GlobalRecorder() at run start.
	Recorder trace.Recorder
	// Logf logs background problems. Default: log.Printf.
	Logf func(format string, args ...any)
	// Now is the clock (tests).
	Now func() time.Time
}

// Kit is the Forest Workflow Kit: user-built workflows from developer-defined
// actions, executed durably on Forest's workflow engine, with an HTTP API
// (Handler) for the browser components.
type Kit struct {
	cfg         Config
	store       Store
	engine      *workflow.Engine
	cron        *workflow.Cron
	ownCron     bool
	reg         *Registry
	tokens      *tokenSigner
	remote      *remoteClient
	persistence *workflow.Persistence
	broker      *broker
	now         func() time.Time
	logf        func(format string, args ...any)

	mu       sync.Mutex
	active   map[string]*activeRun
	waiters  map[string][]*waiter // tenant + "\x00" + event name
	events   *eventLRU
	cronIDs  map[string]bool
	baseCtx  context.Context
	cancel   context.CancelFunc
	started  bool
	closing  bool
	runsWG   sync.WaitGroup
	retainCh chan string
}

// New creates a kit. Call Start before serving.
func New(cfg Config) (*Kit, error) {
	if cfg.Store == nil {
		cfg.Store = NewMemoryStore()
	}
	if cfg.Engine == nil {
		cfg.Engine = workflow.NewEngine(nil)
	}
	if cfg.Registry == nil {
		cfg.Registry = NewRegistry()
	}
	if len(cfg.TokenSecret) == 0 {
		cfg.TokenSecret = make([]byte, 32)
		if _, err := rand.Read(cfg.TokenSecret); err != nil {
			return nil, err
		}
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 60 * time.Second}
	}
	if cfg.MaxPayloadBytes <= 0 {
		cfg.MaxPayloadBytes = 16 << 10
	}
	if cfg.RunsPerWorkflow <= 0 {
		cfg.RunsPerWorkflow = 500
	}
	if cfg.MaxActiveRuns <= 0 {
		cfg.MaxActiveRuns = 2000
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}
	k := &Kit{
		cfg:         cfg,
		store:       cfg.Store,
		engine:      cfg.Engine,
		cron:        cfg.Cron,
		reg:         cfg.Registry,
		tokens:      &tokenSigner{secret: cfg.TokenSecret, now: cfg.Now},
		remote:      &remoteClient{http: cfg.HTTPClient, now: cfg.Now},
		persistence: workflow.NewPersistenceWithStore(stateStore{cfg.Store}),
		broker:      newBroker(),
		now:         cfg.Now,
		logf:        cfg.Logf,
		active:      map[string]*activeRun{},
		waiters:     map[string][]*waiter{},
		events:      newEventLRU(2048),
		cronIDs:     map[string]bool{},
		retainCh:    make(chan string, 64),
	}
	if k.cron == nil {
		k.cron = workflow.NewCron(k.engine)
		k.ownCron = true
	}
	k.baseCtx, k.cancel = context.WithCancel(context.Background())
	return k, nil
}

// Registry returns the kit's action and event registry.
func (k *Kit) Registry() *Registry { return k.reg }

// RegisterAction registers a Go action (see Registry.Register).
func (k *Kit) RegisterAction(a Action) error { return k.reg.Register(a) }

// RegisterEvent declares an event type (see Registry.RegisterEvent).
func (k *Kit) RegisterEvent(e EventType) error { return k.reg.RegisterEvent(e) }

// Store returns the kit's store.
func (k *Kit) Store() Store { return k.store }

// Start syncs remote endpoints, schedules cron workflows and resumes runs
// that were interrupted by a restart. Runs execute until Close.
func (k *Kit) Start(ctx context.Context) error {
	k.mu.Lock()
	if k.started {
		k.mu.Unlock()
		return nil
	}
	k.started = true
	k.mu.Unlock()

	remotes, err := k.store.ListRemotes(ctx)
	if err != nil {
		return err
	}
	for _, r := range remotes {
		if _, err := k.syncRemote(ctx, r); err != nil {
			k.logf("workflow-kit: remote %s (%s): %v", r.ID, r.URL, err)
		}
	}
	wfs, err := k.store.ListWorkflows(ctx, WorkflowFilter{})
	if err != nil {
		return err
	}
	for _, d := range wfs {
		k.syncCron(d)
	}
	if k.ownCron {
		k.cron.Start(k.baseCtx)
	}
	go k.retentionLoop()
	k.resumeInterrupted(ctx)
	return nil
}

// Close stops running workflows without marking them finished: runs that
// were executing are resumed by the next Start on the same store.
func (k *Kit) Close() error {
	k.mu.Lock()
	k.closing = true
	k.mu.Unlock()
	if k.ownCron {
		k.cron.Stop()
	}
	k.mu.Lock()
	for id := range k.cronIDs {
		if !k.ownCron {
			k.cron.Remove(id)
		}
	}
	k.mu.Unlock()
	k.cancel()
	k.runsWG.Wait()
	k.broker.close()
	return nil
}

func (k *Kit) isClosing() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.closing
}

// ============ Tokens ============

// MintToken creates a short-lived tenant token for a browser.
func (k *Kit) MintToken(req TokenRequest) (*TokenResponse, error) { return k.tokens.mint(req) }

// VerifyToken checks a tenant token and returns its claims.
func (k *Kit) VerifyToken(tok string) (*Claims, error) { return k.tokens.verify(tok) }

// ============ Workflows ============

// Validate checks a definition against the kit's registry.
func (k *Kit) Validate(d *Definition) []Issue { return Validate(d, k.reg) }

// SaveResult is the outcome of creating or updating a workflow.
type SaveResult struct {
	Workflow *Definition `json:"workflow"`
	Issues   []Issue     `json:"issues"`
}

// ValidationError is returned when a workflow can't be saved or enabled
// because of error-severity issues.
type ValidationError struct {
	Message string
	Issues  []Issue
}

func (e *ValidationError) Error() string { return e.Message }
func (e *ValidationError) Unwrap() error { return ErrValidation }

func (k *Kit) prepare(d *Definition) {
	if d.Nodes == nil {
		d.Nodes = []Node{}
	}
	if d.Edges == nil {
		d.Edges = []Edge{}
	}
	for i := range d.Edges {
		if d.Edges[i].ID == "" {
			e := d.Edges[i]
			d.Edges[i].ID = "e_" + strings.TrimPrefix(e.From, "$") + "_" + e.To
			if e.Handle != "" {
				d.Edges[i].ID += "_" + e.Handle
			}
		}
	}
	if d.Trigger.Type == "" {
		d.Trigger.Type = TriggerManual
	}
	d.Trigger.Event = strings.TrimSpace(d.Trigger.Event)
}

// CreateWorkflow stores a new workflow for tenant. Drafts with validation
// errors are saved disabled; asking for enabled=true with errors fails.
func (k *Kit) CreateWorkflow(ctx context.Context, tenant string, d *Definition) (*SaveResult, error) {
	if !ValidTenantID(tenant) {
		return nil, fmt.Errorf("%w: invalid tenant id", ErrValidation)
	}
	cp := *d
	cp.ID = randomID("wf_", 10)
	cp.TenantID = tenant
	cp.Version = 1
	now := k.now().UTC()
	cp.CreatedAt, cp.UpdatedAt = now, now
	cp.Trigger.WebhookToken = ""
	if strings.TrimSpace(cp.Name) == "" {
		cp.Name = "Untitled workflow"
	}
	k.prepare(&cp)
	if cp.Trigger.Type == TriggerWebhook {
		cp.Trigger.WebhookToken = randomID("", 24)
	}
	issues := k.Validate(&cp)
	if cp.Enabled && HasErrors(issues) {
		return nil, &ValidationError{Message: "fix the workflow's errors before enabling it", Issues: issues}
	}
	if err := k.store.PutWorkflow(ctx, &cp); err != nil {
		return nil, err
	}
	k.syncCron(&cp)
	k.broker.publish(Update{Type: "workflow.updated", TenantID: tenant, WorkflowID: cp.ID})
	return &SaveResult{Workflow: &cp, Issues: issues}, nil
}

// GetWorkflow returns a workflow; tenant "" skips the tenant check (API key).
func (k *Kit) GetWorkflow(ctx context.Context, tenant, id string) (*Definition, error) {
	d, err := k.store.GetWorkflow(ctx, id)
	if err != nil {
		return nil, err
	}
	if tenant != "" && d.TenantID != tenant {
		return nil, fmt.Errorf("%w: workflow %s", ErrNotFound, id)
	}
	return d, nil
}

// ListWorkflows lists a tenant's workflows ("" = every tenant).
func (k *Kit) ListWorkflows(ctx context.Context, tenant string) ([]*Definition, error) {
	return k.store.ListWorkflows(ctx, WorkflowFilter{TenantID: tenant})
}

// UpdateWorkflow replaces a workflow's definition. d.Version must equal the
// stored version (ErrConflict otherwise); the saved version is one higher.
// An enabled workflow is only saved when it has no errors.
func (k *Kit) UpdateWorkflow(ctx context.Context, tenant string, d *Definition) (*SaveResult, error) {
	cur, err := k.GetWorkflow(ctx, tenant, d.ID)
	if err != nil {
		return nil, err
	}
	if d.Version != 0 && d.Version != cur.Version {
		return nil, fmt.Errorf("%w: workflow was changed elsewhere (version %d, you have %d)", ErrConflict, cur.Version, d.Version)
	}
	cp := *d
	cp.TenantID = cur.TenantID
	cp.CreatedAt = cur.CreatedAt
	cp.UpdatedAt = k.now().UTC()
	cp.Version = cur.Version + 1
	k.prepare(&cp)
	cp.Trigger.WebhookToken = ""
	if cp.Trigger.Type == TriggerWebhook {
		cp.Trigger.WebhookToken = cur.Trigger.WebhookToken
		if cp.Trigger.WebhookToken == "" {
			cp.Trigger.WebhookToken = randomID("", 24)
		}
	}
	issues := k.Validate(&cp)
	if cp.Enabled && HasErrors(issues) {
		msg := "fix the workflow's errors before enabling it"
		if cur.Enabled {
			msg = "this workflow is live; fix its errors to save, or disable it first"
		}
		return nil, &ValidationError{Message: msg, Issues: issues}
	}
	if err := k.store.PutWorkflow(ctx, &cp); err != nil {
		return nil, err
	}
	k.syncCron(&cp)
	k.broker.publish(Update{Type: "workflow.updated", TenantID: cp.TenantID, WorkflowID: cp.ID})
	return &SaveResult{Workflow: &cp, Issues: issues}, nil
}

// SetEnabled turns a workflow on or off.
func (k *Kit) SetEnabled(ctx context.Context, tenant, id string, enabled bool) (*SaveResult, error) {
	cur, err := k.GetWorkflow(ctx, tenant, id)
	if err != nil {
		return nil, err
	}
	cur.Enabled = enabled
	return k.UpdateWorkflow(ctx, cur.TenantID, cur)
}

// DuplicateWorkflow copies a workflow (disabled, named "<name> (copy)").
func (k *Kit) DuplicateWorkflow(ctx context.Context, tenant, id string) (*SaveResult, error) {
	cur, err := k.GetWorkflow(ctx, tenant, id)
	if err != nil {
		return nil, err
	}
	cur.Name += " (copy)"
	cur.Enabled = false
	return k.CreateWorkflow(ctx, cur.TenantID, cur)
}

// DeleteWorkflow removes a workflow. Its runs stay in history.
func (k *Kit) DeleteWorkflow(ctx context.Context, tenant, id string) error {
	cur, err := k.GetWorkflow(ctx, tenant, id)
	if err != nil {
		return err
	}
	if err := k.store.DeleteWorkflow(ctx, id); err != nil {
		return err
	}
	cur.Enabled = false
	k.syncCron(cur)
	k.broker.publish(Update{Type: "workflow.deleted", TenantID: cur.TenantID, WorkflowID: id})
	return nil
}

// syncCron adds or removes the cron schedule of a workflow.
func (k *Kit) syncCron(d *Definition) {
	id := "workflow-kit:" + d.ID
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.cronIDs[id] {
		k.cron.Remove(id)
		delete(k.cronIDs, id)
	}
	if !d.Enabled || d.Trigger.Type != TriggerCron || k.closing {
		return
	}
	name := "workflow-kit-cron:" + d.ID
	wfID := d.ID
	tenant := d.TenantID
	trigger := workflow.New(name).Step("start", func(ctx context.Context, st *workflow.State) (any, error) {
		cur, err := k.GetWorkflow(context.Background(), tenant, wfID)
		if err != nil || !cur.Enabled || cur.Trigger.Type != TriggerCron {
			return nil, nil
		}
		ev := &Event{ID: randomID("evt_", 10), Name: "cron", TenantID: tenant, TS: k.now().UTC(),
			Data: map[string]any{"schedule": cur.Trigger.Cron}}
		run, err := k.startRun(cur, "cron", ev, runOptions{})
		if err != nil {
			return nil, err
		}
		return map[string]any{"run_id": run.ID}, nil
	}).Then().Build()
	k.engine.Register(trigger)
	if err := k.cron.Add(id, name, d.Trigger.Cron, nil); err != nil {
		k.logf("workflow-kit: cron for %s: %v", d.ID, err)
		return
	}
	k.cronIDs[id] = true
}

// ============ Events ============

// EventResult is the outcome of sending an event.
type EventResult struct {
	EventID string   `json:"event_id"`
	Runs    []string `json:"runs"`
	Resumed int      `json:"resumed"`
	// Duplicate is true when an event with the same id was already processed.
	Duplicate bool `json:"duplicate,omitempty"`
}

// SendEvent records an event for tenant: it starts runs of the tenant's
// enabled workflows triggered by it (and whose filter matches) and resumes
// runs waiting for it. Events with an id seen recently are not processed twice.
func (k *Kit) SendEvent(ctx context.Context, tenant string, ev Event) (*EventResult, error) {
	if !ValidTenantID(tenant) {
		return nil, fmt.Errorf("%w: invalid tenant id", ErrValidation)
	}
	ev.Name = strings.TrimSpace(ev.Name)
	if ev.Name == "" || len(ev.Name) > 256 {
		return nil, fmt.Errorf("%w: event name is required (max 256 characters)", ErrValidation)
	}
	if ev.ID == "" {
		ev.ID = randomID("evt_", 10)
	}
	if ev.TS.IsZero() {
		ev.TS = k.now().UTC()
	}
	if ev.Data == nil {
		ev.Data = map[string]any{}
	}
	ev.Data, _ = normalize(ev.Data).(map[string]any)
	ev.TenantID = tenant
	if prev, ok := k.events.get(tenant + "\x00" + ev.ID); ok {
		dup := *prev
		dup.Duplicate = true
		return &dup, nil
	}
	res := &EventResult{EventID: ev.ID, Runs: []string{}}

	wfs, err := k.store.ListWorkflows(ctx, WorkflowFilter{TenantID: tenant})
	if err != nil {
		return nil, err
	}
	scope := map[string]any{"event": eventMap(&ev)}
	var errs []error
	for _, d := range wfs {
		if !d.Enabled || d.Trigger.Type != TriggerEvent || !eventMatches(d.Trigger.Event, ev.Name) {
			continue
		}
		ok, err := d.Trigger.Filter.Evaluate(scope)
		if err != nil {
			errs = append(errs, fmt.Errorf("workflow %s filter: %w", d.ID, err))
			continue
		}
		if !ok {
			continue
		}
		evCopy := ev
		run, err := k.startRun(d, TriggerEvent, &evCopy, runOptions{})
		if err != nil {
			errs = append(errs, fmt.Errorf("workflow %s: %w", d.ID, err))
			continue
		}
		res.Runs = append(res.Runs, run.ID)
	}
	res.Resumed = k.deliver(&ev)
	k.events.put(tenant+"\x00"+ev.ID, res)
	if len(res.Runs) == 0 && len(errs) > 0 {
		return res, errors.Join(errs...)
	}
	for _, e := range errs {
		k.logf("workflow-kit: event %s: %v", ev.Name, e)
	}
	k.broker.publish(Update{Type: "event.received", TenantID: tenant, Event: &ev})
	return res, nil
}

// eventMatches reports whether an event name matches a trigger pattern
// ("billing.invoice.paid", or a prefix "billing.*", or "*").
func eventMatches(pattern, name string) bool {
	if pattern == name || pattern == "*" {
		return true
	}
	if prefix, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(name, prefix)
	}
	return false
}

// TriggerWebhook starts a run of the workflow whose webhook token is token.
func (k *Kit) TriggerWebhook(ctx context.Context, token string, data map[string]any) (*Run, error) {
	if len(token) < 16 {
		return nil, fmt.Errorf("%w: webhook", ErrNotFound)
	}
	wfs, err := k.store.ListWorkflows(ctx, WorkflowFilter{})
	if err != nil {
		return nil, err
	}
	for _, d := range wfs {
		if d.Trigger.Type == TriggerWebhook && d.Trigger.WebhookToken != "" && constantTimeEqual(d.Trigger.WebhookToken, token) {
			if !d.Enabled {
				return nil, fmt.Errorf("%w: workflow is disabled", ErrConflict)
			}
			ev := &Event{ID: randomID("evt_", 10), Name: "webhook", TenantID: d.TenantID, TS: k.now().UTC(), Data: data}
			return k.startRun(d, TriggerWebhook, ev, runOptions{})
		}
	}
	return nil, fmt.Errorf("%w: webhook", ErrNotFound)
}

// RunWorkflow starts a manual run of a saved workflow (enabled or not) with
// data as the event payload.
func (k *Kit) RunWorkflow(ctx context.Context, tenant, id string, data map[string]any) (*Run, error) {
	d, err := k.GetWorkflow(ctx, tenant, id)
	if err != nil {
		return nil, err
	}
	name := "manual"
	if d.Trigger.Type == TriggerEvent && d.Trigger.Event != "" && !strings.Contains(d.Trigger.Event, "*") {
		name = d.Trigger.Event
	}
	ev := &Event{ID: randomID("evt_", 10), Name: name, TenantID: d.TenantID, TS: k.now().UTC(), Data: data}
	return k.startRun(d, TriggerManual, ev, runOptions{})
}

// TestOptions tune a test run.
type TestOptions struct {
	// SkipDelays makes delays finish immediately and waits time out at once.
	SkipDelays bool `json:"skip_delays,omitempty"`
}

// TestRun runs an unsaved (draft) definition for tenant against a sample
// event. The run is marked Test; actions see Call.Run.Test.
func (k *Kit) TestRun(ctx context.Context, tenant string, d *Definition, ev *Event, opts TestOptions) (*Run, error) {
	if !ValidTenantID(tenant) {
		return nil, fmt.Errorf("%w: invalid tenant id", ErrValidation)
	}
	cp := *d
	cp.TenantID = tenant
	if cp.ID == "" {
		cp.ID = "draft"
	} else if saved, err := k.store.GetWorkflow(ctx, cp.ID); err == nil && saved.TenantID != tenant {
		return nil, fmt.Errorf("%w: workflow %s", ErrNotFound, cp.ID)
	}
	k.prepare(&cp)
	if ev == nil {
		ev = &Event{}
	}
	e := *ev
	if e.Name == "" {
		e.Name = cp.Trigger.Event
		if e.Name == "" || strings.Contains(e.Name, "*") {
			e.Name = "test"
		}
	}
	if e.ID == "" {
		e.ID = randomID("evt_", 10)
	}
	if e.TS.IsZero() {
		e.TS = k.now().UTC()
	}
	e.TenantID = tenant
	return k.startRun(&cp, "test", &e, runOptions{test: true, skipDelays: opts.SkipDelays})
}

// ============ Runs ============

// GetRun returns a run (with node details and its workflow version).
func (k *Kit) GetRun(ctx context.Context, tenant, id string) (*Run, error) {
	k.mu.Lock()
	ar := k.active[id]
	k.mu.Unlock()
	if ar != nil {
		r := ar.snapshot()
		if tenant != "" && r.TenantID != tenant {
			return nil, fmt.Errorf("%w: run %s", ErrNotFound, id)
		}
		return r, nil
	}
	r, err := k.store.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if tenant != "" && r.TenantID != tenant {
		return nil, fmt.Errorf("%w: run %s", ErrNotFound, id)
	}
	return r, nil
}

// ListRuns lists run summaries, newest first.
func (k *Kit) ListRuns(ctx context.Context, f RunFilter) ([]RunSummary, error) {
	runs, err := k.store.ListRuns(ctx, f)
	if err != nil {
		return nil, err
	}
	out := make([]RunSummary, len(runs))
	for i, r := range runs {
		k.mu.Lock()
		ar := k.active[r.ID]
		k.mu.Unlock()
		if ar != nil {
			r = ar.snapshot()
		}
		out[i] = r.Summary()
	}
	return out, nil
}

// CancelRun stops an active run.
func (k *Kit) CancelRun(ctx context.Context, tenant, id string) (*Run, error) {
	r, err := k.GetRun(ctx, tenant, id)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	ar := k.active[id]
	k.mu.Unlock()
	if ar == nil || r.Terminal() {
		return nil, fmt.Errorf("%w: run %s is %s", ErrConflict, id, r.Status)
	}
	ar.cancelled.Store(true)
	ar.cancel()
	select {
	case <-ar.done:
	case <-time.After(10 * time.Second):
	case <-ctx.Done():
	}
	return k.GetRun(ctx, tenant, id)
}

// RetryOptions configure RetryRun.
type RetryOptions struct {
	// FromStart re-runs every node; by default nodes that completed in the
	// original run keep their outputs and the run resumes at the failure.
	FromStart bool `json:"from_start,omitempty"`
}

// RetryRun starts a new run of a finished run's workflow version with the
// same event. Unless FromStart, completed nodes are not run again.
func (k *Kit) RetryRun(ctx context.Context, tenant, id string, opts RetryOptions) (*Run, error) {
	r, err := k.GetRun(ctx, tenant, id)
	if err != nil {
		return nil, err
	}
	if !r.Terminal() {
		return nil, fmt.Errorf("%w: run %s is still %s", ErrConflict, id, r.Status)
	}
	if r.Workflow == nil {
		return nil, fmt.Errorf("%w: run %s has no workflow snapshot", ErrConflict, id)
	}
	seed := map[string]any{}
	if !opts.FromStart {
		if st, err := k.persistence.Load(ctx, id); err == nil {
			results := st.ResultsCopy()
			for nid, nr := range r.Nodes {
				if v, ok := results[nid]; ok && nr.Status == NodeCompleted {
					seed[nid] = v
				}
			}
		}
	}
	return k.startRun(r.Workflow, "retry", r.Event, runOptions{retryOf: r.ID, seed: seed, test: r.Test})
}

// ============ Remote endpoints ============

// AddRemote registers a remote action endpoint and syncs its catalog.
func (k *Kit) AddRemote(ctx context.Context, url, secret string) (*RemoteEndpoint, error) {
	if err := validateRemoteURL(url); err != nil {
		return nil, err
	}
	if len(secret) < 16 {
		return nil, fmt.Errorf("%w: secret must be at least 16 characters", ErrValidation)
	}
	ep := &RemoteEndpoint{ID: randomID("rem_", 8), URL: url, Secret: secret, Created: k.now().UTC()}
	if _, err := k.syncRemote(ctx, ep); err != nil {
		return nil, err
	}
	pub := ep.public()
	return &pub, nil
}

// SyncRemote re-reads a remote endpoint's catalog.
func (k *Kit) SyncRemote(ctx context.Context, id string) (*RemoteEndpoint, error) {
	all, err := k.store.ListRemotes(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range all {
		if r.ID == id {
			_, err := k.syncRemote(ctx, r)
			pub := r.public()
			return &pub, err
		}
	}
	return nil, fmt.Errorf("%w: remote %s", ErrNotFound, id)
}

func (k *Kit) syncRemote(ctx context.Context, ep *RemoteEndpoint) ([]Action, error) {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	actions, err := k.remote.catalog(cctx, ep)
	ep.LastSync = k.now().UTC()
	if err != nil {
		ep.Error = err.Error()
		_ = k.store.PutRemote(ctx, ep)
		return nil, fmt.Errorf("%w: sync %s: %v", ErrValidation, ep.URL, err)
	}
	source := "remote:" + ep.ID
	var kinds []string
	var regErrs []string
	k.reg.unregisterSource(source)
	for _, a := range actions {
		a.Handler = nil
		a.Remote = ep
		a.Source = source
		if err := k.reg.Register(a); err != nil {
			regErrs = append(regErrs, err.Error())
			continue
		}
		kinds = append(kinds, a.Kind)
	}
	ep.Actions = kinds
	ep.Error = strings.Join(regErrs, "; ")
	if err := k.store.PutRemote(ctx, ep); err != nil {
		return nil, err
	}
	return actions, nil
}

// RemoveRemote deletes a remote endpoint and its actions.
func (k *Kit) RemoveRemote(ctx context.Context, id string) error {
	if err := k.store.DeleteRemote(ctx, id); err != nil {
		return err
	}
	k.reg.unregisterSource("remote:" + id)
	return nil
}

// Remotes lists remote endpoints (without secrets).
func (k *Kit) Remotes(ctx context.Context) ([]RemoteEndpoint, error) {
	all, err := k.store.ListRemotes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]RemoteEndpoint, len(all))
	for i, r := range all {
		out[i] = r.public()
	}
	return out, nil
}

// TenantSummary counts a tenant's workflows and recent runs (operator view).
type TenantSummary struct {
	TenantID  string    `json:"tenant_id"`
	Workflows int       `json:"workflows"`
	Enabled   int       `json:"enabled"`
	Updated   time.Time `json:"updated_at"`
}

// Tenants lists tenants that have workflows.
func (k *Kit) Tenants(ctx context.Context) ([]TenantSummary, error) {
	wfs, err := k.store.ListWorkflows(ctx, WorkflowFilter{})
	if err != nil {
		return nil, err
	}
	by := map[string]*TenantSummary{}
	var order []string
	for _, d := range wfs {
		t := by[d.TenantID]
		if t == nil {
			t = &TenantSummary{TenantID: d.TenantID}
			by[d.TenantID] = t
			order = append(order, d.TenantID)
		}
		t.Workflows++
		if d.Enabled {
			t.Enabled++
		}
		if d.UpdatedAt.After(t.Updated) {
			t.Updated = d.UpdatedAt
		}
	}
	out := make([]TenantSummary, 0, len(order))
	for _, id := range order {
		out = append(out, *by[id])
	}
	return out, nil
}

// ============ helpers ============

type eventLRU struct {
	mu    sync.Mutex
	max   int
	order []string
	items map[string]*EventResult
}

func newEventLRU(max int) *eventLRU {
	return &eventLRU{max: max, items: map[string]*EventResult{}}
}

func (l *eventLRU) get(k string) (*EventResult, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	v, ok := l.items[k]
	return v, ok
}

func (l *eventLRU) put(k string, v *EventResult) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.items[k]; !ok {
		l.order = append(l.order, k)
	}
	l.items[k] = v
	for len(l.order) > l.max {
		delete(l.items, l.order[0])
		l.order = l.order[1:]
	}
}

func constantTimeEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := 0; i < len(a); i++ {
		v |= a[i] ^ b[i]
	}
	return v == 0
}
