package workflowkit

import (
	"encoding/json"
	"time"
)

// TriggerSource is the reserved id of the trigger in edges: an edge from
// "$trigger" points at the first node of the workflow.
const TriggerSource = "$trigger"

// Trigger types.
const (
	TriggerEvent   = "event"
	TriggerCron    = "cron"
	TriggerWebhook = "webhook"
	TriggerManual  = "manual"
)

// Node types.
const (
	NodeAction    = "action"
	NodeCondition = "condition"
	NodeParallel  = "parallel"
	NodeDelay     = "delay"
	NodeWait      = "wait_for_event"
)

// Edge handles of condition nodes.
const (
	HandleTrue  = "true"
	HandleFalse = "false"
)

// Definition is a workflow built by an end user: a trigger, nodes and the
// edges between them. Every workflow belongs to one tenant (an end-user
// account of the embedding application). Version increases on every save
// and is used for optimistic concurrency: an update must carry the version
// it was based on.
type Definition struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Version     int       `json:"version"`
	Enabled     bool      `json:"enabled"`
	Trigger     Trigger   `json:"trigger"`
	Nodes       []Node    `json:"nodes"`
	Edges       []Edge    `json:"edges"`
	Layout      string    `json:"layout,omitempty"` // "auto" (default) or "manual": use node positions
	CreatedAt   time.Time `json:"created_at,omitzero"`
	UpdatedAt   time.Time `json:"updated_at,omitzero"`
	// Meta is free-form data for the embedding application (labels, owner).
	Meta map[string]any `json:"meta,omitempty"`
}

// Trigger starts runs of a workflow.
type Trigger struct {
	Type string `json:"type"` // event, cron, webhook or manual
	// Event is the event name for event triggers. A trailing ".*" matches a
	// prefix ("billing.*").
	Event string `json:"event,omitempty"`
	// Filter, when set, must match the event for a run to start.
	Filter *Condition `json:"filter,omitempty"`
	// Cron is a cron expression ("0 9 * * 1-5", "@every 15m") for cron triggers.
	Cron string `json:"cron,omitempty"`
	// WebhookToken is assigned by the kit for webhook triggers; the webhook
	// URL is /api/workflow-kit/hooks/<token>. Read-only.
	WebhookToken string `json:"webhook_token,omitempty"`
}

// Node is one step of a workflow.
type Node struct {
	ID   string `json:"id"`
	Type string `json:"type"` // action, condition, parallel, delay, wait_for_event
	Name string `json:"name,omitempty"`
	// Action is the kind of the registered action (type "action").
	Action string `json:"action,omitempty"`
	// Inputs are the action's inputs. String values may contain template
	// references such as "{{event.data.email}}" or "{{steps.n1.output.id}}";
	// a string that is exactly one reference keeps the referenced value's type.
	Inputs map[string]any `json:"inputs,omitempty"`
	// Condition decides a condition node's branch (edges with handle "true"
	// and "false").
	Condition *Condition `json:"condition,omitempty"`
	// Delay is a duration ("30s", "15m", "2h", "3d") for delay nodes. Until
	// (an RFC 3339 time or a template resolving to one) may be used instead.
	Delay string `json:"delay,omitempty"`
	Until string `json:"until,omitempty"`
	// Event, Match and Timeout configure wait_for_event nodes: the run waits
	// for the named event (from the same tenant) matching Match, for at most
	// Timeout. In Match, "{{incoming.data.x}}" refers to the awaited event.
	Event   string     `json:"event,omitempty"`
	Match   *Condition `json:"match,omitempty"`
	Timeout string     `json:"timeout,omitempty"`
	// Retry and StepTimeout apply to action nodes. StepTimeout bounds each attempt.
	Retry       *RetryConfig `json:"retry,omitempty"`
	StepTimeout string       `json:"step_timeout,omitempty"`
	// OnError is "fail" (default: the run fails) or "continue" (the node's
	// output becomes {"error": "..."} and the run goes on).
	OnError  string    `json:"on_error,omitempty"`
	Position *Position `json:"position,omitempty"`
	Disabled bool      `json:"disabled,omitempty"` // skipped at run time
}

// Position is a node's position on the editor canvas.
type Position struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// RetryConfig is a per-node retry policy.
type RetryConfig struct {
	// Attempts is the total number of attempts (1 = no retry). Max 20.
	Attempts int `json:"attempts"`
	// Backoff is the delay before the second attempt ("1s"); it doubles for
	// each further attempt, up to MaxBackoff (default 5m).
	Backoff    string `json:"backoff,omitempty"`
	MaxBackoff string `json:"max_backoff,omitempty"`
}

// Edge connects two nodes. From may be TriggerSource.
type Edge struct {
	ID     string `json:"id,omitempty"`
	From   string `json:"from"`
	To     string `json:"to"`
	Handle string `json:"handle,omitempty"` // "true"/"false" on condition nodes
}

// Condition is a list of rules combined with "all" (AND, the default) or "any" (OR).
type Condition struct {
	Match string `json:"match,omitempty"` // all | any
	Rules []Rule `json:"rules"`
}

// Rule compares Left (usually a template such as "{{event.data.plan}}") with
// Right using Op.
//
// Ops: eq, neq, gt, gte, lt, lte, contains, not_contains, starts_with,
// ends_with, in, not_in, exists, not_exists, empty, not_empty, matches
// (regular expression), is_true, is_false.
type Rule struct {
	Left  string `json:"left"`
	Op    string `json:"op"`
	Right any    `json:"right,omitempty"`
}

// Event is something that happened in a tenant's account. Posting an event
// starts runs of the tenant's enabled workflows triggered by it and resumes
// runs waiting for it.
type Event struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Data     map[string]any `json:"data"`
	TenantID string         `json:"tenant_id,omitempty"`
	TS       time.Time      `json:"ts"`
}

// Run statuses.
const (
	RunRunning   = "running"
	RunWaiting   = "waiting" // sleeping or waiting for an event
	RunCompleted = "completed"
	RunFailed    = "failed"
	RunCancelled = "cancelled"
)

// Node statuses in a run.
const (
	NodePending   = "pending"
	NodeRunning   = "running"
	NodeCompleted = "completed"
	NodeFailed    = "failed"
	NodeSkipped   = "skipped"
	NodeSleeping  = "sleeping"
	NodeWaiting   = "waiting"
	NodeCancelled = "cancelled"
)

// Run is one execution of a workflow. Workflow is the definition version
// that ran, so the run can be drawn even after the workflow changed.
type Run struct {
	ID              string              `json:"id"`
	TenantID        string              `json:"tenant_id"`
	WorkflowID      string              `json:"workflow_id"`
	WorkflowName    string              `json:"workflow_name"`
	WorkflowVersion int                 `json:"workflow_version"`
	Status          string              `json:"status"`
	Trigger         string              `json:"trigger"` // event, cron, webhook, manual, test, retry
	Event           *Event              `json:"event,omitempty"`
	Nodes           map[string]*NodeRun `json:"nodes"`
	Error           string              `json:"error,omitempty"`
	FailedNode      string              `json:"failed_node,omitempty"`
	Test            bool                `json:"test,omitempty"`
	RetryOf         string              `json:"retry_of,omitempty"`
	TraceID         string              `json:"trace_id,omitempty"`
	StartedAt       time.Time           `json:"started_at"`
	EndedAt         time.Time           `json:"ended_at,omitzero"`
	DurationMs      int64               `json:"duration_ms,omitempty"`
	Workflow        *Definition         `json:"workflow,omitempty"`
}

// NodeRun is the state of one node in a run. Input and Output are capped
// (Config.MaxPayloadBytes); a capped value is {"_truncated": true, "preview": "..."}.
type NodeRun struct {
	NodeID    string          `json:"node_id"`
	Status    string          `json:"status"`
	Attempts  int             `json:"attempts,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	Output    json.RawMessage `json:"output,omitempty"`
	Error     string          `json:"error,omitempty"`
	Branch    string          `json:"branch,omitempty"`   // condition nodes: "true" or "false"
	WakeAt    time.Time       `json:"wake_at,omitzero"`   // delay / wait deadline
	Memoized  bool            `json:"memoized,omitempty"` // output reused (resume or retry)
	StartedAt time.Time       `json:"started_at,omitzero"`
	EndedAt   time.Time       `json:"ended_at,omitzero"`
}

// RunSummary is a Run without its node details and definition, for lists.
type RunSummary struct {
	ID              string         `json:"id"`
	TenantID        string         `json:"tenant_id"`
	WorkflowID      string         `json:"workflow_id"`
	WorkflowName    string         `json:"workflow_name"`
	WorkflowVersion int            `json:"workflow_version"`
	Status          string         `json:"status"`
	Trigger         string         `json:"trigger"`
	EventName       string         `json:"event_name,omitempty"`
	Error           string         `json:"error,omitempty"`
	FailedNode      string         `json:"failed_node,omitempty"`
	Test            bool           `json:"test,omitempty"`
	TraceID         string         `json:"trace_id,omitempty"`
	StartedAt       time.Time      `json:"started_at"`
	EndedAt         time.Time      `json:"ended_at,omitzero"`
	DurationMs      int64          `json:"duration_ms,omitempty"`
	NodeCounts      map[string]int `json:"node_counts,omitempty"`
}

// Summary returns the run's list form.
func (r *Run) Summary() RunSummary {
	s := RunSummary{
		ID: r.ID, TenantID: r.TenantID, WorkflowID: r.WorkflowID, WorkflowName: r.WorkflowName,
		WorkflowVersion: r.WorkflowVersion, Status: r.Status, Trigger: r.Trigger, Error: r.Error,
		FailedNode: r.FailedNode, Test: r.Test, TraceID: r.TraceID, StartedAt: r.StartedAt,
		EndedAt: r.EndedAt, DurationMs: r.DurationMs, NodeCounts: map[string]int{},
	}
	if r.Event != nil {
		s.EventName = r.Event.Name
	}
	for _, n := range r.Nodes {
		s.NodeCounts[n.Status]++
	}
	return s
}

// Terminal reports whether the run has finished.
func (r *Run) Terminal() bool {
	switch r.Status {
	case RunCompleted, RunFailed, RunCancelled:
		return true
	}
	return false
}

// Issue is a validation problem. NodeID / EdgeID / Field locate it so an
// editor can show it inline.
type Issue struct {
	Severity string `json:"severity"` // error | warning
	Code     string `json:"code"`
	Message  string `json:"message"`
	NodeID   string `json:"node_id,omitempty"`
	EdgeID   string `json:"edge_id,omitempty"`
	Field    string `json:"field,omitempty"` // e.g. "inputs.to", "trigger.cron", "condition.rules[0].left"
}

// Issue severities.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
)

// Variable is a template reference available at a node, for autocomplete.
type Variable struct {
	Path        string `json:"path"` // e.g. "event.data.email", "steps.n2.output.id"
	Type        string `json:"type,omitempty"`
	Description string `json:"description,omitempty"`
	Source      string `json:"source"` // event, step, run
	NodeID      string `json:"node_id,omitempty"`
	// Conditional is true when the step does not run on every path to the node.
	Conditional bool `json:"conditional,omitempty"`
}

// EventType describes an event a workflow can be triggered by, with the
// schema of its data (used for validation and autocomplete).
type EventType struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Schema      map[string]any `json:"schema,omitempty"`
}
