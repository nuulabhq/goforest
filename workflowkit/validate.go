package workflowkit

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/workflow"
)

// Limits on definitions.
const (
	MaxNodes        = 200
	MaxDelay        = 366 * 24 * time.Hour
	maxRetryAttempt = 20
)

var nodeIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Validate checks a definition against the registry and returns every
// problem found, errors first. A definition with no error-severity issue
// can be enabled and run; warnings (unreachable nodes, references to steps
// that only run on some paths, unknown output fields) are informational.
func Validate(def *Definition, reg *Registry) []Issue {
	v := &validator{def: def, reg: reg}
	v.run()
	sort.SliceStable(v.issues, func(i, j int) bool {
		return v.issues[i].Severity == SeverityError && v.issues[j].Severity != SeverityError
	})
	return v.issues
}

// HasErrors reports whether issues contain an error.
func HasErrors(issues []Issue) bool {
	for _, i := range issues {
		if i.Severity == SeverityError {
			return true
		}
	}
	return false
}

type validator struct {
	def    *Definition
	reg    *Registry
	issues []Issue
	g      *graph
	// ref analysis
	plan      []*planItem
	guarantee map[string]map[string]bool
}

func (v *validator) err(code, nodeID, field, format string, args ...any) {
	v.issues = append(v.issues, Issue{Severity: SeverityError, Code: code, NodeID: nodeID, Field: field, Message: fmt.Sprintf(format, args...)})
}

func (v *validator) warn(code, nodeID, field, format string, args ...any) {
	v.issues = append(v.issues, Issue{Severity: SeverityWarning, Code: code, NodeID: nodeID, Field: field, Message: fmt.Sprintf(format, args...)})
}

func (v *validator) run() {
	def := v.def
	if strings.TrimSpace(def.Name) == "" {
		v.err("name_required", "", "name", "Give the workflow a name")
	}
	if len(def.Nodes) > MaxNodes {
		v.err("too_many_nodes", "", "nodes", "A workflow can have at most %d steps", MaxNodes)
	}
	v.checkTrigger()

	seen := map[string]bool{}
	for i := range def.Nodes {
		n := &def.Nodes[i]
		switch {
		case n.ID == "":
			v.err("node_id_required", "", fmt.Sprintf("nodes[%d].id", i), "Step %d has no id", i+1)
			continue
		case !nodeIDPattern.MatchString(n.ID):
			v.err("node_id_invalid", n.ID, "id", "Step id %q may only contain letters, digits, '_' and '-'", n.ID)
		case seen[n.ID]:
			v.err("node_id_duplicate", n.ID, "id", "Two steps share the id %q", n.ID)
			continue
		}
		seen[n.ID] = true
	}
	v.g = newGraph(def)
	structural := v.checkEdges()

	if cyc := v.g.cycle(); cyc != nil {
		structural = true
		ids := make([]string, 0, len(cyc))
		for _, e := range cyc {
			ids = append(ids, e.From)
		}
		for _, e := range cyc {
			v.issues = append(v.issues, Issue{Severity: SeverityError, Code: "cycle", NodeID: e.From, EdgeID: e.ID,
				Message: "Steps form a loop (" + strings.Join(ids, " → ") + " → " + ids[0] + "); workflows must flow in one direction"})
		}
	}

	reach := v.g.reachable()
	if len(def.Nodes) > 0 && v.g.firstTarget(TriggerSource) == "" {
		v.err("no_start", "", "trigger", "Connect the trigger to the first step")
	}
	for _, id := range v.g.sortedIDs() {
		if !reach[id] {
			v.warn("unreachable", id, "", "This step is not connected to the trigger and will never run")
		}
	}
	if len(def.Nodes) == 0 {
		v.warn("empty", "", "nodes", "Add a step to the workflow")
	}

	if !structural {
		plan, err := v.g.plan()
		if err != nil {
			pe, _ := err.(*planError)
			if pe != nil {
				v.err(pe.Code, pe.NodeID, "", "%s", pe.Msg)
			} else {
				v.err("invalid_structure", "", "", "%v", err)
			}
		} else {
			v.plan = plan
			v.guarantee = guaranteed(plan)
		}
	}

	for i := range def.Nodes {
		n := &def.Nodes[i]
		if n.ID == "" {
			continue
		}
		v.checkNode(n, reach[n.ID])
	}
}

func (v *validator) checkTrigger() {
	t := v.def.Trigger
	switch t.Type {
	case TriggerEvent:
		if strings.TrimSpace(t.Event) == "" {
			v.err("trigger_event_required", "", "trigger.event", "Choose the event that starts this workflow")
		}
		v.checkCondition(t.Filter, "", "trigger.filter", nil, false)
	case TriggerCron:
		if strings.TrimSpace(t.Cron) == "" {
			v.err("trigger_cron_required", "", "trigger.cron", "Enter a schedule")
		} else if _, err := workflow.ParseCron(t.Cron); err != nil {
			v.err("trigger_cron_invalid", "", "trigger.cron", "Invalid schedule: %v", err)
		}
	case TriggerWebhook, TriggerManual:
	case "":
		v.err("trigger_required", "", "trigger.type", "Choose a trigger")
	default:
		v.err("trigger_unknown", "", "trigger.type", "Unknown trigger type %q", t.Type)
	}
}

// checkEdges validates edge endpoints and handles. It reports whether a
// structural error makes planning pointless.
func (v *validator) checkEdges() bool {
	bad := false
	type outKey struct{ from, handle string }
	counts := map[outKey]int{}
	for i, e := range v.def.Edges {
		field := fmt.Sprintf("edges[%d]", i)
		if e.From != TriggerSource {
			if _, ok := v.g.nodes[e.From]; !ok {
				v.issues = append(v.issues, Issue{Severity: SeverityError, Code: "edge_unknown_node", EdgeID: e.ID, Field: field, Message: fmt.Sprintf("Connection starts at unknown step %q", e.From)})
				bad = true
				continue
			}
		}
		if _, ok := v.g.nodes[e.To]; !ok {
			v.issues = append(v.issues, Issue{Severity: SeverityError, Code: "edge_unknown_node", EdgeID: e.ID, Field: field, Message: fmt.Sprintf("Connection ends at unknown step %q", e.To)})
			bad = true
			continue
		}
		if e.From == e.To {
			v.issues = append(v.issues, Issue{Severity: SeverityError, Code: "cycle", NodeID: e.From, EdgeID: e.ID, Message: "A step can't connect to itself"})
			bad = true
			continue
		}
		kind := ""
		if n := v.g.nodes[e.From]; n != nil {
			kind = n.Type
		}
		switch kind {
		case NodeCondition:
			if e.Handle != HandleTrue && e.Handle != HandleFalse {
				v.issues = append(v.issues, Issue{Severity: SeverityError, Code: "edge_handle_invalid", NodeID: e.From, EdgeID: e.ID, Message: "Connections from a condition must be its \"true\" or \"false\" branch"})
				bad = true
			}
		case NodeParallel:
		default:
			if e.Handle != "" {
				v.issues = append(v.issues, Issue{Severity: SeverityError, Code: "edge_handle_invalid", NodeID: e.From, EdgeID: e.ID, Message: fmt.Sprintf("Unexpected branch %q on this connection", e.Handle)})
				bad = true
			}
		}
		if kind != NodeParallel {
			k := outKey{e.From, e.Handle}
			counts[k]++
			if counts[k] == 2 {
				what := "step"
				if e.From == TriggerSource {
					what = "trigger"
				}
				msg := fmt.Sprintf("This %s has more than one next step; use a parallel step to run steps side by side", what)
				if kind == NodeCondition {
					msg = fmt.Sprintf("The %q branch has more than one next step; add a parallel step to run steps side by side", e.Handle)
				}
				nodeID := e.From
				if nodeID == TriggerSource {
					nodeID = ""
				}
				v.issues = append(v.issues, Issue{Severity: SeverityError, Code: "multiple_next", NodeID: nodeID, EdgeID: e.ID, Message: msg})
				bad = true
			}
		}
	}
	return bad
}

func (v *validator) checkNode(n *Node, reachable bool) {
	switch n.Type {
	case NodeAction:
		v.checkAction(n)
	case NodeCondition:
		if n.Condition == nil || len(n.Condition.Rules) == 0 {
			v.err("condition_required", n.ID, "condition", "Add at least one rule")
		}
		v.checkCondition(n.Condition, n.ID, "condition", n, false)
		if reachable && v.g.target(n.ID, HandleTrue) == "" && v.g.target(n.ID, HandleFalse) == "" {
			v.warn("condition_no_branches", n.ID, "", "Neither branch has a next step")
		}
	case NodeParallel:
		lanes := len(v.g.out[n.ID])
		if lanes < 2 {
			v.warn("parallel_lanes", n.ID, "", "A parallel step needs at least two lanes to be useful")
		}
	case NodeDelay:
		switch {
		case n.Delay == "" && n.Until == "":
			v.err("delay_required", n.ID, "delay", "Enter how long to wait")
		case n.Delay != "":
			if d, err := ParseDuration(n.Delay); err != nil {
				v.err("delay_invalid", n.ID, "delay", "%v", err)
			} else if d > MaxDelay {
				v.err("delay_too_long", n.ID, "delay", "Delays can be at most 366 days")
			}
		case n.Until != "":
			if len(ParseRefs(n.Until)) == 0 {
				if _, err := time.Parse(time.RFC3339, n.Until); err != nil {
					v.err("until_invalid", n.ID, "until", "Enter an RFC 3339 time (2026-01-02T15:04:05Z) or a reference")
				}
			}
			v.checkRefsIn(n.Until, n, "until", false)
		}
	case NodeWait:
		if strings.TrimSpace(n.Event) == "" {
			v.err("wait_event_required", n.ID, "event", "Choose the event to wait for")
		}
		if n.Timeout == "" {
			v.err("wait_timeout_required", n.ID, "timeout", "Enter how long to wait at most")
		} else if d, err := ParseDuration(n.Timeout); err != nil {
			v.err("wait_timeout_invalid", n.ID, "timeout", "%v", err)
		} else if d > MaxDelay {
			v.err("wait_timeout_invalid", n.ID, "timeout", "Waits can last at most 366 days")
		}
		v.checkCondition(n.Match, n.ID, "match", n, true)
	case "":
		v.err("node_type_required", n.ID, "type", "Step has no type")
	default:
		v.err("node_type_unknown", n.ID, "type", "Unknown step type %q", n.Type)
	}
	if n.OnError != "" && n.OnError != "fail" && n.OnError != "continue" {
		v.err("on_error_invalid", n.ID, "on_error", "on_error must be \"fail\" or \"continue\"")
	}
}

func (v *validator) checkAction(n *Node) {
	if n.Action == "" {
		v.err("action_required", n.ID, "action", "Choose an action")
		return
	}
	a, ok := v.reg.Get(n.Action)
	if !ok {
		v.err("action_unknown", n.ID, "action", "Action %q is not available", n.Action)
		return
	}
	if r := n.Retry; r != nil {
		if r.Attempts < 1 || r.Attempts > maxRetryAttempt {
			v.err("retry_invalid", n.ID, "retry.attempts", "Attempts must be between 1 and %d", maxRetryAttempt)
		}
		for field, d := range map[string]string{"retry.backoff": r.Backoff, "retry.max_backoff": r.MaxBackoff} {
			if d != "" {
				if _, err := ParseDuration(d); err != nil {
					v.err("retry_invalid", n.ID, field, "%v", err)
				}
			}
		}
	}
	if n.StepTimeout != "" {
		if _, err := ParseDuration(n.StepTimeout); err != nil {
			v.err("timeout_invalid", n.ID, "step_timeout", "%v", err)
		}
	}
	v.checkInputs(n, a)
}

// checkInputs validates inputs against the action's schema. Values with
// template references are checked by the referenced value's type when it is
// known (a single reference) or as text.
func (v *validator) checkInputs(n *Node, a *Action) {
	props, _ := a.Input["properties"].(map[string]any)
	required := map[string]bool{}
	for _, r := range requiredKeys(a.Input) {
		required[r] = true
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		ps, _ := props[k].(map[string]any)
		field := "inputs." + k
		val, present := n.Inputs[k]
		if !present || val == nil || val == "" {
			if required[k] {
				label := k
				if t, ok := ps["title"].(string); ok && t != "" {
					label = t
				}
				v.err("input_required", n.ID, field, "%s is required", label)
			}
			continue
		}
		if !containsRef(val) {
			for _, e := range ValidateValue(ps, val) {
				v.err("input_invalid", n.ID, joinPath(field, e.Path), "%s", capitalize(e.Message))
			}
			continue
		}
		v.checkRefsIn(val, n, field, false)
		if s, ok := val.(string); ok {
			want := schemaTypes(ps)
			if ref, single := singleRef(s); single {
				if got, known := v.refType(ref, n); known && got != "any" && len(want) > 0 && !typeAllowed(want, strings.TrimSuffix(baseType(got), "[]")) {
					v.warn("input_type_mismatch", n.ID, field, "Expects %s but %s is %s", strings.Join(want, " or "), "{{"+ref.Raw+"}}", got)
				}
			} else if len(want) > 0 && !typeAllowed(want, "string") {
				v.err("input_invalid", n.ID, field, "Expects %s; text mixed with references is always text", strings.Join(want, " or "))
			}
		}
	}
	for k := range n.Inputs {
		if _, known := props[k]; !known {
			if ap, ok := a.Input["additionalProperties"].(bool); ok && !ap {
				v.err("input_unknown", n.ID, "inputs."+k, "%q is not an input of %s", k, a.Name)
			}
		}
	}
}

func baseType(t string) string {
	if strings.HasSuffix(t, "[]") {
		return "array"
	}
	return t
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func containsRef(v any) bool {
	switch t := v.(type) {
	case string:
		return strings.Contains(t, "{{")
	case map[string]any:
		for _, x := range t {
			if containsRef(x) {
				return true
			}
		}
	case []any:
		for _, x := range t {
			if containsRef(x) {
				return true
			}
		}
	}
	return false
}

func (v *validator) checkCondition(c *Condition, nodeID, field string, n *Node, allowIncoming bool) {
	if c == nil {
		return
	}
	if c.Match != "" && c.Match != "all" && c.Match != "any" {
		v.err("condition_invalid", nodeID, field+".match", "Match must be \"all\" or \"any\"")
	}
	for i, r := range c.Rules {
		f := fmt.Sprintf("%s.rules[%d]", field, i)
		if _, ok := conditionOps[r.Op]; !ok {
			v.err("condition_invalid", nodeID, f+".op", "Unknown operator %q", r.Op)
		}
		if strings.TrimSpace(r.Left) == "" {
			v.err("condition_invalid", nodeID, f+".left", "Choose a value to compare")
		}
		if !unaryOps[r.Op] && r.Right == nil {
			v.err("condition_invalid", nodeID, f+".right", "Enter a value to compare with")
		}
		if r.Op == "matches" {
			if s, ok := r.Right.(string); ok && !containsRef(s) {
				if _, err := compilePattern(s); err != nil {
					v.err("condition_invalid", nodeID, f+".right", "Bad regular expression: %v", err)
				}
			}
		}
		left := r.Left
		if !strings.Contains(left, "{{") {
			if p := splitPath(left); len(p) > 0 && refRoots[p[0]] {
				left = "{{" + left + "}}"
			}
		}
		v.checkRefsIn(left, n, f+".left", allowIncoming)
		v.checkRefsIn(r.Right, n, f+".right", allowIncoming)
	}
}

// checkRefsIn validates every template reference inside val.
func (v *validator) checkRefsIn(val any, n *Node, field string, allowIncoming bool) {
	switch t := val.(type) {
	case string:
		for _, ref := range ParseRefs(t) {
			v.checkRef(ref, n, field, allowIncoming)
		}
	case map[string]any:
		for k, x := range t {
			v.checkRefsIn(x, n, field+"."+k, allowIncoming)
		}
	case []any:
		for i, x := range t {
			v.checkRefsIn(x, n, fmt.Sprintf("%s[%d]", field, i), allowIncoming)
		}
	}
}

func (v *validator) checkRef(ref Ref, n *Node, field string, allowIncoming bool) {
	nodeID := ""
	if n != nil {
		nodeID = n.ID
	}
	if len(ref.Path) == 0 {
		v.err("ref_invalid", nodeID, field, "Empty reference {{}}")
		return
	}
	root := ref.Path[0]
	switch root {
	case "event":
		if len(ref.Path) > 2 && ref.Path[1] == "data" {
			if et := v.eventType(); et != nil && et.Schema != nil && schemaAt(et.Schema, ref.Path[2:]) == nil {
				v.warn("ref_unknown_field", nodeID, field, "%s doesn't describe {{%s}}", et.Name, ref.Raw)
			}
		} else if len(ref.Path) == 2 && !map[string]bool{"id": true, "name": true, "data": true, "ts": true}[ref.Path[1]] {
			v.err("ref_invalid", nodeID, field, "{{%s}}: events have id, name, data and ts", ref.Raw)
		}
	case "steps":
		if len(ref.Path) < 2 {
			v.err("ref_invalid", nodeID, field, "{{%s}}: name a step, e.g. {{steps.<id>.output}}", ref.Raw)
			return
		}
		target := ref.Path[1]
		src, ok := v.g.nodes[target]
		if !ok {
			v.err("ref_unknown_step", nodeID, field, "{{%s}} refers to a step that doesn't exist", ref.Raw)
			return
		}
		if len(ref.Path) >= 3 && ref.Path[2] != "output" {
			v.err("ref_invalid", nodeID, field, "{{%s}}: use steps.%s.output", ref.Raw, target)
			return
		}
		if n != nil {
			if target == n.ID {
				v.err("ref_self", nodeID, field, "{{%s}}: a step can't use its own output", ref.Raw)
				return
			}
			if !v.g.ancestors(n.ID)[target] {
				v.err("ref_not_before", nodeID, field, "{{%s}}: %q doesn't run before this step", ref.Raw, stepLabel(src))
				return
			}
			if v.guarantee != nil {
				if g, ok := v.guarantee[n.ID]; ok && !g[target] {
					v.warn("ref_conditional", nodeID, field, "{{%s}}: %q only runs on some paths; the value may be empty", ref.Raw, stepLabel(src))
				}
			}
		}
		if len(ref.Path) > 3 {
			if out := v.outputSchema(src); out != nil && schemaAt(out, ref.Path[3:]) == nil {
				v.warn("ref_unknown_field", nodeID, field, "{{%s}}: %q has no output field %q", ref.Raw, stepLabel(src), strings.Join(ref.Path[3:], "."))
			}
		}
	case "run", "workflow", "tenant":
	case "incoming":
		if !allowIncoming {
			v.err("ref_invalid", nodeID, field, "{{%s}}: incoming is only available when matching an awaited event", ref.Raw)
		}
	default:
		v.err("ref_invalid", nodeID, field, "{{%s}}: unknown reference; start with event, steps, run, workflow or tenant", ref.Raw)
	}
}

func stepLabel(n *Node) string {
	if n.Name != "" {
		return n.Name
	}
	return n.ID
}

func (v *validator) eventType() *EventType {
	if v.def.Trigger.Type != TriggerEvent || v.reg == nil {
		return nil
	}
	et, _ := v.reg.Event(v.def.Trigger.Event)
	return et
}

// outputSchema returns the output schema of a node (nil when unknown).
func (v *validator) outputSchema(n *Node) Schema {
	return nodeOutputSchema(n, v.reg)
}

func nodeOutputSchema(n *Node, reg *Registry) Schema {
	switch n.Type {
	case NodeAction:
		if reg == nil {
			return nil
		}
		if a, ok := reg.Get(n.Action); ok {
			return a.Output
		}
	case NodeCondition:
		return Schema{"type": "object", "properties": map[string]any{"result": map[string]any{"type": "boolean", "description": "Which branch ran"}}}
	case NodeDelay:
		return Schema{"type": "object", "properties": map[string]any{"slept_until": map[string]any{"type": "string", "format": "date-time"}}}
	case NodeWait:
		var data any = map[string]any{"type": "object"}
		if reg != nil {
			if et, ok := reg.Event(n.Event); ok && et.Schema != nil {
				data = et.Schema
			}
		}
		return Schema{"type": "object", "properties": map[string]any{
			"received": map[string]any{"type": "boolean", "description": "False when the wait timed out"},
			"event": map[string]any{"type": "object", "properties": map[string]any{
				"id": map[string]any{"type": "string"}, "name": map[string]any{"type": "string"},
				"data": data, "ts": map[string]any{"type": "string"},
			}},
		}}
	}
	return nil
}

// refType returns the type of a reference when the schemas describe it.
func (v *validator) refType(ref Ref, n *Node) (string, bool) {
	if len(ref.Path) == 0 {
		return "", false
	}
	switch ref.Path[0] {
	case "event":
		if len(ref.Path) >= 3 && ref.Path[1] == "data" {
			if et := v.eventType(); et != nil && et.Schema != nil {
				if s := schemaAt(et.Schema, ref.Path[2:]); s != nil {
					return schemaTypeName(s), true
				}
			}
		}
		if len(ref.Path) == 2 && ref.Path[1] != "data" {
			return "string", true
		}
	case "steps":
		if len(ref.Path) >= 4 {
			if src, ok := v.g.nodes[ref.Path[1]]; ok {
				if out := v.outputSchema(src); out != nil {
					if s := schemaAt(out, ref.Path[3:]); s != nil {
						return schemaTypeName(s), true
					}
				}
			}
		}
	}
	return "", false
}

// Variables returns, for every node, the template references available to
// it: event fields, outputs of earlier steps and run metadata. Editors use it
// for autocomplete.
func Variables(def *Definition, reg *Registry) map[string][]Variable {
	g := newGraph(def)
	var guarantee map[string]map[string]bool
	if g.cycle() == nil {
		if plan, err := g.plan(); err == nil {
			guarantee = guaranteed(plan)
		}
	}
	base := []Variable{
		{Path: "event.name", Type: "string", Source: "event", Description: "Event name"},
		{Path: "event.id", Type: "string", Source: "event"},
		{Path: "event.ts", Type: "string", Source: "event", Description: "When the event happened"},
	}
	eventData := []Variable{{Path: "event.data", Type: "object", Source: "event", Description: "Event payload"}}
	if def.Trigger.Type == TriggerEvent && reg != nil {
		if et, ok := reg.Event(def.Trigger.Event); ok && et.Schema != nil {
			eventData = flattenSchema("event.data", et.Schema, "event", "", false, 0)
			eventData[0].Description = "Event payload"
		}
	}
	base = append(base, eventData...)
	base = append(base,
		Variable{Path: "run.id", Type: "string", Source: "run"},
		Variable{Path: "run.started_at", Type: "string", Source: "run"},
		Variable{Path: "workflow.id", Type: "string", Source: "run"},
		Variable{Path: "workflow.name", Type: "string", Source: "run"},
		Variable{Path: "tenant.id", Type: "string", Source: "run"},
	)
	out := map[string][]Variable{}
	for _, id := range g.sortedIDs() {
		vars := append([]Variable(nil), base...)
		anc := g.ancestors(id)
		for _, aid := range g.sortedIDs() {
			if !anc[aid] {
				continue
			}
			src := g.nodes[aid]
			cond := true
			if gs, ok := guarantee[id]; ok {
				cond = !gs[aid]
			}
			prefix := "steps." + aid + ".output"
			desc := stepLabel(src)
			if s := nodeOutputSchema(src, reg); s != nil {
				flat := flattenSchema(prefix, s, "step", aid, cond, 0)
				flat[0].Description = "Output of " + desc
				vars = append(vars, flat...)
			} else if src.Type != NodeParallel {
				vars = append(vars, Variable{Path: prefix, Type: "any", Source: "step", NodeID: aid, Conditional: cond, Description: "Output of " + desc})
			}
		}
		out[id] = vars
	}
	return out
}

// flattenSchema lists path and nested properties (up to 4 levels).
func flattenSchema(path string, s Schema, source, nodeID string, cond bool, depth int) []Variable {
	desc, _ := s["description"].(string)
	vars := []Variable{{Path: path, Type: schemaTypeName(s), Description: desc, Source: source, NodeID: nodeID, Conditional: cond}}
	if depth >= 4 {
		return vars
	}
	props, _ := s["properties"].(map[string]any)
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if ps, ok := props[k].(map[string]any); ok {
			vars = append(vars, flattenSchema(path+"."+k, ps, source, nodeID, cond, depth+1)...)
		}
	}
	return vars
}
