package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
	"github.com/nuulabhq/goforest/trace"
)

// StopCondition determines whether a ToolLoopAgent should halt after a step.
type StopCondition func(steps []StepResult) bool

// StepCountIs stops the loop once at least n steps have completed.
func StepCountIs(n int) StopCondition {
	return func(steps []StepResult) bool {
		return len(steps) >= n
	}
}

// HasToolCall stops the loop if any step invoked the named tool.
func HasToolCall(toolName string) StopCondition {
	return func(steps []StepResult) bool {
		if len(steps) == 0 {
			return false
		}
		last := steps[len(steps)-1]
		for _, tc := range last.ToolCalls {
			if tc.Name == toolName {
				return true
			}
		}
		return false
	}
}

// PrepareStepContext is passed to PrepareStep before each step.
type PrepareStepContext struct {
	StepNumber int
	Steps      []StepResult
	Messages   []core.ChatMessage
	Model      core.LLM
}

// PrepareStepResult allows overriding model, instructions, tools, or messages per step.
type PrepareStepResult struct {
	Model        core.LLM
	Instructions string
	// ActiveTools further restricts dynamic selection. An empty non-nil slice disables all tools.
	ActiveTools []string
	ToolChoice  *core.ToolChoice
	Messages    []core.ChatMessage
}

// PrepareStepFunc dynamically adjusts step parameters before model invocation.
type PrepareStepFunc func(ctx context.Context, info PrepareStepContext) PrepareStepResult

// ApprovalFunc decides dynamically whether a tool invocation requires human approval.
type ApprovalFunc func(ctx context.Context, toolName string, arguments json.RawMessage) bool

// PendingApproval describes a tool call paused awaiting human approval.
type PendingApproval struct {
	ToolCall core.ToolCall `json:"tool_call"`
	Reason   string        `json:"reason,omitempty"`
}

// ToolLoopConfig configures a ToolLoopAgent (AI SDK v6 ToolLoopAgent equivalent).
type ToolLoopConfig struct {
	Stream         StreamOptions
	TenantBudget   *TenantBudget
	ContextBudget  *ContextBudget
	Guardrails     *Guardrails
	Model          core.LLM
	Instructions   string
	Tools          *tools.Registry
	ToolChoice     *core.ToolChoice
	Output         *OutputSpec
	StopWhen       []StopCondition
	PrepareStep    PrepareStepFunc
	OnStepFinish   func(StepResult)
	DynamicContext *DynamicContextConfig
	DynamicTools   *DynamicToolsConfig
	Compaction     *CompactionConfig
	// NeedsApproval gates tools behind human approval. When a step contains
	// gated calls, the other calls of that step still run immediately; the
	// run stops with StoppedBy "approval" and ApproveAndResume answers the
	// gated ones before the model is called again.
	NeedsApproval map[string]ApprovalFunc
	// Pricing computes per-step and cumulative USD spend from token usage.
	Pricing *Pricing
	// Budget enforces hard USD cost and/or token ceilings across the run.
	Budget *Budget
	// ToolConcurrency bounds how many of one step's tool calls run at once.
	// 0 means DefaultToolConcurrency; 1 runs them one after another (use it
	// when tools share state that isn't safe for concurrent use). Results are
	// always appended in the order the model requested the calls.
	ToolConcurrency int
	Options         []core.Option
}

// DefaultToolConcurrency is how many tool calls of one model turn run in
// parallel when ToolConcurrency is unset.
const DefaultToolConcurrency = 16

// ToolLoopResult holds the outcome of a ToolLoopAgent run.
type ToolLoopResult struct {
	Text             string             `json:"text"`
	Output           any                `json:"output,omitempty"`
	RawJSON          json.RawMessage    `json:"raw_json,omitempty"`
	Steps            []StepResult       `json:"steps"`
	ToolCalls        []core.ToolCall    `json:"tool_calls,omitempty"`
	ToolResults      []tools.ToolResult `json:"tool_results,omitempty"`
	Messages         []core.ChatMessage `json:"messages,omitempty"`
	Usage            core.Usage         `json:"usage"`
	CostUSD          float64            `json:"cost_usd,omitempty"`
	FinishReason     string             `json:"finish_reason,omitempty"`
	StoppedBy        string             `json:"stopped_by"` // "completed", "stop_condition", "approval", "budget"
	PendingApprovals []PendingApproval  `json:"pending_approvals,omitempty"`
}

// ToolLoopAgent implements a multi-step native tool-calling loop with
// stopWhen, prepareStep, structured Output, and HITL tool approvals.
type ToolLoopAgent struct {
	cfg ToolLoopConfig
}

// NewToolLoopAgent creates a reusable ToolLoopAgent.
func NewToolLoopAgent(cfg ToolLoopConfig) *ToolLoopAgent {
	if len(cfg.StopWhen) == 0 {
		cfg.StopWhen = []StopCondition{StepCountIs(DefaultMaxStopWhenSteps)}
	}
	approvals := make(map[string]ApprovalFunc, len(cfg.NeedsApproval))
	for k, v := range cfg.NeedsApproval {
		approvals[k] = v
	}
	cfg.NeedsApproval = approvals
	return &ToolLoopAgent{cfg: cfg}
}

// RequireApproval marks a tool as requiring human approval before execution.
func (a *ToolLoopAgent) RequireApproval(toolName string, fn ...ApprovalFunc) *ToolLoopAgent {
	if len(fn) > 0 && fn[0] != nil {
		a.cfg.NeedsApproval[toolName] = fn[0]
	} else {
		a.cfg.NeedsApproval[toolName] = func(context.Context, string, json.RawMessage) bool { return true }
	}
	return a
}

// Generate executes the agent loop for a single user prompt.
func (a *ToolLoopAgent) Generate(ctx context.Context, prompt string) (*ToolLoopResult, error) {
	return a.GenerateMessages(ctx, []core.ChatMessage{
		{Role: core.RoleUser, Content: prompt},
	})
}

// GenerateMessages executes the agent loop starting from an existing message list.
func (a *ToolLoopAgent) GenerateMessages(ctx context.Context, messages []core.ChatMessage) (*ToolLoopResult, error) {
	if a.cfg.Model == nil {
		return nil, fmt.Errorf("ai: model is required")
	}
	history := append([]core.ChatMessage(nil), messages...)
	return a.runLoop(ctx, history, nil, nil)
}

// Stream executes the agent loop for a prompt and streams text deltas,
// tool-call / tool-result / tool-approval-request parts and step events.
// Tool approvals configured on the agent are honored.
func (a *ToolLoopAgent) Stream(ctx context.Context, prompt string) (*StreamTextResult, error) {
	return a.StreamMessages(ctx, []core.ChatMessage{{Role: core.RoleUser, Content: prompt}})
}

// StreamMessages is Stream starting from an existing message list.
func (a *ToolLoopAgent) StreamMessages(ctx context.Context, messages []core.ChatMessage) (*StreamTextResult, error) {
	if a.cfg.Model == nil {
		return nil, fmt.Errorf("ai: model is required")
	}
	history := append([]core.ChatMessage(nil), messages...)
	return startStream(ctx, a.cfg.Stream, func(ctx context.Context, emit func(StreamPart)) (*ToolLoopResult, error) {
		return a.runLoop(ctx, history, nil, emit)
	}), nil
}

// ApproveAndResume resumes a run stopped for approval. decisions maps a tool
// call ID (or, as a fallback, a tool name) to approved/denied. Approved calls
// are executed, denied ones get a denial tool message, and any other call of
// the paused step that still lacks a tool message is executed, so every tool
// call is answered before the model is called again.
func (a *ToolLoopAgent) ApproveAndResume(ctx context.Context, prev *ToolLoopResult, decisions map[string]bool) (*ToolLoopResult, error) {
	resumed, err := a.prepareResume(ctx, prev, decisions, nil)
	if err != nil {
		return nil, err
	}
	return a.runLoop(ctx, resumed.Messages, resumed, nil)
}

// StreamApproveAndResume is the streaming form of ApproveAndResume. Use
// GenerateTextResult.AsToolLoopResult to resume from a StreamTextResult.
func (a *ToolLoopAgent) StreamApproveAndResume(ctx context.Context, prev *ToolLoopResult, decisions map[string]bool) (*StreamTextResult, error) {
	if prev == nil || prev.StoppedBy != "approval" {
		return nil, fmt.Errorf("ai: result is not awaiting approval")
	}
	return startStream(ctx, a.cfg.Stream, func(ctx context.Context, emit func(StreamPart)) (*ToolLoopResult, error) {
		resumed, err := a.prepareResume(ctx, prev, decisions, emit)
		if err != nil {
			return nil, err
		}
		return a.runLoop(ctx, resumed.Messages, resumed, emit)
	}), nil
}

func (a *ToolLoopAgent) prepareResume(ctx context.Context, prev *ToolLoopResult, decisions map[string]bool, emit func(StreamPart)) (*ToolLoopResult, error) {
	if prev == nil || prev.StoppedBy != "approval" {
		return nil, fmt.Errorf("ai: result is not awaiting approval")
	}
	if a.cfg.Model == nil {
		return nil, fmt.Errorf("ai: model is required")
	}

	res := &ToolLoopResult{
		Steps:       append([]StepResult(nil), prev.Steps...),
		ToolCalls:   append([]core.ToolCall(nil), prev.ToolCalls...),
		ToolResults: append([]tools.ToolResult(nil), prev.ToolResults...),
		Messages:    append([]core.ChatMessage(nil), prev.Messages...),
		Usage:       prev.Usage,
		CostUSD:     prev.CostUSD,
	}

	lastAssistant := -1
	for i := len(res.Messages) - 1; i >= 0; i-- {
		if res.Messages[i].Role == core.RoleAssistant {
			lastAssistant = i
			break
		}
	}
	if lastAssistant < 0 {
		return nil, fmt.Errorf("ai: no assistant tool calls to resume")
	}
	answered := map[string]bool{}
	for _, m := range res.Messages[lastAssistant+1:] {
		if m.Role == core.RoleTool {
			answered[m.ToolCallID] = true
		}
	}
	gated := map[string]bool{}
	for _, p := range prev.PendingApprovals {
		gated[p.ToolCall.ID] = true
	}

	var step *StepResult
	if n := len(res.Steps); n > 0 {
		last := res.Steps[n-1]
		last.ToolResults = append([]tools.ToolResult(nil), last.ToolResults...)
		res.Steps[n-1] = last
		step = &res.Steps[n-1]
	}

	for _, tc := range res.Messages[lastAssistant].ToolCalls {
		if answered[tc.ID] {
			continue
		}
		var tr tools.ToolResult
		var content string
		if gated[tc.ID] && !approvalDecision(decisions, tc) {
			trace.FromContext(ctx).AddEvent("approval.denied", map[string]any{trace.AttrTool: tc.Name, "tool_call_id": tc.ID})
			content = fmt.Sprintf("Tool execution '%s' was denied by human reviewer.", tc.Name)
			tr = tools.ToolResult{ToolCallID: tc.ID, Content: content, Error: "denied by human reviewer"}
		} else {
			if gated[tc.ID] {
				trace.FromContext(ctx).AddEvent("approval.granted", map[string]any{trace.AttrTool: tc.Name, "tool_call_id": tc.ID})
			}
			tr, content = a.executeTool(approvalToolContext(ctx, tc.ID), tc)
		}
		if step != nil {
			step.ToolResults = append(step.ToolResults, tr)
		}
		res.ToolResults = append(res.ToolResults, tr)
		res.Messages = append(res.Messages, core.ChatMessage{
			Role: core.RoleTool, ToolCallID: tc.ID, ToolName: tc.Name, Content: content,
		})
		if emit != nil {
			trCopy := tr
			emit(StreamPart{Type: StreamPartToolResult, ToolResult: &trCopy, ToolName: tc.Name})
		}
	}
	return res, nil
}

func approvalDecision(decisions map[string]bool, tc core.ToolCall) bool {
	if v, ok := decisions[tc.ID]; ok {
		return v
	}
	return decisions[tc.Name]
}

type toolOutcome struct {
	result  tools.ToolResult
	content string
}

// executeTools runs calls with at most ToolConcurrency in flight and returns
// their outcomes in the same order as calls.
func (a *ToolLoopAgent) executeTools(ctx context.Context, calls []core.ToolCall) []toolOutcome {
	out := make([]toolOutcome, len(calls))
	limit := a.cfg.ToolConcurrency
	if limit <= 0 {
		limit = DefaultToolConcurrency
	}
	if len(calls) <= 1 || limit == 1 {
		for i, tc := range calls {
			out[i].result, out[i].content = a.executeTool(ctx, tc)
		}
		return out
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i, tc := range calls {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			out[i].result, out[i].content = a.executeTool(ctx, tc)
		}()
	}
	wg.Wait()
	return out
}

func (a *ToolLoopAgent) executeTool(ctx context.Context, tc core.ToolCall) (tools.ToolResult, string) {
	var out string
	var execErr error
	ctx, span := startToolSpan(ctx, tc)
	defer func() {
		span.SetOutput(out)
		span.End(execErr)
	}()
	if a.cfg.Tools == nil {
		execErr = fmt.Errorf("no tool registry configured")
	} else {
		out, execErr = a.cfg.Tools.Execute(ctx, tc.Name, string(tc.Arguments))
	}
	tr := tools.ToolResult{ToolCallID: tc.ID, Content: out}
	content := out
	if execErr != nil {
		tr.Error = execErr.Error()
		content = fmt.Sprintf("Error: %v", execErr)
	}
	return tr, content
}

// runLoop drives the model/tool loop. prev carries aggregates of an earlier
// (resumed) run. emit is non-nil in streaming mode.
func (a *ToolLoopAgent) runLoop(ctx context.Context, history []core.ChatMessage, prev *ToolLoopResult, emit func(StreamPart)) (res *ToolLoopResult, err error) {
	ctx, span := a.startLoopSpan(ctx, history, prev, emit != nil)
	defer func() { endLoopSpan(span, res, err) }()
	return a.loop(ctx, history, prev, emit)
}

func (a *ToolLoopAgent) loop(ctx context.Context, history []core.ChatMessage, prev *ToolLoopResult, emit func(StreamPart)) (*ToolLoopResult, error) {
	res := &ToolLoopResult{Messages: history, StoppedBy: "completed"}
	if prev != nil {
		res.Steps = prev.Steps
		res.ToolCalls = prev.ToolCalls
		res.ToolResults = prev.ToolResults
		res.Usage = prev.Usage
		res.CostUSD = prev.CostUSD
	}

	var callOpts core.CallOptions
	for _, opt := range a.cfg.Options {
		opt(&callOpts)
	}

	for {
		if err := ctx.Err(); err != nil {
			return res, err
		}

		stepNum := len(res.Steps)
		sctx, stepSpan := startStepSpan(ctx, stepNum+1)
		stepModel := a.cfg.Model
		instructions := a.cfg.Instructions
		toolChoice := a.cfg.ToolChoice
		var activeTools map[string]bool

		if a.cfg.PrepareStep != nil {
			override := a.cfg.PrepareStep(ctx, PrepareStepContext{
				StepNumber: stepNum,
				Steps:      res.Steps,
				Messages:   res.Messages,
				Model:      stepModel,
			})
			if override.Model != nil {
				stepModel = override.Model
			}
			if override.Instructions != "" {
				instructions = override.Instructions
			}
			if override.ToolChoice != nil {
				toolChoice = override.ToolChoice
			}
			if len(override.Messages) > 0 {
				res.Messages = override.Messages
			}
			if override.ActiveTools != nil {
				activeTools = make(map[string]bool, len(override.ActiveTools))
				for _, t := range override.ActiveTools {
					activeTools[t] = true
				}
			}
		}

		modelReq := core.ModelRequest{System: appendOutputInstruction(instructions, a.cfg.Output), Messages: res.Messages, ResponseFormat: responseFormatFor(a.cfg.Output), Options: callOpts}
		if _, err := a.cfg.TenantBudget.tenant(sctx); err != nil {
			stepSpan.End(err)
			return res, err
		}
		// Apply input policy before sending queries to retrievers or embedders.
		if g := a.cfg.Guardrails; g != nil {
			if err := g.prepare(sctx, &modelReq); err != nil {
				stepSpan.End(err)
				return res, err
			}
		}
		query := latestUserQuery(modelReq.Messages)
		if a.cfg.Compaction != nil {
			cfg := *a.cfg.Compaction
			if a.cfg.TenantBudget != nil || a.cfg.ContextBudget != nil {
				cfg.Summarizer = nil
			}
			if compacted, ok := CompactMessages(sctx, modelReq.Messages, cfg); ok {
				modelReq.Messages = compacted
			}
		}
		var evidence []ContextChunk
		if dc := a.cfg.DynamicContext; dc != nil && dc.Retriever != nil && query != "" && (stepNum == 0 || dc.EveryStep) {
			topK := dc.TopK
			if topK <= 0 {
				topK = 4
			}
			chunks, err := dc.Retriever.Retrieve(sctx, query, topK)
			if err != nil {
				stepSpan.End(err)
				return res, fmt.Errorf("ai: dynamic context retrieval: %w", err)
			}
			evidence = slices.Clone(chunks[:min(topK, len(chunks))])
			if g := a.cfg.Guardrails; g != nil && g.Input != nil {
				for i := range evidence {
					c := &evidence[i]
					for _, v := range []*string{&c.Text, &c.Source, &c.Revision} {
						*v, err = g.Input(sctx, *v)
						if err != nil {
							stepSpan.End(err)
							return res, err
						}
					}
				}
			}
		}
		if dynamic := a.cfg.DynamicTools; dynamic != nil && a.cfg.Tools != nil {
			selected := dynamic.Pinned
			if query != "" {
				var err error
				selected, err = dynamic.selectTools(sctx, a.cfg.Tools, query)
				if err != nil {
					stepSpan.End(err)
					return res, fmt.Errorf("ai: dynamic tools selection: %w", err)
				}
			}
			permitted := make(map[string]bool, len(selected))
			for _, name := range selected {
				if activeTools == nil || activeTools[name] {
					permitted[name] = true
				}
			}
			activeTools = permitted
		}

		var toolSchemas []core.ToolSchema
		if a.cfg.Tools != nil {
			for _, t := range a.cfg.Tools.List() {
				if toolChoice != nil && (toolChoice.Type == core.ToolChoiceNone || (toolChoice.Type == core.ToolChoiceSpecific && t.Name != toolChoice.ToolName)) {
					continue
				}
				if activeTools != nil && !activeTools[t.Name] {
					continue
				}
				toolSchemas = append(toolSchemas, core.ToolSchema{
					Name:        t.Name,
					Description: t.Description,
					Parameters:  t.Parameters,
				})
			}
		}
		if len(toolSchemas) == 0 {
			toolChoice = nil
		}

		modelReq.Tools = toolSchemas
		modelReq.ToolChoice = toolChoice
		modelResp, charge, err := a.callModel(sctx, stepModel, modelReq, evidence, emit)
		res.Usage = res.Usage.Add(charge.Usage)
		stepCost := charge.CostUSD
		res.CostUSD += stepCost
		if err != nil {
			if errors.Is(err, ErrBudgetExceeded) {
				res.StoppedBy = "budget"
			}
			stepSpan.End(err)
			return res, err
		}
		res.Text = modelResp.Text
		res.FinishReason = modelResp.FinishReason

		step := StepResult{
			StepNumber:   stepNum + 1,
			Text:         modelResp.Text,
			ToolCalls:    modelResp.ToolCalls,
			FinishReason: modelResp.FinishReason,
			Usage:        charge.Usage,
			CostUSD:      stepCost,
		}

		if berr := a.cfg.Budget.Check(res.CostUSD, res.Usage); berr != nil {
			res.Steps = append(res.Steps, step)
			res.StoppedBy = "budget"
			stepSpan.End(berr)
			return res, berr
		}

		// Validate the whole batch before any side effect or approval request.
		for _, tc := range modelResp.ToolCalls {
			if !slices.ContainsFunc(toolSchemas, func(schema core.ToolSchema) bool { return schema.Name == tc.Name }) {
				err := fmt.Errorf("%w: %q", ErrToolNotOffered, tc.Name)
				stepSpan.End(err)
				return res, err
			}
		}

		res.Messages = append(res.Messages, core.ChatMessage{
			Role:             core.RoleAssistant,
			Content:          modelResp.Text,
			ToolCalls:        modelResp.ToolCalls,
			ProviderMetadata: modelResp.ProviderMetadata,
		})
		res.ToolCalls = append(res.ToolCalls, modelResp.ToolCalls...)

		// Gated calls wait for approval; every other call runs now so the
		// conversation never holds an unanswered tool call it can't resume.
		// Runnable calls execute concurrently; results keep the model's order.
		var pending []PendingApproval
		var runnable []core.ToolCall
		for _, tc := range modelResp.ToolCalls {
			tcCopy := tc
			if emit != nil {
				emit(StreamPart{Type: StreamPartToolCall, ToolCall: &tcCopy})
			}
			if checkFn, ok := a.cfg.NeedsApproval[tc.Name]; ok && checkFn != nil && checkFn(ctx, tc.Name, tc.Arguments) {
				pa := PendingApproval{ToolCall: tc, Reason: fmt.Sprintf("tool %q requires approval", tc.Name)}
				pending = append(pending, pa)
				stepSpan.AddEvent("approval.requested", map[string]any{trace.AttrTool: tc.Name, "tool_call_id": tc.ID})
				if emit != nil {
					emit(StreamPart{Type: StreamPartToolApprovalRequest, ToolCall: &tcCopy, Approval: &pa})
				}
				continue
			}
			runnable = append(runnable, tc)
		}

		for i, out := range a.executeTools(sctx, runnable) {
			tc := runnable[i]
			step.ToolResults = append(step.ToolResults, out.result)
			res.ToolResults = append(res.ToolResults, out.result)
			res.Messages = append(res.Messages, core.ChatMessage{
				Role:       core.RoleTool,
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				Content:    out.content,
			})
			if emit != nil {
				trCopy := out.result
				emit(StreamPart{Type: StreamPartToolResult, ToolResult: &trCopy, ToolName: tc.Name})
			}
		}

		res.Steps = append(res.Steps, step)
		endStepSpan(stepSpan, step, len(pending))
		if a.cfg.OnStepFinish != nil {
			a.cfg.OnStepFinish(step)
		}
		if emit != nil {
			stepCopy := step
			emit(StreamPart{Type: StreamPartStepFinish, Step: &stepCopy, FinishReason: step.FinishReason, Usage: &stepCopy.Usage})
		}

		if len(pending) > 0 {
			res.PendingApprovals = pending
			res.StoppedBy = "approval"
			return res, nil
		}

		// Stop if no tool calls were requested (final text/object reached)
		if len(modelResp.ToolCalls) == 0 {
			res.StoppedBy = "completed"
			break
		}

		shouldStop := false
		for _, cond := range a.cfg.StopWhen {
			if cond != nil && cond(res.Steps) {
				shouldStop = true
				break
			}
		}
		if shouldStop {
			res.StoppedBy = "stop_condition"
			break
		}
	}

	if a.cfg.Output != nil && res.Text != "" {
		if a.cfg.Output.Kind == OutputText {
			res.Output = res.Text
		} else {
			raw := json.RawMessage(extractJSON(res.Text))
			res.RawJSON = raw
			if decoded, err := decodeOutputSpec(a.cfg.Output, raw); err == nil {
				res.Output = decoded
			}
		}
	}

	return res, nil
}

func responseFormatFor(spec *OutputSpec) *core.ResponseFormat {
	if spec == nil {
		return nil
	}
	switch spec.Kind {
	case OutputJSON:
		if spec.Schema == nil {
			return &core.ResponseFormat{Type: "json_object"}
		}
		return &core.ResponseFormat{Type: "json_schema", Name: spec.Name, Schema: spec.Schema, Strict: spec.Strict}
	case OutputObject, OutputArray, OutputChoice:
		if spec.Schema == nil {
			return &core.ResponseFormat{Type: "json_object"}
		}
		return &core.ResponseFormat{
			Type:   "json_schema",
			Name:   spec.Name,
			Schema: spec.Schema,
			Strict: spec.Strict,
		}
	}
	return nil
}

// ErrToolNotOffered rejects model calls outside the current step's schemas.
var ErrToolNotOffered = errors.New("ai: tool was not offered to the model")

// callModel accounts for every dispatched attempt, including failures and
// tool-loop retries. Guarded responses are buffered until the policy accepts.
func (a *ToolLoopAgent) callModel(ctx context.Context, model core.LLM, req core.ModelRequest, chunks []ContextChunk, emit func(StreamPart)) (*core.ModelResponse, BudgetCharge, error) {
	var total BudgetCharge
	g := a.cfg.Guardrails
	attempt := func(c context.Context, candidate *modelAttempt) (*core.ModelResponse, error) {
		mc := candidate.config
		pricing, window := a.cfg.Pricing, a.cfg.ContextBudget
		if candidate.fallback || pricing == nil {
			pricing = mc.Pricing
		}
		if mc.ContextBudget != nil && (candidate.fallback || window == nil) {
			window = mc.ContextBudget
		}
		request := req
		if candidate.fallback && mc.MaxOutputTokens > 0 && (request.Options.MaxTokens <= 0 || mc.MaxOutputTokens < request.Options.MaxTokens) {
			request.Options.MaxTokens = mc.MaxOutputTokens
		}
		request, n, err := a.fitRequest(c, mc.Model, request, chunks, window)
		if err != nil {
			candidate.noRetry = true
			return nil, err
		}
		if a.cfg.Budget != nil && a.cfg.Budget.MaxCostUSD > 0 && pricing == nil {
			candidate.noRetry = true
			return nil, errors.New("ai: cost budget requires model pricing")
		}
		hold, proposed, err := a.cfg.TenantBudget.reserve(c, n, request.Options.MaxTokens, pricing)
		if err != nil {
			candidate.noRetry = true
			return nil, err
		}
		c, span := startModelSpan(c, mc.Model, request, emit != nil)
		var send func(StreamPart)
		guarded := g != nil && g.Output != nil
		if emit != nil && !guarded {
			send = func(p StreamPart) {
				// Never replay a partial stream from a second provider.
				candidate.noRetry = true
				emit(p)
			}
		}
		resp, err := a.callModelInner(c, mc.Model, request, send)
		if err == nil && resp == nil {
			err = errors.New("ai: provider returned nil response")
		}
		charge, settleErr := settleAttempt(c, hold, proposed, pricing, resp)
		total = total.add(charge)
		if settleErr != nil {
			candidate.noRetry = true
			err = errors.Join(err, settleErr)
		}
		if err == nil {
			err = c.Err()
		}
		if span != nil && pricing != nil && (resp != nil || charge.Estimated) {
			span.SetAttr(trace.AttrCostUSD, charge.CostUSD)
		}
		if err == nil && guarded {
			candidate.noRetry = true
			if err = g.Output(c, resp); err == nil && emit != nil && resp.Text != "" {
				emit(StreamPart{Type: StreamPartTextDelta, Text: resp.Text})
				newPartialObjectEmitter(a.cfg.Output, emit).add(resp.Text)
			}
		}
		if err != nil && resp != nil {
			// Metadata is useful for rejected responses. Their content is not.
			resp = &core.ModelResponse{Usage: resp.Usage, Provider: resp.Provider, Model: resp.Model}
		}
		endModelSpan(span, resp, err)
		return resp, err
	}
	var resp *core.ModelResponse
	var err error
	if r, ok := model.(*resilientLLM); ok {
		resp, err = runAttempts(ctx, r, attempt)
	} else {
		c, cancel := context.WithCancel(ctx)
		defer cancel()
		resp, err = attempt(c, &modelAttempt{config: ModelConfig{Model: model}})
	}
	return resp, total, err
}

func (a *ToolLoopAgent) callModelInner(ctx context.Context, model core.LLM, req core.ModelRequest, emit func(StreamPart)) (*core.ModelResponse, error) {
	opts := a.cfg.Options
	if req.Options.MaxTokens > 0 {
		opts = append(slices.Clone(opts), core.WithMaxTokens(req.Options.MaxTokens))
	}
	if emit == nil {
		return invokeModel(ctx, model, req, opts...)
	}

	partial := newPartialObjectEmitter(a.cfg.Output, emit)

	if ts, ok := model.(core.ToolStreamer); ok {
		events, err := ts.StreamWithTools(ctx, req)
		if err != nil {
			return nil, err
		}
		if events == nil {
			return nil, errors.New("ai: provider returned nil stream")
		}
		for {
			var ev core.ModelStreamEvent
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case item, ok := <-events:
				if !ok {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					return nil, errors.New("ai: model stream ended without a final response")
				}
				ev = item
			}
			switch {
			case ev.Err != nil:
				return ev.Response, ev.Err
			case ev.Response != nil:
				return ev.Response, nil
			case ev.ReasoningDelta != "":
				emit(StreamPart{Type: StreamPartReasoningDelta, Text: ev.ReasoningDelta})
			case ev.ToolDelta != nil:
				emit(StreamPart{Type: StreamPartToolDelta, ToolDelta: ev.ToolDelta})
			case ev.TextDelta != "":
				emit(StreamPart{Type: StreamPartTextDelta, Text: ev.TextDelta})
				partial.add(ev.TextDelta)
			}
		}
	}
	if len(req.Tools) == 0 {
		stream, err := model.StreamChat(ctx, toCoreMessages(req), opts...)
		if err != nil {
			return nil, err
		}
		var sb strings.Builder
		if stream == nil {
			return nil, errors.New("ai: provider returned nil stream")
		}
	read:
		for {
			var chunk string
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case item, ok := <-stream:
				if !ok {
					break read
				}
				chunk = item
			}
			sb.WriteString(chunk)
			emit(StreamPart{Type: StreamPartTextDelta, Text: chunk})
			partial.add(chunk)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return &core.ModelResponse{Text: sb.String(), FinishReason: "stop"}, nil
	}

	resp, err := invokeModel(ctx, model, req, opts...)
	if err != nil {
		return nil, err
	}
	if resp.Text != "" {
		emit(StreamPart{Type: StreamPartTextDelta, Text: resp.Text})
		partial.add(resp.Text)
	}
	return resp, nil
}

// partialObjectEmitter emits object-delta parts whenever the accumulated step
// text becomes a new valid JSON document.
type partialObjectEmitter struct {
	enabled bool
	emit    func(StreamPart)
	buf     strings.Builder
	last    string
}

func newPartialObjectEmitter(spec *OutputSpec, emit func(StreamPart)) *partialObjectEmitter {
	return &partialObjectEmitter{enabled: spec != nil && spec.Kind != OutputText, emit: emit}
}

func (p *partialObjectEmitter) add(delta string) {
	if !p.enabled {
		return
	}
	p.buf.WriteString(delta)
	candidate := extractJSON(p.buf.String())
	if candidate == p.last || !json.Valid([]byte(candidate)) {
		return
	}
	p.last = candidate
	p.emit(StreamPart{Type: StreamPartPartialObject, Object: json.RawMessage(candidate)})
}

func toCoreMessages(req core.ModelRequest) []core.Message {
	msgs := make([]core.Message, 0, len(req.Messages)+1)
	if req.System != "" {
		msgs = append(msgs, core.Message{Role: core.RoleSystem, Content: req.System})
	}
	for _, m := range req.Messages {
		msgs = append(msgs, core.Message{Role: m.Role, Content: m.Content, Parts: m.Parts})
	}
	return msgs
}

func invokeModel(ctx context.Context, model core.LLM, req core.ModelRequest, opts ...core.Option) (*core.ModelResponse, error) {
	if toolLLM, ok := model.(core.ToolLLM); ok {
		return toolLLM.GenerateWithTools(ctx, req)
	}

	// Fallback for plain core.LLM implementations
	text, err := model.GenerateChat(ctx, toCoreMessages(req), opts...)
	if err != nil {
		return nil, err
	}
	return &core.ModelResponse{
		Text:         text,
		FinishReason: "stop",
	}, nil
}

// appendOutputInstruction adds a JSON instruction to the system prompt for
// structured outputs. Text outputs leave the prompt unchanged.
func appendOutputInstruction(base string, spec *OutputSpec) string {
	if spec == nil || spec.Kind == OutputText || spec.Kind == "" {
		return base
	}
	var extra string
	if spec.Schema == nil {
		extra = "Respond ONLY with valid JSON."
	} else {
		schemaBytes, _ := json.Marshal(spec.Schema)
		extra = fmt.Sprintf("Respond ONLY with valid JSON matching this JSON Schema:\n%s", string(schemaBytes))
	}
	if strings.TrimSpace(base) == "" {
		return extra
	}
	return base + "\n\n" + extra
}

func decodeOutputSpec(spec *OutputSpec, raw json.RawMessage) (any, error) {
	if spec == nil {
		return nil, nil
	}
	if spec.Kind == OutputChoice {
		var wrapper struct {
			Result string `json:"result"`
		}
		if err := json.Unmarshal(raw, &wrapper); err != nil {
			return nil, err
		}
		return wrapper.Result, nil
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}
