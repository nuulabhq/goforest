package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBenchmarkMatrixComparison(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pilot")
	t.Setenv("PATH", "")
	out, err := testCLI(t, "benchmark", "matrix", dir, "--frameworks", "forest,gin", "--tasks", "workflow,endpoint", "--agent", "live", "--repeat", "2", "--json")
	var m benchmarkMatrix
	if err != nil || json.Unmarshal([]byte(out), &m) != nil || len(m.Trials) != 8 {
		t.Fatal(out, err)
	}
	if m.Trials[0].Directory != "forest-workflow-001" || m.Trials[2].Directory != "gin-endpoint-001" || m.Trials[4].Directory != "gin-workflow-002" {
		t.Fatal("expected rotating order", m)
	}
	if _, err := testCLI(t, "benchmark", "matrix", dir); err == nil {
		t.Fatal("reused an existing matrix directory")
	}
	if _, err := testCLI(t, "benchmark", "compare", dir); err == nil {
		t.Fatal("counted ungraded apps")
	}
	dirs, err := matrixDirectories(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range dirs {
		out, err := testCLI(t, "benchmark", "grade", path, "--json", "--policy-violation", "--interventions", "0", "--tokens", "11", "--cost-usd", "0.05")
		var r benchmarkReport
		if !errors.Is(err, errBenchmarkFailed) || json.Unmarshal([]byte(out), &r) != nil || !r.Violation || r.Command != "" || r.Suite != "shared" || r.FrameworkVersion == "" {
			t.Fatal(out, err)
		}
		if r.Framework == "gin" && (r.Target != "" || strings.Contains(out, "forest_target")) {
			t.Fatal("incorrect target", out)
		}
	}
	out, err = testCLI(t, "benchmark", "compare", dir, "--json")
	var report benchmarkComparison
	if err != nil || json.Unmarshal([]byte(out), &report) != nil || len(report.Summary) != 2 || len(report.ByTask) != 4 {
		t.Fatal(out, err)
	}
	for _, r := range report.Summary {
		if r.Trials != 4 || r.FirstPasses != 0 || r.ViolationTrials != 4 || r.FirstCost == nil || *r.FirstCost != 0.20 || r.FirstTokens == nil || *r.FirstTokens != 44 {
			t.Fatal(r)
		}
	}
	for _, r := range report.ByTask {
		if r.Trials != 2 || r.Task == "" {
			t.Fatal(r)
		}
	}
	if _, err := compareBenchmarks(dirs[:7]); err == nil {
		t.Fatal("unequal counts")
	}
	if _, err := compareBenchmarks(append(dirs, dirs[0])); err == nil {
		t.Fatal("duplicate trial")
	}
	if _, err := compareBenchmarks(dirs[:3]); err == nil {
		t.Fatal("mismatched tasks")
	}
	if _, err := testCLI(t, "benchmark", "grade", dirs[1], "--forest-dir", dir, "--policy-violation"); err == nil {
		t.Fatal("non-Forest checkout")
	}
	if err := os.Rename(dirs[0], dirs[0]+"-moved"); err != nil {
		t.Fatal(err)
	}
	if _, err := testCLI(t, "benchmark", "compare", dir); err == nil {
		t.Fatal("silently dropped missing trial")
	}
	dirs[0] += "-moved"
	meta := filepath.Join(dirs[0], "trial.json")
	raw, err := os.ReadFile(meta)
	if err != nil {
		t.Fatal(err)
	}
	var stale benchmarkTrial
	if err := json.Unmarshal(raw, &stale); err != nil {
		t.Fatal(err)
	}
	stale.Prompt += " Different requirements."
	raw, err = json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(meta, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := compareBenchmarks(dirs); err == nil || !strings.Contains(err.Error(), "fixture version") {
		t.Fatal("accepted a different prompt", err)
	}
	if _, err := readBenchmarkAttempts(dirs[0]); err != nil {
		t.Fatal("historical report should still be readable", err)
	}
}

func TestBenchmarkMatrixInvalidConfigurations(t *testing.T) {
	for _, flags := range [][]string{
		{"--frameworks", "gin,gin"}, {"--frameworks", "gin,unknown"}, {"--frameworks", "forest"},
		{"--tasks", "../bad"}, {"--tasks", "auth"}, {"--tasks", "workflow,workflow"}, {"--repeat", "0"}, {"--repeat", "51"},
	} {
		dir := filepath.Join(t.TempDir(), "bench")
		if _, err := testCLI(t, append([]string{"benchmark", "matrix", dir}, flags...)...); err == nil {
			t.Fatal(flags)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("invalid configuration wrote a directory")
		}
	}
}

func TestBenchmarkMatrixProtectsStarter(t *testing.T) {
	t.Setenv("PATH", "")
	for _, path := range []string{"go.mod", "main.go", "request_test.go", "visits.go"} {
		trial := filepath.Join(t.TempDir(), "endpoint")
		_, err := prepareFrameworkTrial("endpoint", trial, "", "fiber")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(trial, "app", path), []byte("private-value"), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := testCLI(t, "benchmark", "grade", trial, "--json")
		var r benchmarkReport
		if !errors.Is(err, errBenchmarkFailed) || json.Unmarshal([]byte(out), &r) != nil || r.Passed || r.Command != "" || strings.Contains(out, "private-value") {
			t.Fatal(err, out)
		}
	}
}

func TestBenchmarkMatrixLegacyGrades(t *testing.T) {
	dir := t.TempDir()
	if err := writeNewFiles(dir, map[string]string{
		"trial.json":       `{"schema_version":1,"trial_id":"old","task":"inspect","forest_version":"v0.5.0"}`,
		"grades/0001.json": `{"schema_version":1,"trial_id":"old","task":"inspect","forest_target":"v0.5.0","attempt":1,"passed":true,"checks":[{"name":"unchanged_app","passed":true}]}`,
	}); err != nil {
		t.Fatal(err)
	}
	out, err := testCLI(t, "benchmark", "summary", dir, "--json")
	var rows []benchmarkSummary
	if err != nil || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 1 || rows[0].Framework != "forest" || rows[0].FrameworkVersion != "v0.5.0" || rows[0].FirstPasses != 1 {
		t.Fatal(err, out)
	}
}

func TestBenchmarkSharedWarmup(t *testing.T) {
	if os.Getenv("FOREST_BENCHMARK_MATRIX") != "1" {
		t.Skip("requires cached release modules")
	}
	out, err := testCLI(t, "benchmark", "warmup", "--json")
	var rows []benchmarkFramework
	if err != nil || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 5 {
		t.Fatal(out, err)
	}
}
