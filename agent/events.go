package agent

import "time"

// RunEventType identifies a RunEvent.
type RunEventType string

const (
	// EventStart: the run began. Content is the task.
	EventStart RunEventType = "start"
	// EventToken: a chunk of LLM output (only with Config.StreamTokens).
	EventToken RunEventType = "token"
	// EventThought: reasoning text before the action JSON.
	EventThought RunEventType = "thought"
	// EventToolCall: a tool is about to run. Tool and Input are set.
	EventToolCall RunEventType = "tool_call"
	// EventToolResult: a tool returned. Tool, Output and Error are set.
	EventToolResult RunEventType = "tool_result"
	// EventStep: a think/act cycle finished. Step is set; Content is the
	// observation (or final answer).
	EventStep RunEventType = "step"
	// EventDone: the run finished with a final answer. Content is the
	// output; Result is set. Always the last event of a successful run.
	EventDone RunEventType = "done"
	// EventError: the run failed or was cancelled. Error/Err and Result are
	// set. Always the last event of a failed run.
	EventError RunEventType = "error"
)

// RunEvent is one event of a run, delivered by RunWithEvents or Stream. It
// marshals to JSON for SSE / WebSocket use (Step, Result and Err are
// omitted; use the string fields).
type RunEvent struct {
	Type      RunEventType `json:"type"`
	Iteration int          `json:"iteration,omitempty"`
	Content   string       `json:"content,omitempty"`
	Tool      string       `json:"tool,omitempty"`
	Input     string       `json:"input,omitempty"`
	Output    string       `json:"output,omitempty"`
	Error     string       `json:"error,omitempty"`
	Time      time.Time    `json:"time"`

	Step   *StepResult `json:"-"`
	Result *RunResult  `json:"-"`
	Err    error       `json:"-"`
}
