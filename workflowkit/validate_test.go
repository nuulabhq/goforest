package workflowkit

import (
	"strings"
	"testing"
	"time"
)

func TestValidateValueSubset(t *testing.T) {
	s := Schema{"type": "object", "required": []any{"to"}, "additionalProperties": false, "properties": map[string]any{
		"to":    map[string]any{"type": "string", "format": "email"},
		"n":     map[string]any{"type": "integer", "minimum": 1, "maximum": 5},
		"kind":  map[string]any{"type": "string", "enum": []any{"a", "b"}},
		"tags":  map[string]any{"type": "array", "items": map[string]any{"type": "string", "minLength": 2}, "maxItems": 2},
		"code":  map[string]any{"type": "string", "pattern": "^[A-Z]{3}$"},
		"when":  map[string]any{"type": "string", "format": "date-time"},
		"ratio": map[string]any{"type": []any{"number", "null"}},
	}}
	if errs := ValidateValue(s, map[string]any{"to": "a@b.co", "n": 3, "kind": "a", "tags": []any{"xx"}, "code": "ABC", "when": "2026-01-02T03:04:05Z", "ratio": nil}); len(errs) != 0 {
		t.Fatalf("valid value rejected: %v", errs)
	}
	errs := ValidateValue(s, map[string]any{"n": 9.5, "kind": "c", "tags": []any{"x", "yy", "zz"}, "code": "abc", "when": "yesterday", "extra": 1})
	got := map[string]bool{}
	for _, e := range errs {
		got[e.Path] = true
	}
	for _, p := range []string{"to", "n", "kind", "tags", "tags[0]", "code", "when", "extra"} {
		if !got[p] {
			t.Errorf("missing error at %q in %v", p, errs)
		}
	}
	if errs := ValidateValue(Schema{"type": "integer"}, 4); len(errs) != 0 {
		t.Fatalf("Go int should be an integer: %v", errs)
	}
}

func TestTemplatesResolve(t *testing.T) {
	scope := map[string]any{
		"event": map[string]any{"data": map[string]any{"n": 42.0, "user": map[string]any{"name": "Ada"}, "items": []any{"x", "y"}}},
		"steps": map[string]any{"s1": map[string]any{"output": map[string]any{"id": "abc"}}},
	}
	if v := Resolve("{{ event.data.n }}", scope); v != 42.0 {
		t.Fatalf("single ref should keep type, got %#v", v)
	}
	if v := Resolve("Hi {{event.data.user.name}} #{{event.data.n}} {{steps.s1.output.id}} {{event.data.items[1]}} {{missing.x}}!", scope); v != "Hi Ada #42 abc y !" {
		t.Fatalf("interpolation: %#v", v)
	}
	m := Resolve(map[string]any{"a": []any{"{{event.data.user}}"}}, scope).(map[string]any)
	if m["a"].([]any)[0].(map[string]any)["name"] != "Ada" {
		t.Fatalf("nested resolve: %#v", m)
	}
	if refs := ParseRefs("{{a.b}} and {{ c[0].d }}"); len(refs) != 2 || strings.Join(refs[1].Path, ".") != "c.0.d" {
		t.Fatalf("ParseRefs: %#v", refs)
	}
}

func TestConditionOps(t *testing.T) {
	scope := map[string]any{"event": map[string]any{"data": map[string]any{
		"plan": "pro", "amount": 120.0, "tags": []any{"vip", "eu"}, "email": "ada@example.com", "flag": true, "empty": "",
	}}}
	cases := []struct {
		r    Rule
		want bool
	}{
		{Rule{"{{event.data.plan}}", "eq", "pro"}, true},
		{Rule{"event.data.plan", "neq", "free"}, true},
		{Rule{"{{event.data.amount}}", "gt", "100"}, true},
		{Rule{"{{event.data.amount}}", "lte", 100}, false},
		{Rule{"{{event.data.tags}}", "contains", "vip"}, true},
		{Rule{"{{event.data.plan}}", "in", []any{"pro", "team"}}, true},
		{Rule{"{{event.data.email}}", "ends_with", "@example.com"}, true},
		{Rule{"{{event.data.email}}", "matches", "^ada@"}, true},
		{Rule{"{{event.data.missing}}", "exists", nil}, false},
		{Rule{"{{event.data.empty}}", "empty", nil}, true},
		{Rule{"{{event.data.flag}}", "is_true", nil}, true},
		{Rule{"{{event.data.flag}}", "eq", "true"}, true},
	}
	for _, c := range cases {
		got, err := c.r.Evaluate(scope)
		if err != nil || got != c.want {
			t.Errorf("%+v = %v, %v; want %v", c.r, got, err, c.want)
		}
	}
	any := &Condition{Match: "any", Rules: []Rule{{"{{event.data.plan}}", "eq", "free"}, {"{{event.data.amount}}", "gt", 1}}}
	if ok, _ := any.Evaluate(scope); !ok {
		t.Fatal("any should match")
	}
	if d, err := ParseDuration("1d12h"); err != nil || d != 36*time.Hour {
		t.Fatalf("ParseDuration: %v %v", d, err)
	}
}

func TestValidateGoodDefinition(t *testing.T) {
	k := testKit(t, Config{})
	issues := k.Validate(branchDef())
	if HasErrors(issues) {
		t.Fatalf("unexpected errors: %+v", issues)
	}
}

func TestValidateReportsIssuesByNode(t *testing.T) {
	k := testKit(t, Config{})
	d := &Definition{
		Name:    "Bad",
		Trigger: Trigger{Type: TriggerEvent, Event: "user.signup"},
		Nodes: []Node{
			{ID: "a", Type: NodeAction, Action: "send_email", Inputs: map[string]any{"to": "not-an-email"}},
			{ID: "b", Type: NodeAction, Action: "nope"},
			{ID: "c", Type: NodeAction, Action: "add_tag", Inputs: map[string]any{"tag": "x", "score": "{{steps.a.output.message_id}}"}},
			{ID: "d", Type: NodeAction, Action: "add_tag", Inputs: map[string]any{"tag": "{{steps.zzz.output}} {{steps.e.output}} {{bogus.x}}"}},
			{ID: "e", Type: NodeAction, Action: "add_tag", Inputs: map[string]any{"tag": "orphan"}},
			{ID: "f", Type: "teleport"},
		},
		Edges: []Edge{
			{From: TriggerSource, To: "a"}, {From: "a", To: "b"}, {From: "b", To: "c"}, {From: "c", To: "d"},
		},
	}
	issues := k.Validate(d)
	byCode := codes(issues)
	expect := map[string]string{
		"input_required":      "a",
		"input_invalid":       "a",
		"action_unknown":      "b",
		"input_type_mismatch": "c",
		"ref_unknown_step":    "d",
		"ref_not_before":      "d",
		"ref_invalid":         "d",
		"unreachable":         "e",
		"node_type_unknown":   "f",
	}
	for code, node := range expect {
		is, ok := byCode[code]
		if !ok {
			t.Errorf("missing %s in %+v", code, issues)
			continue
		}
		if is.NodeID != node {
			t.Errorf("%s on node %q, want %q", code, is.NodeID, node)
		}
	}
	if byCode["input_required"].Field != "inputs.subject" {
		t.Errorf("input_required field = %q", byCode["input_required"].Field)
	}
	if byCode["unreachable"].Severity != SeverityWarning {
		t.Error("unreachable should be a warning")
	}
}

func TestValidateStructure(t *testing.T) {
	k := testKit(t, Config{})
	act := func(id string) Node {
		return Node{ID: id, Type: NodeAction, Action: "add_tag", Inputs: map[string]any{"tag": id}}
	}
	cycle := &Definition{Name: "Loop", Trigger: Trigger{Type: TriggerManual},
		Nodes: []Node{act("a"), act("b")},
		Edges: []Edge{{From: TriggerSource, To: "a"}, {From: "a", To: "b"}, {From: "b", To: "a"}}}
	if _, ok := codes(k.Validate(cycle))["cycle"]; !ok {
		t.Fatalf("cycle not reported: %+v", k.Validate(cycle))
	}

	fork := &Definition{Name: "Fork", Trigger: Trigger{Type: TriggerManual},
		Nodes: []Node{act("a"), act("b"), act("c")},
		Edges: []Edge{{From: TriggerSource, To: "a"}, {From: "a", To: "b"}, {From: "a", To: "c"}}}
	if is, ok := codes(k.Validate(fork))["multiple_next"]; !ok || is.NodeID != "a" {
		t.Fatalf("multiple_next not reported on a: %+v", k.Validate(fork))
	}

	// Two lanes that merge at different nodes.
	tangled := &Definition{Name: "Tangle", Trigger: Trigger{Type: TriggerManual},
		Nodes: []Node{{ID: "p", Type: NodeParallel}, act("a"), act("b"), {ID: "c", Type: NodeCondition, Condition: &Condition{Rules: []Rule{{"{{event.data.x}}", "exists", nil}}}}, act("x"), act("y")},
		Edges: []Edge{{From: TriggerSource, To: "p"}, {From: "p", To: "a"}, {From: "p", To: "b"}, {From: "a", To: "x"},
			{From: "b", To: "c"}, {From: "c", To: "x", Handle: "true"}, {From: "c", To: "y", Handle: "false"}}}
	if _, ok := codes(k.Validate(tangled))["lanes_overlap"]; !ok {
		t.Fatalf("lanes_overlap not reported: %+v", k.Validate(tangled))
	}

	// A reference to a step that only runs on one branch is a warning.
	d := branchDef()
	d.Nodes[4].Inputs["subject"] = "{{steps.tag.output.tags}}"
	is, ok := codes(k.Validate(d))["ref_conditional"]
	if !ok || is.Severity != SeverityWarning || is.NodeID != "final" {
		t.Fatalf("ref_conditional: %+v", k.Validate(d))
	}

	bad := &Definition{Name: "Cron", Trigger: Trigger{Type: TriggerCron, Cron: "61 * * * *"}}
	if _, ok := codes(k.Validate(bad))["trigger_cron_invalid"]; !ok {
		t.Fatal("bad cron accepted")
	}
}

func TestVariables(t *testing.T) {
	k := testKit(t, Config{})
	vars := Variables(branchDef(), k.Registry())
	paths := map[string]Variable{}
	for _, v := range vars["final"] {
		paths[v.Path] = v
	}
	for _, p := range []string{"event.data.email", "event.data.plan", "steps.welcome.output.message_id", "steps.tag.output.tags", "steps.is_pro.output.result"} {
		if _, ok := paths[p]; !ok {
			t.Errorf("final is missing %s", p)
		}
	}
	if !paths["steps.tag.output.tags"].Conditional || paths["steps.welcome.output.message_id"].Conditional {
		t.Error("conditional flags wrong")
	}
	if paths["steps.tag.output.tags"].Type != "string[]" {
		t.Errorf("type = %q", paths["steps.tag.output.tags"].Type)
	}
	for _, v := range vars["welcome"] {
		if strings.HasPrefix(v.Path, "steps.") {
			t.Errorf("welcome should not see %s", v.Path)
		}
	}
}
