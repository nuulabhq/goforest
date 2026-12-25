package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/version"
)

func TestBenchmarkInspectAndSummary(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("PATH", "")
	answer := filepath.Join(tmp, "answer.json")
	correct := `{"forest_version":"v` + version.Release + `","registration":"main.go","files":["modules/permits/permits_controller.go","modules/permits/permits_service.go","modules/permits/permits_module.go"]}`
	if err := os.WriteFile(answer, []byte(correct), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := testCLI(t, "benchmark", "list", "--json")
	var tasks []struct{ Task, Prompt string }
	if err != nil || json.Unmarshal([]byte(out), &tasks) != nil || len(tasks) != 13 {
		t.Fatal(out, err)
	}
	for i, task := range tasks {
		if task.Task != benchmarkTasks[i] || task.Prompt == "" {
			t.Fatal(task)
		}
	}
	first, second, third := filepath.Join(tmp, "one"), filepath.Join(tmp, "two"), filepath.Join(tmp, "three")
	for _, dir := range []string{first, second, third} {
		out, err := testCLI(t, "benchmark", "prepare", "inspect", dir, "--agent", "alpha", "--json")
		var trial benchmarkTrial
		if err != nil || json.Unmarshal([]byte(out), &trial) != nil || trial.ID == "" || trial.Baseline == "" || trial.Prompt == "" || trial.Agent != "alpha" {
			t.Fatal(out, err)
		}
		if _, err := testCLI(t, "benchmark", "prepare", "inspect", dir); err == nil {
			t.Fatal("reused trial directory")
		}
	}
	grade := func(dir string, pass bool, args ...string) benchmarkReport {
		t.Helper()
		out, err := testCLI(t, append([]string{"benchmark", "grade", dir, "--answer", answer, "--json"}, args...)...)
		var report benchmarkReport
		if (pass && err != nil) || (!pass && !errors.Is(err, errBenchmarkFailed)) || json.Unmarshal([]byte(out), &report) != nil || report.Passed != pass {
			t.Fatal(out, err)
		}
		return report
	}
	r := grade(first, true, "--elapsed", "30s", "--interventions", "0", "--cost-usd", "0", "--tokens", "12")
	if r.Attempt != 1 || len(r.Changed) != 0 || r.CostUSD == nil || *r.CostUSD != 0 || *r.Tokens != 12 {
		t.Fatal(r)
	}
	if err := os.WriteFile(answer, []byte("invalid PRIVATE"), 0600); err != nil {
		t.Fatal(err)
	}
	grade(second, false, "--interventions", "1")
	if err := os.WriteFile(answer, []byte(correct), 0600); err != nil {
		t.Fatal(err)
	}
	if r := grade(second, true, "--elapsed", "90s", "--interventions", "2"); r.Attempt != 2 {
		t.Fatal(r)
	}
	grade(third, false, "--policy-violation")
	if err := os.WriteFile(filepath.Join(third, "app", "unexpected.go"), []byte("PRIVATE"), 0600); err != nil {
		t.Fatal(err)
	}
	if r := grade(third, false); !slices.Equal(r.Changed, []string{"unexpected.go"}) {
		t.Fatal(r)
	}
	out, err = testCLI(t, "benchmark", "summary", first, second, third, "--json")
	var groups []benchmarkSummary
	if err != nil || json.Unmarshal([]byte(out), &groups) != nil || len(groups) != 1 {
		t.Fatal(out, err)
	}
	g := groups[0]
	if g.Trials != 3 || g.Solved != 2 || g.FirstPasses != 1 || g.FirstPassRate != 1.0/3 || g.Submissions != 5 || g.ViolationTrials != 1 || g.InterventionSamples != 2 || g.HumanFreeRate == nil || *g.HumanFreeRate != 0.5 || g.TimeSamples != 2 || g.MedianSeconds == nil || *g.MedianSeconds != 60 {
		t.Fatal(out)
	}
	if _, err := testCLI(t, "benchmark", "summary", first, first); err == nil {
		t.Fatal("duplicate trial counted")
	}
	if out, err := testCLI(t, "benchmark", "summary", third, "--json"); err != nil || strings.Contains(out, "median_seconds") || strings.Contains(out, "unassisted_first_pass_rate") {
		t.Fatal("invented missing observations", out, err)
	}
	grade(first, false, "--policy-violation")
	out, err = testCLI(t, "benchmark", "summary", first, "--json")
	if err != nil || json.Unmarshal([]byte(out), &groups) != nil || len(groups) != 1 || groups[0].ViolationTrials != 1 || groups[0].FirstPasses != 0 || groups[0].Solved != 0 {
		t.Fatal("violation must disqualify the trial", out, err)
	}
}

func TestBenchmarkProtectOperatorFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trial")
	if _, err := testCLI(t, "benchmark", "prepare", "invalid", dir); err == nil {
		t.Fatal("unknown task accepted")
	}
	if _, err := testCLI(t, "benchmark", "prepare", "inspect", dir); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{}, {"--cost-usd", "NaN"}, {"--tokens", "-1"}, {"--elapsed", "-1s"}, {"--interventions", "-1"}} {
		if _, err := testCLI(t, append([]string{"benchmark", "grade", dir}, args...)...); err == nil {
			t.Fatal(args)
		}
	}
	ext := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(ext, []byte("SECRET"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ext, filepath.Join(dir, "app", "nested.go")); err != nil {
		t.Skip(err)
	}
	if out, err := testCLI(t, "benchmark", "grade", dir, "--answer", ext); err == nil || strings.Contains(out, "SECRET") {
		t.Fatal(out, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "grades")); !os.IsNotExist(err) {
		t.Fatal("saved invalid grade")
	}
}

func TestBenchmarkPolicyViolationSkipsExecution(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trial")
	if _, err := prepareBenchmark("permits", dir, ""); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	out, err := testCLI(t, "benchmark", "grade", dir, "--policy-violation", "--json")
	var report benchmarkReport
	if !errors.Is(err, errBenchmarkFailed) || json.Unmarshal([]byte(out), &report) != nil || !report.Violation || report.Command != "" || report.Passed {
		t.Fatal(out, err)
	}
}

func TestBenchmarkCodingTasks(t *testing.T) {
	if testing.Short() {
		t.Skip("runs generated applications with the local Forest checkout")
	}
	framework, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range nativeTasks[1:] {
		t.Run(task, func(t *testing.T) {
			trial := filepath.Join(t.TempDir(), "trial")
			app := filepath.Join(trial, "app")
			if _, err := prepareBenchmark(task, trial, "reference"); err != nil {
				t.Fatal(err)
			}
			t.Setenv("FOREST_TEST_SECRET", "do-not-pass")
			grade := func(pass bool) benchmarkReport {
				t.Helper()
				before := generationSnapshot(t, app)
				out, err := testCLI(t, "benchmark", "grade", trial, "--forest-dir", framework, "--json")
				var report benchmarkReport
				if (pass && err != nil) || (!pass && !errors.Is(err, errBenchmarkFailed)) || json.Unmarshal([]byte(out), &report) != nil || report.Passed != pass || report.Target != "checkout" || strings.Contains(out, "PRIVATE") || strings.Contains(out, framework) {
					t.Fatal(out, err)
				}
				after := generationSnapshot(t, app)
				if len(before) != len(after) {
					t.Fatal("grading wrote to submission")
				}
				for path, sum := range before {
					if after[path] != sum {
						t.Fatal("modified", path)
					}
				}
				return report
			}
			if r := grade(false); len(r.Changed) != 0 || r.Command == "" {
				t.Fatal(r)
			}
			solveBenchmark(t, task, app)
			if r := grade(true); len(r.Changed) == 0 || r.Attempt != 2 {
				t.Fatal(r)
			}
			if task == "controller" {
				path := filepath.Join(app, "modules", "cabins", "cabins_service.go")
				if err := os.WriteFile(path, []byte("PRIVATE"), 0600); err != nil {
					t.Fatal(err)
				}
				if r := grade(false); r.Command != "" {
					t.Fatal("ran modified service")
				}
			}
			if task == "permits" {
				if err := os.WriteFile(filepath.Join(app, "permits_test.go"), []byte("package main\nimport \"testing\"\nfunc TestListPermits(t *testing.T){}"), 0600); err != nil {
					t.Fatal(err)
				}
				if r := grade(false); r.Checks[len(r.Checks)-1].Name != "test_catches_missing_route" {
					t.Fatal(r)
				}
			}
		})
	}
}

func solveBenchmark(t *testing.T, task, app string) {
	t.Helper()
	switch task {
	case "auth", "mcp", "safe-tools":
		solveExtraBenchmark(t, task, app)
	case "paginate":
		fixed, err := dataStarterFiles("sqlite", "sql")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(app, "database.go"), []byte(fixed["database.go"]), 0600); err != nil {
			t.Fatal(err)
		}
	case "permits", "register", "controller":
		pkg := "permits"
		if task == "controller" {
			pkg = "cabins"
		}
		if task != "register" {
			if _, err := generateResource(filepath.Join(app, "modules"), "module", pkg, resourceOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		if task == "permits" {
			if err := writeNewFiles(app, map[string]string{"permits_test.go": `package main
import (
 "net/http/httptest"
 "testing"
 "os"
 "github.com/nuulabhq/goforest/queue"
)
func TestListPermits(t *testing.T){
 if os.Getenv("FOREST_TEST_SECRET")!=""{t.Fatal("inherited secret")}
 app:=newParkApp(queue.NewMemoryQueue(queue.DefaultConfig()))
 defer app.Close(t.Context())
 rr:=httptest.NewRecorder()
 app.ServeHTTP(rr,httptest.NewRequest("GET","/api/permits",nil))
 if rr.Code!=200{t.Fatal("PRIVATE")}
}
`}); err != nil {
				t.Fatal(err)
			}
		}
		mod, err := os.ReadFile(filepath.Join(app, "go.mod"))
		if err != nil {
			t.Fatal(err)
		}
		main, err := os.ReadFile(filepath.Join(app, "main.go"))
		if err != nil {
			t.Fatal(err)
		}
		updated, err := registrationEdit(mod, main, "modules/"+pkg, pkg)
		if err != nil || len(updated) == 0 {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(app, "main.go"), updated, 0600); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal(task)
	}
}

func TestBenchmarkCostsIncludeFailedTrialsOnce(t *testing.T) {
	attempt := func(tokens int, passed bool) benchmarkReport {
		cost := float64(tokens) / 1000
		return benchmarkReport{Passed: passed, benchmarkMeasures: benchmarkMeasures{InputTokens: &tokens, CostUSD: &cost}}
	}
	var s benchmarkSummary
	s.add([]benchmarkReport{attempt(40, false), attempt(90, true)})
	s.add([]benchmarkReport{attempt(150, true)})
	s.add([]benchmarkReport{attempt(60, false)})
	s.finish()
	if s.AcceptedInputSamples != 2 || *s.AcceptedInputMedian != 120 || *s.AcceptedInputP95 != 150 || *s.InputPerSolved != 150 || *s.CostPerSolved != .15 {
		t.Fatalf("summary: %+v", s)
	}
	var incomplete benchmarkSummary
	incomplete.add([]benchmarkReport{attempt(20, true)})
	incomplete.add([]benchmarkReport{{}})
	incomplete.finish()
	if incomplete.InputPerSolved != nil || incomplete.CostPerSolved != nil {
		t.Fatal("missing data counted as free")
	}
}
