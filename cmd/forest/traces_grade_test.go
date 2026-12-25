package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/eval"
	"github.com/nuulabhq/goforest/trace"
)

func gradeFixture(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runGrade(t *testing.T, path, policy string, extra ...string) (string, error) {
	t.Helper()
	cmd := newRootCmd()
	cmd.SetArgs(append([]string{"traces", "grade", "--trace", path, "--policy", gradeFixture(t, policy)}, extra...))
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	err := cmd.Execute()
	if strings.Contains(stdout.String()+stderr.String(), "SECRET") || (err != nil && strings.Contains(err.Error(), "SECRET")) {
		t.Fatal("raw input exposed in CLI output")
	}
	return stdout.String(), err
}

func TestTracesGradeFileRecorder(t *testing.T) {
	for _, skip := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "trace.jsonl")
		fr, err := trace.NewFileRecorder(trace.FileRecorderOptions{Path: path, SkipRunning: skip})
		if err != nil {
			t.Fatal(err)
		}
		base := trace.WithRecorder(context.Background(), fr)
		ctx, root := trace.Start(base, trace.KindAgent, "SECRET", trace.WithTraceID("chosen"), trace.WithInput("SECRET"))
		_, model := trace.Start(ctx, trace.KindLLM, "SECRET", trace.WithAttrs(map[string]any{
			trace.AttrTokensIn: 4, trace.AttrTokensOut: 2, trace.AttrCostUSD: 0.02,
		}))
		model.End(nil)
		_, tool := trace.Start(ctx, trace.KindTool, "SECRET", trace.WithAttrs(map[string]any{trace.AttrTool: "lookup"}))
		tool.SetOutput("SECRET")
		tool.End(nil)
		root.End(nil)
		_, other := trace.Start(base, trace.KindAgent, "SECRET")
		other.End(errors.New("SECRET"))
		if err := fr.Close(); err != nil {
			t.Fatal(err)
		}
		if out, err := runGrade(t, path, "{}"); err == nil || out != "" || !strings.Contains(err.Error(), "--trace-id") {
			t.Fatalf("ambiguous trace selection: %q %v", out, err)
		}
		if out, err := runGrade(t, path, "{}", "--trace-id", "missing"); err == nil || out != "" {
			t.Fatalf("missing trace selection: %q %v", out, err)
		}

		policy := `{"required_tools":["lookup"],"forbidden_tools":["delete"],"fail_on_tool_error":true,"max_model_calls":1,"max_tokens":6,"max_cost_usd":0.02}`
		out, err := runGrade(t, path, policy, "--trace-id", "chosen")
		var r eval.TrajectoryReport
		if err != nil || json.Unmarshal([]byte(out), &r) != nil || !r.Passed || r.TraceID != "chosen" ||
			r.Score != 1 || r.ModelCalls != 1 || r.Tokens != 6 || r.CostUSD != 0.02 || len(r.Tools) != 1 || r.Tools[0] != "lookup" {
			t.Fatalf("unexpected report (skip running %v): %s %v", skip, out, err)
		}
	}
}

func TestGradeMetadataOnlyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.jsonl")
	file, err := trace.NewFileRecorder(trace.FileRecorderOptions{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	base := trace.WithRecorder(t.Context(), trace.MetadataOnly(file))
	ctx, root := trace.Start(base, trace.KindAgent, "SECRET", trace.WithInput("SECRET"))
	_, tool := trace.Start(ctx, trace.KindTool, "SECRET", trace.WithInput("SECRET"),
		trace.WithAttrs(map[string]any{trace.AttrTool: "lookup", "payload": "SECRET"}))
	tool.SetOutput("SECRET")
	tool.End(nil)
	root.End(nil)
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Count(data, []byte{'\n'}) != 4 || bytes.Contains(data, []byte("SECRET")) {
		t.Fatal("expected metadata-only start and end records", err)
	}
	out, err := runGrade(t, path, `{"required_tools":["lookup"]}`)
	if err != nil || !strings.Contains(out, `"passed":true`) {
		t.Fatal("unable to grade metadata-only records", err)
	}
}

func TestTracesGradeDemoBudgetFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "demo.json")
	cmd := newRootCmd()
	cmd.SetArgs([]string{"traces", "demo", "--save", path})
	cmd.SetOut(&bytes.Buffer{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	out, err := runGrade(t, path, `{"max_tokens":1}`)
	var r eval.TrajectoryReport
	if !errors.Is(err, eval.ErrTrajectoryFailed) || json.Unmarshal([]byte(out), &r) != nil ||
		r.Passed || r.Score != 0.5 || r.Tokens != 21 || len(r.Failures) != 1 {
		t.Fatalf("missing failure report: %s %v", out, err)
	}
	if out, err := runGrade(t, path, `{"max_tokens":21}`); err != nil || !strings.Contains(out, `"passed":true`) {
		t.Fatalf("unexpected failure at exact token cap: %s %v", out, err)
	}
}

func TestTracesGradeRejectsMalformedInput(t *testing.T) {
	const root = `{"trace_id":"a","span_id":"r","kind":"agent","start":"2026-01-01T00:00:00Z","end":"2026-01-01T00:00:01Z","status":"ok","input":"SECRET"}`
	const started = `{"trace_id":"a","span_id":"c","parent_id":"r","kind":"tool","start":"2026-01-01T00:00:00Z","status":"running"}`
	for _, data := range []string{
		"", "null", "[]", "[" + root, "[" + root + "]SECRET", "[" + root + "]{}",
		root + "\n" + started, root + "\n" + root, root + "\n" + started + "\n" + started,
		root + "\n" + `{"trace_id":"SECRET"`, root + "\n" + `{"start":"SECRET"}`,
		root + "\n" + strings.Replace(root, `"span_id":"r"`, `"span_id":"c","parent_id":"missing"`, 1),
	} {
		if out, err := runGrade(t, gradeFixture(t, data), "{}"); err == nil || out != "" {
			t.Fatalf("invalid span data produced report: %s %v", out, err)
		}
	}
	file := gradeFixture(t, root)
	for _, policy := range []string{
		"", "null", "[]", "{}{}", `{"SECRET":123}`, `{"Max_Tokens":1}`,
		`{"max_tokens":10,"max_tokens":0}`, `{"max_tokens":null}`, `{"max_tokens":-1}`,
		`{"required_tools":"SECRET"}`, `{"required_tools":["SECRET bad name"]}`, strings.Repeat(" ", 64<<10) + "{}",
	} {
		if out, err := runGrade(t, file, policy); err == nil || out != "" {
			t.Fatalf("invalid policy produced report: %s %v", out, err)
		}
	}
	if err := os.Truncate(file, (64<<20)+1); err != nil {
		t.Fatal(err)
	}
	if out, err := runGrade(t, file, "{}"); err == nil || out != "" || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized trace: %q %v", out, err)
	}
}
