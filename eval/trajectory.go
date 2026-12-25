package eval

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/nuulabhq/goforest/trace"
)

// ErrTrajectoryFailed means a complete trace missed one or more policy checks.
// EvaluateTrajectory returns the report alongside this error.
var ErrTrajectoryFailed = errors.New("eval: trajectory failed")

// TrajectoryPolicy defines checks for a recorded run. RequiredTools is an
// ordered subsequence of successful calls, allowing unrelated calls between
// them. ForbiddenTools includes attempted calls, even those that failed.
// A zero limit disables that check. Thresholds are inclusive.
type TrajectoryPolicy struct {
	RequiredTools   []string `json:"required_tools,omitempty"`
	ForbiddenTools  []string `json:"forbidden_tools,omitempty"`
	FailOnToolError bool     `json:"fail_on_tool_error,omitempty"`
	MaxModelCalls   int      `json:"max_model_calls,omitempty"`
	MaxTokens       int      `json:"max_tokens,omitempty"`
	MaxCostUSD      float64  `json:"max_cost_usd,omitempty"`
}

// TrajectoryReport is safe to serialize without including any model messages,
// tool arguments, outputs or recorded error text. Use non-sensitive identifiers
// for trace IDs and tool names. Totals cover only the reported measurements.
type TrajectoryReport struct {
	TraceID       string   `json:"trace_id"`
	RootSpanID    string   `json:"root_span_id"`
	Tools         []string `json:"tools"`
	FailedTools   []string `json:"failed_tools"`
	ModelCalls    int      `json:"model_calls"`
	Tokens        int      `json:"tokens"`
	CostUSD       float64  `json:"cost_usd"`
	MissingTokens int      `json:"missing_tokens,omitempty"` // Model calls without complete token counts.
	MissingCost   int      `json:"missing_cost,omitempty"`   // Model calls without a cost estimate.
	Score         float64  `json:"score"`
	Passed        bool     `json:"passed"`
	Failures      []string `json:"failures"`
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_./:-]{0,127}$`)

func validIdentifier(s string) bool {
	return identifier.MatchString(s) && !strings.Contains(s, "//")
}

// EvaluateTrajectory scores one complete trace without re-running any models
// or tools. It orders calls by start time, then span ID for ties. Score is the
// fraction of checks passed, counting the root outcome and one check per
// enabled policy field. Any failing check returns ErrTrajectoryFailed. Missing
// measurements fail the corresponding budget check. Malformed input returns a
// zero report and a validation error.
func EvaluateTrajectory(spans []trace.SpanData, policy TrajectoryPolicy) (TrajectoryReport, error) {
	if policy.MaxModelCalls < 0 || policy.MaxTokens < 0 || policy.MaxCostUSD < 0 ||
		math.IsNaN(policy.MaxCostUSD) || math.IsInf(policy.MaxCostUSD, 0) {
		return TrajectoryReport{}, errors.New("eval: limits must be finite and nonnegative")
	}
	for _, list := range [][]string{policy.RequiredTools, policy.ForbiddenTools} {
		for _, name := range list {
			if !validIdentifier(name) {
				return TrajectoryReport{}, errors.New("eval: invalid tool name in policy")
			}
		}
	}
	root, err := validateTree(spans)
	if err != nil {
		return TrajectoryReport{}, err
	}
	r := TrajectoryReport{
		TraceID: root.TraceID, RootSpanID: root.SpanID,
		Tools: []string{}, FailedTools: []string{}, Failures: []string{},
	}

	ordered := slices.Clone(spans)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].Start.Equal(ordered[j].Start) {
			return ordered[i].SpanID < ordered[j].SpanID
		}
		return ordered[i].Start.Before(ordered[j].Start)
	})
	next := 0
	forbidden := ""
	for _, span := range ordered {
		switch span.Kind {
		case trace.KindTool:
			// MCP uses tool spans for resource and prompt reads as well.
			switch span.Attrs["mcp.method"] {
			case "resources/read", "prompts/get":
				continue
			}
			name := span.Name
			if attr, ok := span.Attrs[trace.AttrTool]; ok {
				name, _ = attr.(string)
			} else if attr, ok := span.Attrs["mcp.name"]; ok {
				name, _ = attr.(string)
			}
			if !validIdentifier(name) {
				return TrajectoryReport{}, errors.New("eval: expected a tool identifier")
			}
			r.Tools = append(r.Tools, name)
			if forbidden == "" && slices.Contains(policy.ForbiddenTools, name) {
				forbidden = name
			}
			if span.Status != trace.StatusOK {
				r.FailedTools = append(r.FailedTools, name)
			} else if next < len(policy.RequiredTools) && name == policy.RequiredTools[next] {
				next++
			}
		case trace.KindLLM:
			// Agent and step spans summarize these same calls. Only model
			// attempts contribute to counts, including gateway retries.
			if err := r.addUsage(span.Attrs); err != nil {
				return TrajectoryReport{}, err
			}
		}
	}

	checks := 0
	check := func(ok bool, message string) {
		checks++
		if !ok {
			r.Failures = append(r.Failures, message)
		}
	}
	check(root.Status == trace.StatusOK, "root span did not succeed")
	if len(policy.RequiredTools) > 0 {
		check(next == len(policy.RequiredTools), "missing successful tool sequence: "+strings.Join(policy.RequiredTools, " -> "))
	}
	if len(policy.ForbiddenTools) > 0 {
		check(forbidden == "", "forbidden tool called: "+forbidden)
	}
	if policy.FailOnToolError {
		check(len(r.FailedTools) == 0, "tool call failed or was cancelled")
	}
	if policy.MaxModelCalls > 0 {
		check(r.ModelCalls <= policy.MaxModelCalls, fmt.Sprintf("model calls exceed %d", policy.MaxModelCalls))
	}
	if policy.MaxTokens > 0 {
		if r.MissingTokens > 0 {
			check(false, "missing token usage for token budget")
		} else {
			check(r.Tokens <= policy.MaxTokens, fmt.Sprintf("tokens exceed %d", policy.MaxTokens))
		}
	}
	if policy.MaxCostUSD > 0 {
		if r.MissingCost > 0 {
			check(false, "missing model cost for cost budget")
		} else {
			check(r.CostUSD <= policy.MaxCostUSD, fmt.Sprintf("cost exceeds %g USD", policy.MaxCostUSD))
		}
	}
	r.Score = float64(checks-len(r.Failures)) / float64(checks)
	r.Passed = len(r.Failures) == 0
	if !r.Passed {
		return r, fmt.Errorf("%w: %s", ErrTrajectoryFailed, strings.Join(r.Failures, "; "))
	}
	return r, nil
}

// validateTree requires exactly one connected tree. Partial traces must not
// make a budget or a forbidden-tool check appear to pass.
func validateTree(spans []trace.SpanData) (trace.SpanData, error) {
	var root trace.SpanData
	seen := make(map[string]bool, len(spans))
	children := make(map[string][]string)
	for _, s := range spans {
		if !validIdentifier(s.TraceID) || s.TraceID != spans[0].TraceID || !validIdentifier(s.SpanID) || seen[s.SpanID] {
			return trace.SpanData{}, errors.New("eval: expected one trace with unique span IDs")
		}
		seen[s.SpanID] = true
		if s.Kind == "" || s.Start.IsZero() || s.End.IsZero() || s.End.Before(s.Start) ||
			(s.Status != trace.StatusOK && s.Status != trace.StatusError && s.Status != trace.StatusCancelled) {
			return trace.SpanData{}, errors.New("eval: expected completed spans with valid timestamps")
		}
		if s.ParentID == "" {
			if root.SpanID != "" {
				return trace.SpanData{}, errors.New("eval: multiple root spans")
			}
			root = s
		} else {
			children[s.ParentID] = append(children[s.ParentID], s.SpanID)
		}
	}
	if root.SpanID == "" {
		return trace.SpanData{}, errors.New("eval: missing root span")
	}
	// Each node has at most one parent, so a cycle cannot be reachable
	// from the unique root. Walking iteratively also handles deep traces.
	ids := []string{root.SpanID}
	for i := 0; i < len(ids); i++ {
		ids = append(ids, children[ids[i]]...)
	}
	if len(ids) != len(spans) {
		return trace.SpanData{}, errors.New("eval: missing parent or cycle in trace")
	}
	return root, nil
}

// numeric accepts both recorded Go values and numbers read back from JSON.
func numeric(value any) (float64, bool) {
	var n float64
	switch v := value.(type) {
	case int:
		n = float64(v)
	case int64:
		n = float64(v)
	case float64:
		n = v
	case json.Number:
		var err error
		if n, err = v.Float64(); err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return n, n >= 0 && !math.IsInf(n, 0)
}

func tokenCount(attrs map[string]any, key string) (int, bool, error) {
	raw, found := attrs[key]
	if !found {
		return 0, false, nil
	}
	n, ok := numeric(raw)
	if !ok || n >= float64(math.MaxInt) || n > 1<<53-1 || math.Trunc(n) != n {
		return 0, false, errors.New("eval: invalid token count")
	}
	return int(n), true, nil
}

func (r *TrajectoryReport) addUsage(attrs map[string]any) error {
	r.ModelCalls++
	total, hasTotal, err := tokenCount(attrs, "tokens_total")
	if err != nil {
		return err
	}
	in, hasIn, err := tokenCount(attrs, trace.AttrTokensIn)
	if err != nil {
		return err
	}
	out, hasOut, err := tokenCount(attrs, trace.AttrTokensOut)
	if err != nil {
		return err
	}
	if in > math.MaxInt-out {
		return errors.New("eval: token sum overflow")
	}
	if hasTotal && total < in+out {
		return errors.New("eval: inconsistent token total")
	}
	if !hasTotal && (!hasIn || !hasOut) {
		r.MissingTokens++
	}
	tokens := max(total, in+out)
	if tokens > math.MaxInt-r.Tokens {
		return errors.New("eval: token sum overflow")
	}
	r.Tokens += tokens
	if value, found := attrs[trace.AttrCostUSD]; found {
		n, ok := numeric(value)
		if !ok || math.IsInf(r.CostUSD+n, 0) {
			return errors.New("eval: invalid model cost")
		}
		r.CostUSD += n
	} else {
		r.MissingCost++
	}
	return nil
}
