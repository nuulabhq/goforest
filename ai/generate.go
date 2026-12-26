// Package ai provides Vercel AI SDK v6-compatible primitives in Go:
// GenerateText, StreamText, structured Output schemas, and ToolLoopAgent.
package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

// OutputKind identifies the structured output mode.
type OutputKind string

const (
	OutputText   OutputKind = "text"
	OutputObject OutputKind = "object"
	OutputArray  OutputKind = "array"
	OutputChoice OutputKind = "choice"
	OutputJSON   OutputKind = "json"
)

// OutputSpec configures structured output generation for GenerateText/StreamText.
type OutputSpec struct {
	Kind    OutputKind
	Name    string
	Schema  map[string]any
	Choices []string
	Strict  bool
}

// Output provides constructors mirroring AI SDK's Output.text / Output.json.
var Output = struct {
	Text func() *OutputSpec
	JSON func() *OutputSpec
}{
	Text: func() *OutputSpec {
		return &OutputSpec{Kind: OutputText, Name: "text"}
	},
	JSON: func() *OutputSpec {
		return &OutputSpec{Kind: OutputJSON, Name: "json_output"}
	},
}

// ObjectOutput creates a structured object OutputSpec from Go type T.
func ObjectOutput[T any](name ...string) *OutputSpec {
	n := "output"
	if len(name) > 0 && name[0] != "" {
		n = name[0]
	}
	var zero T
	return &OutputSpec{
		Kind:   OutputObject,
		Name:   n,
		Schema: BuildJSONSchema(reflect.TypeOf(zero)),
		Strict: true,
	}
}

// ArrayOutput creates a structured array OutputSpec wrapping elements of type T.
func ArrayOutput[T any](name ...string) *OutputSpec {
	n := "items"
	if len(name) > 0 && name[0] != "" {
		n = name[0]
	}
	var zero T
	return &OutputSpec{
		Kind: OutputArray,
		Name: n,
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"elements": map[string]any{
					"type":  "array",
					"items": BuildJSONSchema(reflect.TypeOf(zero)),
				},
			},
			"required": []string{"elements"},
		},
		Strict: true,
	}
}

// ChoiceOutput constrains model output to one of the given string choices.
func ChoiceOutput(options ...string) *OutputSpec {
	return &OutputSpec{
		Kind:    OutputChoice,
		Name:    "choice",
		Choices: append([]string(nil), options...),
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"result": map[string]any{
					"type": "string",
					"enum": options,
				},
			},
			"required": []string{"result"},
		},
		Strict: true,
	}
}

// DefaultMaxToolSteps is the step limit GenerateText and StreamText use when
// tools are supplied and neither MaxSteps nor StopWhen is set. One step is one
// model call plus the tool calls it requested, so the default allows the model
// to call tools and then answer with the results.
const DefaultMaxToolSteps = 5

// DefaultMaxStopWhenSteps is the safety step limit applied when StopWhen
// conditions are supplied without MaxSteps.
const DefaultMaxStopWhenSteps = 20

// GenerateTextRequest configures a GenerateText or StreamText call.
//
// Step limit: MaxSteps > 0 is used as given. When MaxSteps is 0, the limit is
// DefaultMaxStopWhenSteps if StopWhen is set, DefaultMaxToolSteps if Tools
// contains at least one tool, and 1 otherwise. The loop also ends as soon as a
// step produces no tool calls.
type GenerateTextRequest struct {
	Stream         StreamOptions
	TenantBudget   *TenantBudget
	ContextBudget  *ContextBudget
	DynamicContext *DynamicContextConfig
	DynamicTools   *DynamicToolsConfig
	Compaction     *CompactionConfig
	Guardrails     *Guardrails
	Model          core.LLM
	System         string
	Instructions   string // Alias for System (AI SDK v6 convention)
	Prompt         string
	Messages       []core.ChatMessage
	Tools          *tools.Registry
	ToolChoice     *core.ToolChoice
	Output         *OutputSpec
	MaxSteps       int
	StopWhen       []StopCondition
	PrepareStep    PrepareStepFunc
	OnStepFinish   func(StepResult)
	// NeedsApproval gates the named tools behind human approval; see
	// ToolLoopConfig.NeedsApproval.
	NeedsApproval map[string]ApprovalFunc
	// Pricing computes per-step and total USD spend from token usage.
	Pricing *Pricing
	// Budget enforces hard USD cost and/or token ceilings across the run.
	Budget *Budget
	// ToolConcurrency bounds parallel tool calls within one step (0 = DefaultToolConcurrency, 1 = sequential).
	ToolConcurrency int
	Options         []core.Option
}

// EffectiveMaxSteps returns the step limit applied to this request (see the
// GenerateTextRequest documentation for the rule).
func (req GenerateTextRequest) EffectiveMaxSteps() int {
	if req.MaxSteps > 0 {
		return req.MaxSteps
	}
	if len(req.StopWhen) > 0 {
		return DefaultMaxStopWhenSteps
	}
	if req.Tools != nil && len(req.Tools.List()) > 0 {
		return DefaultMaxToolSteps
	}
	return 1
}

func (req GenerateTextRequest) agent() *ToolLoopAgent {
	return NewToolLoopAgent(ToolLoopConfig{Guardrails: req.Guardrails,
		TenantBudget:    req.TenantBudget,
		ContextBudget:   req.ContextBudget,
		DynamicContext:  req.DynamicContext,
		DynamicTools:    req.DynamicTools,
		Compaction:      req.Compaction,
		Model:           req.Model,
		Instructions:    firstNonEmpty(req.Instructions, req.System),
		Tools:           req.Tools,
		ToolChoice:      req.ToolChoice,
		Output:          req.Output,
		StopWhen:        append([]StopCondition{StepCountIs(req.EffectiveMaxSteps())}, req.StopWhen...),
		PrepareStep:     req.PrepareStep,
		OnStepFinish:    req.OnStepFinish,
		NeedsApproval:   req.NeedsApproval,
		Pricing:         req.Pricing,
		Budget:          req.Budget,
		ToolConcurrency: req.ToolConcurrency,
		Options:         req.Options,
	})
}

func (req GenerateTextRequest) history() []core.ChatMessage {
	history := append([]core.ChatMessage(nil), req.Messages...)
	if req.Prompt != "" {
		history = append(history, core.ChatMessage{Role: core.RoleUser, Content: req.Prompt})
	}
	return history
}

// StepResult captures one model + tool round-trip.
type StepResult struct {
	StepNumber   int                `json:"step_number"`
	Text         string             `json:"text"`
	ToolCalls    []core.ToolCall    `json:"tool_calls,omitempty"`
	ToolResults  []tools.ToolResult `json:"tool_results,omitempty"`
	FinishReason string             `json:"finish_reason,omitempty"`
	Usage        core.Usage         `json:"usage"`
	CostUSD      float64            `json:"cost_usd,omitempty"`
}

// GenerateTextResult holds the output of GenerateText.
type GenerateTextResult struct {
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

// AsToolLoopResult converts the result so it can be passed to
// ToolLoopAgent.ApproveAndResume / StreamApproveAndResume.
func (r *GenerateTextResult) AsToolLoopResult() *ToolLoopResult {
	if r == nil {
		return nil
	}
	return &ToolLoopResult{
		Text: r.Text, Output: r.Output, RawJSON: r.RawJSON, Steps: r.Steps,
		ToolCalls: r.ToolCalls, ToolResults: r.ToolResults, Messages: r.Messages,
		Usage: r.Usage, CostUSD: r.CostUSD, FinishReason: r.FinishReason, StoppedBy: r.StoppedBy,
		PendingApprovals: r.PendingApprovals,
	}
}

func fromLoopResult(l *ToolLoopResult) *GenerateTextResult {
	if l == nil {
		return nil
	}
	return &GenerateTextResult{
		Text: l.Text, Output: l.Output, RawJSON: l.RawJSON, Steps: l.Steps,
		ToolCalls: l.ToolCalls, ToolResults: l.ToolResults, Messages: l.Messages,
		Usage: l.Usage, CostUSD: l.CostUSD, FinishReason: l.FinishReason, StoppedBy: l.StoppedBy,
		PendingApprovals: l.PendingApprovals,
	}
}

// ObjectResult is the typed result returned by GenerateObject / StreamObject.
type ObjectResult[T any] struct {
	CostUSD float64         `json:"cost_usd,omitempty"`
	Object  T               `json:"object"`
	Raw     json.RawMessage `json:"raw"`
	Usage   core.Usage      `json:"usage"`
}

// GenerateObjectRequest configures a typed GenerateObject / StreamObject call.
type GenerateObjectRequest[T any] struct {
	Stream        StreamOptions
	Guardrails    *Guardrails
	Budget        *Budget
	Pricing       *Pricing
	TenantBudget  *TenantBudget
	ContextBudget *ContextBudget
	Model         core.LLM
	System        string
	Instructions  string
	Prompt        string
	Messages      []core.ChatMessage
	SchemaName    string
	Options       []core.Option
}

// GenerateText runs a single-step or multi-step text/tool/structured generation call.
func GenerateText(ctx context.Context, req GenerateTextRequest) (*GenerateTextResult, error) {
	if req.Model == nil {
		return nil, fmt.Errorf("ai: model is required")
	}
	return textResult(req.agent().GenerateMessages(ctx, req.history()))
}

func textResult(loopRes *ToolLoopResult, err error) (*GenerateTextResult, error) {
	if err != nil {
		if loopRes != nil && loopRes.StoppedBy == "budget" {
			return fromLoopResult(loopRes), err
		}
		return nil, err
	}
	return fromLoopResult(loopRes), nil
}

// GenerateObject generates and unmarshals a strongly-typed struct/value T.
func GenerateObject[T any](ctx context.Context, req GenerateObjectRequest[T]) (*ObjectResult[T], error) {
	return decodeObject[T](GenerateText(ctx, req.textRequest()))
}

func (req GenerateObjectRequest[T]) textRequest() GenerateTextRequest {
	return GenerateTextRequest{
		Stream:     req.Stream,
		Guardrails: req.Guardrails, Budget: req.Budget, Pricing: req.Pricing,
		ContextBudget: req.ContextBudget, TenantBudget: req.TenantBudget,
		Model:        req.Model,
		System:       req.System,
		Instructions: req.Instructions,
		Prompt:       req.Prompt,
		Messages:     req.Messages,
		Output:       ObjectOutput[T](req.SchemaName),
		Options:      req.Options,
	}
}

func decodeObject[T any](res *GenerateTextResult, err error) (*ObjectResult[T], error) {
	if err != nil {
		return nil, err
	}

	var val T
	raw := res.RawJSON
	if len(raw) == 0 {
		raw = []byte(extractJSON(res.Text))
	}
	if err := json.Unmarshal(raw, &val); err != nil {
		return nil, fmt.Errorf("ai: failed to decode structured output: %w", err)
	}

	return &ObjectResult[T]{
		Object:  val,
		Raw:     raw,
		Usage:   res.Usage,
		CostUSD: res.CostUSD,
	}, nil
}

// BuildJSONSchema constructs a JSON Schema map from a Go reflect.Type.
func BuildJSONSchema(t reflect.Type) map[string]any {
	if t == nil {
		return map[string]any{"type": "object"}
	}
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}

	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Slice, reflect.Array:
		return map[string]any{
			"type":  "array",
			"items": BuildJSONSchema(t.Elem()),
		}
	case reflect.Map:
		return map[string]any{
			"type":                 "object",
			"additionalProperties": BuildJSONSchema(t.Elem()),
		}
	case reflect.Struct:
		props := make(map[string]any)
		required := make([]string, 0)
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			tag := f.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name := f.Name
			omit := false
			if tag != "" {
				parts := strings.Split(tag, ",")
				if parts[0] != "" {
					name = parts[0]
				}
				for _, p := range parts[1:] {
					if p == "omitempty" {
						omit = true
					}
				}
			}
			prop := BuildJSONSchema(f.Type)
			if desc := f.Tag.Get("description"); desc != "" {
				prop["description"] = desc
			}
			if enumTag := f.Tag.Get("enum"); enumTag != "" {
				prop["enum"] = strings.Split(enumTag, ",")
			}
			props[name] = prop
			if !omit {
				required = append(required, name)
			}
		}
		schema := map[string]any{
			"type":                 "object",
			"properties":           props,
			"additionalProperties": false,
		}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	default:
		return map[string]any{"type": "string"}
	}
}

func extractJSON(text string) string {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "```") {
		if idx := strings.Index(trimmed, "\n"); idx != -1 {
			trimmed = trimmed[idx+1:]
		}
		if end := strings.LastIndex(trimmed, "```"); end != -1 {
			trimmed = trimmed[:end]
		}
		trimmed = strings.TrimSpace(trimmed)
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return trimmed
	}
	startObj := strings.Index(trimmed, "{")
	endObj := strings.LastIndex(trimmed, "}")
	if startObj != -1 && endObj > startObj {
		return trimmed[startObj : endObj+1]
	}
	return trimmed
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
