// Package agent provides autonomous AI agent capabilities for Forest.
// Agents can reason, plan, and execute tools to accomplish tasks.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
	"github.com/nuulabhq/goforest/trace"
)

// Config holds configuration for an Agent.
type Config struct {
	// MaxIterations limits the number of think/act cycles. Default: 10.
	MaxIterations int
	// SystemPrompt is prepended to all conversations.
	SystemPrompt string
	// Verbose enables detailed logging of agent steps.
	Verbose bool
	// StopOnError halts execution on first tool error. Default: false.
	StopOnError bool
	// StreamTokens makes RunWithEvents / Stream call the LLM's StreamChat
	// and emit EventToken chunks. Plain Run never streams.
	StreamTokens bool
}

// DefaultConfig returns sensible defaults for agent configuration.
func DefaultConfig() Config {
	return Config{
		MaxIterations: 10,
		SystemPrompt:  defaultSystemPrompt,
		Verbose:       false,
		StopOnError:   false,
	}
}

const defaultSystemPrompt = `You are a helpful AI assistant that can use tools to accomplish tasks.

When you need to use a tool, respond with a JSON object in this exact format:
{"action": "tool_name", "action_input": {"param1": "value1"}}

When you have the final answer and no more tools are needed, respond with:
{"action": "final_answer", "action_input": "Your final response here"}

Think step by step about what tools you need to use and in what order.
Always explain your reasoning before taking an action.`

// Agent is an autonomous AI that can reason and use tools to complete tasks.
//
// Run calls on one Agent are serialized: a second Run waits for the first to
// finish. Use separate Agents for parallel work.
type Agent struct {
	llm    core.LLM
	tools  *tools.Registry
	memory Memory
	config Config
	hooks  Hooks
	id     string // set with WithID; reported as agent_id in traces

	runMu sync.Mutex // serializes Run

	mu        sync.Mutex // guards messages and cancelRun
	messages  []core.Message
	cancelRun context.CancelFunc
}

// New creates a new Agent with the given LLM and tools.
func New(llm core.LLM, registry *tools.Registry, opts ...Option) *Agent {
	agent := &Agent{
		llm:      llm,
		tools:    registry,
		memory:   NewBufferMemory(20), // Default to 20 message buffer
		config:   DefaultConfig(),
		messages: make([]core.Message, 0),
	}
	if agent.tools == nil {
		agent.tools = tools.NewRegistry()
	}

	for _, opt := range opts {
		opt(agent)
	}

	return agent
}

// Option configures an Agent.
type Option func(*Agent)

// WithConfig sets the agent configuration.
func WithConfig(cfg Config) Option {
	return func(a *Agent) {
		a.config = cfg
	}
}

// WithMemory sets a custom memory implementation.
func WithMemory(mem Memory) Option {
	return func(a *Agent) {
		a.memory = mem
	}
}

// WithMaxIterations sets the maximum number of iterations.
func WithMaxIterations(n int) Option {
	return func(a *Agent) {
		a.config.MaxIterations = n
	}
}

// WithSystemPrompt sets a custom system prompt.
func WithSystemPrompt(prompt string) Option {
	return func(a *Agent) {
		a.config.SystemPrompt = prompt
	}
}

// WithStreamTokens enables token streaming for RunWithEvents and Stream.
func WithStreamTokens(on bool) Option {
	return func(a *Agent) {
		a.config.StreamTokens = on
	}
}

// WithID names the agent for tracing (the agent_id span attribute) and for
// ID. Without it, ID returns Name.
func WithID(id string) Option {
	return func(a *Agent) {
		a.id = id
	}
}

// ID returns the id set with WithID, or Name.
func (a *Agent) ID() string {
	if a.id != "" {
		return a.id
	}
	return a.Name()
}

// WithVerbose enables verbose logging.
func WithVerbose(v bool) Option {
	return func(a *Agent) {
		a.config.Verbose = v
	}
}

// AgentAction represents a parsed action from the LLM response.
type AgentAction struct {
	// Action is the tool name to execute.
	Action string `json:"action"`
	// ActionInput is the input to the tool (can be string or object).
	ActionInput json.RawMessage `json:"action_input"`
	// Thought is the reasoning before the action (if extracted).
	Thought string `json:"-"`
	// RawResponse is the full LLM response.
	RawResponse string `json:"-"`
}

// StepResult represents the outcome of a single agent step.
type StepResult struct {
	// Action taken by the agent.
	Action AgentAction
	// Observation from tool execution.
	Observation string
	// Error if the step failed.
	Error error
	// IsFinal indicates this is the final answer.
	IsFinal bool
}

// RunResult represents the final outcome of an agent run.
type RunResult struct {
	// Output is the final answer from the agent.
	Output string
	// Steps contains all intermediate steps taken.
	Steps []StepResult
	// Iterations is the number of think/act cycles performed.
	Iterations int
	// Error if the run failed.
	Error error
	// ToolCalls contains all tool invocations made during execution.
	ToolCalls []ToolCallRecord
}

// ToolCallRecord represents a tool invocation during agent execution.
type ToolCallRecord struct {
	Name   string
	Input  string
	Output string
}

// Run executes the agent on a task until completion or max iterations.
//
// The conversation starts with the system prompt, the messages held in the
// agent's Memory from earlier runs (plus the summary of a SummaryMemory),
// then the task. The task, each LLM response and each observation are added
// to Memory, so the next Run sees them. Reset clears it.
//
// Cancel ctx (or call Cancel) to stop a run: the context is checked before
// every step, passed to the LLM and tools, and a tool that ignores it is
// abandoned as soon as ctx is done. A cancelled run returns ctx.Err().
func (a *Agent) Run(ctx context.Context, task string) (*RunResult, error) {
	return a.run(ctx, task, nil)
}

// RunWithEvents is Run with a callback that receives RunEvents as the run
// progresses (see RunEventType). onEvent is called synchronously from the
// run goroutine; it must not call methods of the same Agent other than
// Cancel. With Config.StreamTokens the LLM is called through StreamChat and
// EventToken chunks are emitted as they arrive.
func (a *Agent) RunWithEvents(ctx context.Context, task string, onEvent func(RunEvent)) (*RunResult, error) {
	return a.run(ctx, task, onEvent)
}

// Stream runs the task in a new goroutine and returns its events. The last
// event is EventDone (Result set) or EventError (Err and Result set), after
// which the channel is closed. The channel is buffered; if the consumer
// stops reading, cancel ctx so the run can finish.
func (a *Agent) Stream(ctx context.Context, task string) <-chan RunEvent {
	ch := make(chan RunEvent, 64)
	go func() {
		defer close(ch)
		send := func(ev RunEvent) {
			select {
			case ch <- ev:
			case <-ctx.Done():
				// Keep terminal events even after cancellation if there is room.
				if ev.Type == EventDone || ev.Type == EventError {
					select {
					case ch <- ev:
					default:
					}
				}
			}
		}
		_, _ = a.run(ctx, task, send)
	}()
	return ch
}

// Cancel stops the Run currently in progress on this agent, if any, and
// reports whether there was one.
func (a *Agent) Cancel() bool {
	a.mu.Lock()
	cancel := a.cancelRun
	a.mu.Unlock()
	if cancel == nil {
		return false
	}
	cancel()
	return true
}

// runState carries per-run data through the step functions.
type runState struct {
	onEvent   func(RunEvent)
	iteration int
}

func (rs *runState) emit(ev RunEvent) {
	if rs == nil || rs.onEvent == nil {
		return
	}
	if ev.Iteration == 0 {
		ev.Iteration = rs.iteration
	}
	ev.Time = time.Now()
	rs.onEvent(ev)
}

func (a *Agent) run(parent context.Context, task string, onEvent func(RunEvent)) (*RunResult, error) {
	a.runMu.Lock()
	defer a.runMu.Unlock()

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	a.mu.Lock()
	a.cancelRun = cancel
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.cancelRun = nil
		a.mu.Unlock()
	}()

	rs := &runState{onEvent: onEvent}
	ctx, span := a.startRunSpan(ctx, task)

	// Initialize conversation: system prompt, prior memory, then the task.
	msgs := []core.Message{{Role: core.RoleSystem, Content: a.buildSystemPrompt()}}
	if sm, ok := a.memory.(interface{ GetSummary() string }); ok {
		if summary := sm.GetSummary(); summary != "" {
			msgs = append(msgs, core.Message{Role: core.RoleSystem, Content: "Summary of the earlier conversation: " + summary})
		}
	}
	msgs = append(msgs, a.memory.Get()...)
	msgs = append(msgs, core.Message{Role: core.RoleUser, Content: task})
	a.mu.Lock()
	a.messages = msgs
	a.mu.Unlock()

	// Store in memory
	a.memory.Add(core.Message{Role: core.RoleUser, Content: task})

	result := &RunResult{
		Steps:     make([]StepResult, 0),
		ToolCalls: make([]ToolCallRecord, 0),
	}

	if a.hooks.OnStart != nil {
		a.hooks.OnStart(ctx, task)
	}
	rs.emit(RunEvent{Type: EventStart, Content: task})

	finish := func(err error) (*RunResult, error) {
		defer endRunSpan(span, result, err)
		if err != nil {
			result.Error = err
			if a.hooks.OnError != nil {
				a.hooks.OnError(ctx, err)
			}
		}
		if a.hooks.OnComplete != nil {
			a.hooks.OnComplete(ctx, result)
		}
		if err != nil {
			rs.emit(RunEvent{Type: EventError, Error: err.Error(), Err: err, Result: result})
		} else {
			rs.emit(RunEvent{Type: EventDone, Content: result.Output, Result: result})
		}
		return result, err
	}

	for i := 0; i < a.config.MaxIterations; i++ {
		if err := ctx.Err(); err != nil {
			return finish(contextErr(parent, err))
		}

		result.Iterations = i + 1
		rs.iteration = i + 1

		if a.hooks.OnBeforeStep != nil {
			a.hooks.OnBeforeStep(ctx, i+1)
		}

		// Execute one step
		ictx, ispan := a.startIteration(ctx, i+1)
		stepResult, err := a.step(ictx, rs)
		endIteration(ispan, stepResult, err)
		if ctxErr := ctx.Err(); ctxErr != nil && !stepResult.IsFinal {
			result.Steps = append(result.Steps, stepResult)
			return finish(contextErr(parent, ctxErr))
		}
		if err != nil {
			result.Error = err
			if a.hooks.OnError != nil {
				a.hooks.OnError(ctx, err)
			}
			if a.config.StopOnError {
				result.Steps = append(result.Steps, stepResult)
				return finish(err)
			}
		}

		if !stepResult.IsFinal && stepResult.Action.Action != "" {
			result.ToolCalls = append(result.ToolCalls, ToolCallRecord{
				Name:   stepResult.Action.Action,
				Input:  string(stepResult.Action.ActionInput),
				Output: stepResult.Observation,
			})
		}

		result.Steps = append(result.Steps, stepResult)

		if a.hooks.OnAfterStep != nil {
			a.hooks.OnAfterStep(ctx, stepResult)
		}
		step := stepResult
		rs.emit(RunEvent{Type: EventStep, Step: &step, Content: stepResult.Observation})

		// Check if we have a final answer
		if stepResult.IsFinal {
			result.Output = stepResult.Observation
			result.Error = nil
			return finish(nil)
		}

		// Add observation to conversation for next iteration
		if stepResult.Observation != "" {
			obsMsg := core.Message{
				Role:    core.RoleUser,
				Content: fmt.Sprintf("Observation: %s", stepResult.Observation),
			}
			a.mu.Lock()
			a.messages = append(a.messages, obsMsg)
			a.mu.Unlock()
			a.memory.Add(obsMsg)
		}
	}

	return finish(fmt.Errorf("agent reached max iterations (%d) without final answer", a.config.MaxIterations))
}

// contextErr prefers the caller's context error (e.g. DeadlineExceeded) over
// the internal cancel used by Cancel.
func contextErr(parent context.Context, err error) error {
	if perr := parent.Err(); perr != nil {
		return perr
	}
	return err
}

// Step executes a single think/act cycle on the current conversation.
func (a *Agent) Step(ctx context.Context) (StepResult, error) {
	return a.step(ctx, nil)
}

func (a *Agent) step(ctx context.Context, rs *runState) (StepResult, error) {
	var result StepResult

	a.mu.Lock()
	msgs := append([]core.Message(nil), a.messages...)
	a.mu.Unlock()

	// Get LLM response
	response, err := a.generate(ctx, msgs, rs)
	if err != nil {
		result.Error = fmt.Errorf("LLM generation failed: %w", err)
		return result, result.Error
	}

	// Add assistant response to messages
	a.mu.Lock()
	a.messages = append(a.messages, core.Message{
		Role:    core.RoleAssistant,
		Content: response,
	})
	a.mu.Unlock()
	a.memory.Add(core.Message{Role: core.RoleAssistant, Content: response})

	// Parse the action from response
	action, err := a.parseAction(response)
	if err != nil {
		result.Error = fmt.Errorf("failed to parse action: %w", err)
		trace.FromContext(ctx).AddEvent("parse_error", map[string]any{trace.AttrError: err.Error()})
		result.Observation = fmt.Sprintf("Error: Could not parse your response as a valid action. Please respond with valid JSON. Error: %s", err)
		return result, nil // Don't return error, let agent self-correct
	}

	result.Action = action
	trace.FromContext(ctx).SetAttr("action", action.Action)
	if action.Thought != "" {
		trace.FromContext(ctx).AddEvent("thought", map[string]any{"text": action.Thought})
		if a.hooks.OnThought != nil {
			a.hooks.OnThought(ctx, action.Thought)
		}
		rs.emit(RunEvent{Type: EventThought, Content: action.Thought})
	}

	// Check for final answer
	if action.Action == "final_answer" {
		result.IsFinal = true
		// ActionInput could be a string or object, try to extract
		var strInput string
		if err := json.Unmarshal(action.ActionInput, &strInput); err != nil {
			// Not a string, use raw JSON
			result.Observation = string(action.ActionInput)
		} else {
			result.Observation = strInput
		}
		return result, nil
	}

	if a.hooks.OnToolCall != nil {
		a.hooks.OnToolCall(ctx, action.Action, string(action.ActionInput))
	}
	rs.emit(RunEvent{Type: EventToolCall, Tool: action.Action, Input: string(action.ActionInput)})

	// Execute the tool
	observation, err := a.executeTool(ctx, action)
	if a.hooks.OnToolResult != nil {
		a.hooks.OnToolResult(ctx, action.Action, observation, err)
	}
	ev := RunEvent{Type: EventToolResult, Tool: action.Action, Output: observation}
	if err != nil {
		ev.Error = err.Error()
		ev.Err = err
	}
	rs.emit(ev)
	if err != nil {
		result.Error = err
		result.Observation = fmt.Sprintf("Error executing tool '%s': %s", action.Action, err)
	} else {
		result.Observation = observation
	}

	return result, nil
}

// generate calls the LLM, streaming tokens as EventToken when enabled. The
// call gets an llm span unless the LLM records its own (the gateway).
func (a *Agent) generate(ctx context.Context, msgs []core.Message, rs *runState) (out string, err error) {
	ctx, span := a.startLLMSpan(ctx, msgs, rs)
	defer func() {
		span.SetOutput(out)
		span.End(err)
	}()
	if a.config.StreamTokens && rs != nil && rs.onEvent != nil {
		ch, err := a.llm.StreamChat(ctx, msgs)
		if err == nil && ch != nil {
			var sb strings.Builder
			for {
				select {
				case <-ctx.Done():
					return "", ctx.Err()
				case chunk, ok := <-ch:
					if !ok {
						if ctx.Err() != nil {
							return "", ctx.Err()
						}
						return sb.String(), nil
					}
					if chunk == "" {
						continue
					}
					sb.WriteString(chunk)
					rs.emit(RunEvent{Type: EventToken, Content: chunk})
				}
			}
		}
		// Fall back to a non-streaming call when streaming is unavailable.
	}
	return a.llm.GenerateChat(ctx, msgs)
}

// buildSystemPrompt constructs the full system prompt with tool descriptions.
func (a *Agent) buildSystemPrompt() string {
	var sb strings.Builder
	sb.WriteString(a.config.SystemPrompt)
	sb.WriteString("\n\nAvailable tools:\n")

	for _, tool := range a.tools.List() {
		sb.WriteString(fmt.Sprintf("- %s: %s\n", tool.Name, tool.Description))
	}

	return sb.String()
}

// parseAction extracts the action JSON from the LLM response.
func (a *Agent) parseAction(response string) (AgentAction, error) {
	var action AgentAction
	action.RawResponse = response

	// Try to find JSON in the response
	start := strings.Index(response, "{")
	end := strings.LastIndex(response, "}")

	if start == -1 || end == -1 || end < start {
		return action, fmt.Errorf("no JSON object found in response")
	}

	// Extract thought (text before JSON)
	if start > 0 {
		action.Thought = strings.TrimSpace(response[:start])
	}

	jsonStr := response[start : end+1]

	if err := json.Unmarshal([]byte(jsonStr), &action); err != nil {
		return action, fmt.Errorf("invalid JSON: %w", err)
	}

	if action.Action == "" {
		return action, fmt.Errorf("action field is required")
	}

	return action, nil
}

// executeTool runs the specified tool with the given input inside a tool span.
func (a *Agent) executeTool(ctx context.Context, action AgentAction) (out string, err error) {
	ctx, span := a.startToolSpan(ctx, action)
	defer func() {
		span.SetOutput(out)
		span.End(err)
	}()
	tool, exists := a.tools.Get(action.Action)
	if !exists {
		return "", fmt.Errorf("unknown tool: %s", action.Action)
	}

	if tool.Execute == nil {
		return "", fmt.Errorf("tool '%s' has no execute handler", action.Action)
	}

	// Convert ActionInput to string for tool execution
	inputStr := string(action.ActionInput)

	// If it's a JSON string, pass the unquoted value; objects/arrays remain raw JSON.
	var strInput string
	if err := json.Unmarshal(action.ActionInput, &strInput); err == nil {
		inputStr = strInput
	}

	if err := ctx.Err(); err != nil {
		return "", err
	}

	// Run the tool so a cancelled context stops the run even if the tool
	// ignores ctx (the tool goroutine is abandoned and finishes on its own).
	type toolOut struct {
		out string
		err error
	}
	done := make(chan toolOut, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- toolOut{err: fmt.Errorf("tool '%s' panicked: %v", action.Action, p)}
			}
		}()
		out, err := tool.Execute(ctx, inputStr)
		done <- toolOut{out, err}
	}()
	select {
	case r := <-done:
		return r.out, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// GetMessages returns the current conversation messages.
func (a *Agent) GetMessages() []core.Message {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]core.Message{}, a.messages...)
}

// Memory returns the agent's memory.
func (a *Agent) Memory() Memory {
	return a.memory
}

// Reset clears the agent's conversation state and its memory, so the next
// Run starts without prior context. It does not stop a running Run (use
// Cancel); if called during a run, the run keeps its own conversation but
// later runs start fresh.
func (a *Agent) Reset() {
	a.mu.Lock()
	a.messages = make([]core.Message, 0)
	a.mu.Unlock()
	a.memory.Clear()
}

// Name returns the agent's name.
func (a *Agent) Name() string {
	// Extract a name from the system prompt or return default
	if strings.HasPrefix(a.config.SystemPrompt, "You are a ") || strings.HasPrefix(a.config.SystemPrompt, "You are an ") {
		parts := strings.SplitN(a.config.SystemPrompt, ".", 2)
		if len(parts) > 0 {
			name := strings.TrimPrefix(parts[0], "You are a ")
			name = strings.TrimPrefix(name, "You are an ")
			return strings.TrimSpace(name)
		}
	}
	return "agent"
}
