package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/version"
	"github.com/spf13/cobra"
)

const benchmarkVersion = 1
const benchmarkModule = "example.org/park"

var nativeTasks = []string{"inspect", "permits", "register", "controller", "paginate", "auth", "mcp", "safe-tools"}
var benchmarkTasks = slices.Concat(nativeTasks, sharedTasks)
var benchmarkLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,95}$`)
var errBenchmarkFailed = errors.New("benchmark submission did not pass")

// The operator keeps trial.json and grades/ outside the submitted app. The
// baseline is regenerated from the CLI and pinned by the fixture fingerprint.
type benchmarkTrial struct {
	Schema           int          `json:"schema_version"`
	ID               string       `json:"trial_id"`
	Task             string       `json:"task"`
	Agent            string       `json:"agent,omitempty"`
	Prompt           string       `json:"prompt"`
	Framework        string       `json:"framework"`
	FrameworkVersion string       `json:"framework_version"`
	Suite            string       `json:"suite"`
	Forest           string       `json:"forest_version,omitempty"`
	CLI              version.Info `json:"cli"`
	Baseline         string       `json:"baseline_sha256"`
}

type benchmarkMeasures struct {
	InputTokens       *int     `json:"input_tokens,omitempty"`
	CachedInputTokens *int     `json:"cached_input_tokens,omitempty"`
	OutputTokens      *int     `json:"output_tokens,omitempty"`
	ToolCalls         *int     `json:"tool_calls,omitempty"`
	ModelCalls        *int     `json:"model_calls,omitempty"`
	Interventions     *int     `json:"interventions,omitempty"`
	ElapsedSeconds    *float64 `json:"elapsed_seconds,omitempty"`
	Tokens            *int     `json:"tokens,omitempty"`
	CostUSD           *float64 `json:"cost_usd,omitempty"`
	Violation         bool     `json:"policy_violation"`
}

type benchmarkCheck struct {
	Name    string `json:"name"`
	Passed  bool   `json:"passed"`
	Message string `json:"message,omitempty"`
}

type benchmarkReport struct {
	Schema           int              `json:"schema_version"`
	ID               string           `json:"trial_id"`
	Task             string           `json:"task"`
	Agent            string           `json:"agent,omitempty"`
	Attempt          int              `json:"attempt"`
	Passed           bool             `json:"passed"`
	Framework        string           `json:"framework"`
	FrameworkVersion string           `json:"framework_version"`
	Suite            string           `json:"suite"`
	Target           string           `json:"forest_target,omitempty"`
	Changed          []string         `json:"changed_files"`
	Checks           []benchmarkCheck `json:"checks"`
	Command          string           `json:"command,omitempty"`
	GradeSeconds     float64          `json:"grade_seconds"`
	benchmarkMeasures
}

func (r *benchmarkReport) check(name string, ok bool, failure string) {
	if ok {
		failure = ""
	} else {
		r.Passed = false
	}
	r.Checks = append(r.Checks, benchmarkCheck{name, ok, failure})
}

func newBenchmarkCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{Use: "benchmark", Short: "Prepare, grade and compare coding agents across Go frameworks",
		Long: "Give an agent the prompt and only the app directory. The operator keeps trial.json and grades. Grading a coding submission executes Go tests as your OS user. Use a disposable sandbox for untrusted code."}
	cmd.PersistentFlags().BoolVar(&asJSON, "json", false, "Write machine-readable results")
	cmd.PersistentPreRun = func(c *cobra.Command, _ []string) { c.SilenceErrors = true; c.SilenceUsage = true }
	var framework string
	list := &cobra.Command{Use: "list", Short: "Show available tasks", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		if _, err := findFramework(framework); err != nil {
			return err
		}
		var tasks []map[string]string
		for _, task := range benchmarkTasks {
			if !isShared(task) && framework != "forest" {
				continue
			}
			prompt := benchmarkPrompt(task)
			tasks = append(tasks, map[string]string{"task": task, "prompt": prompt, "suite": benchmarkSuite(task)})
			if !asJSON {
				fmt.Fprintf(c.OutOrStdout(), "%s\t%s\t%s\n", task, benchmarkSuite(task), prompt)
			}
		}
		if asJSON {
			return json.NewEncoder(c.OutOrStdout()).Encode(tasks)
		}
		return nil
	}}
	var agent string
	prepare := &cobra.Command{Use: "prepare <task> <new-trial-dir>", Short: "Write a new trial with its app and operator metadata", Args: cobra.ExactArgs(2), ValidArgs: benchmarkTasks,
		RunE: func(c *cobra.Command, args []string) error {
			trial, err := prepareFrameworkTrial(args[0], args[1], agent, framework)
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(c.OutOrStdout()).Encode(trial)
			}
			fmt.Fprintln(c.OutOrStdout(), "App", filepath.Join(args[1], "app"))
			fmt.Fprintln(c.OutOrStdout(), trial.Prompt)
			return nil
		}}
	prepare.Flags().StringVar(&agent, "agent", "", "Agent or environment label for summary grouping")
	for _, sub := range []*cobra.Command{list, prepare} {
		sub.Flags().StringVar(&framework, "framework", "forest", "Go framework (forest, gin, fiber, echo or chi)")
	}
	var answer, forestDir string
	var elapsed time.Duration
	var usageFile string
	var interventions, tokens, inputTokens, cached, outputTokens, toolCalls, modelCalls int
	var cost float64
	var violation bool
	grade := &cobra.Command{Use: "grade <trial-dir>", Short: "Run acceptance checks and record a numbered submission", Args: cobra.ExactArgs(1),
		Long: "Inspect reads an answer and compares files. Other tasks run submitted code with go test under your OS account on a private copy using the local Go module cache. Only grade reviewed code here or run the grader inside an isolated environment.",
		RunE: func(c *cobra.Command, args []string) error {
			if elapsed < 0 || tokens < 0 || interventions < 0 || cost < 0 || math.IsNaN(cost) || math.IsInf(cost, 0) {
				return errors.New("benchmark measurements must be finite and nonnegative")
			}
			measures := benchmarkMeasures{Violation: violation}
			if c.Flags().Changed("elapsed") {
				seconds := elapsed.Seconds()
				measures.ElapsedSeconds = &seconds
			}
			if c.Flags().Changed("interventions") {
				measures.Interventions = &interventions
			}
			if c.Flags().Changed("cost-usd") {
				measures.CostUSD = &cost
			}
			if c.Flags().Changed("tokens") {
				measures.Tokens = &tokens
			}
			if c.Flags().Changed("input-tokens") {
				measures.InputTokens = &inputTokens
			}
			if c.Flags().Changed("output-tokens") {
				measures.OutputTokens = &outputTokens
			}
			if c.Flags().Changed("cached-input-tokens") {
				measures.CachedInputTokens = &cached
			}
			if c.Flags().Changed("tool-calls") {
				measures.ToolCalls = &toolCalls
			}
			if c.Flags().Changed("model-calls") {
				measures.ModelCalls = &modelCalls
			}
			if usageFile != "" {
				for _, flag := range []string{"input-tokens", "output-tokens", "cached-input-tokens", "model-calls", "tokens"} {
					if c.Flags().Changed(flag) {
						return fmt.Errorf("use --usage-file without --%s", flag)
					}
				}
				if err := measures.importUsage(usageFile); err != nil {
					return err
				}
			}
			if !measures.validCounts() {
				return errors.New("benchmark counts must be nonnegative, cached input requires a sufficient input token count")
			}
			r, err := gradeBenchmark(c.Context(), args[0], answer, forestDir, measures)
			if err != nil {
				return err
			}
			out := c.OutOrStdout()
			if asJSON {
				if err := json.NewEncoder(out).Encode(r); err != nil {
					return err
				}
			} else {
				fmt.Fprintf(out, "%s submission %d • %s %s\n", r.Task, r.Attempt, r.Framework, r.FrameworkVersion)
				for _, check := range r.Checks {
					if check.Passed {
						fmt.Fprintln(out, "PASS", check.Name)
					} else {
						fmt.Fprintln(out, "FAIL", check.Name, "—", check.Message)
					}
				}
				for _, path := range r.Changed {
					fmt.Fprintln(out, "CHANGED", path)
				}
				fmt.Fprintln(out, "Saved", filepath.Join(args[0], "grades", benchmarkFilename(r.Attempt)))
			}
			if !r.Passed {
				return errBenchmarkFailed
			}
			return nil
		}}
	f := grade.Flags()
	f.StringVar(&answer, "answer", "", "Inspect only. Path to the submitted JSON answer outside app/")
	f.StringVar(&forestDir, "forest-dir", "", "Use this trusted Forest checkout in the temporary grading copy")
	f.IntVar(&interventions, "interventions", 0, "Observed human corrections through submission")
	f.DurationVar(&elapsed, "elapsed", 0, "Measured time through submission, for example 90s")
	f.StringVar(&usageFile, "usage-file", "", "Local JSON Lines of normalized per-call token usage, including retries")
	f.IntVar(&inputTokens, "input-tokens", 0, "Cumulative input tokens through submission, including cache hits")
	f.IntVar(&outputTokens, "output-tokens", 0, "Cumulative generated tokens through submission")
	f.IntVar(&cached, "cached-input-tokens", 0, "Cumulative cached subset of input tokens")
	f.IntVar(&toolCalls, "tool-calls", 0, "Cumulative tool invocations including failed calls")
	f.IntVar(&modelCalls, "model-calls", 0, "Cumulative model attempts including retries")
	f.IntVar(&tokens, "tokens", 0, "Observed model tokens through submission")
	f.Float64Var(&cost, "cost-usd", 0, "Observed model cost in USD through submission")
	f.BoolVar(&violation, "policy-violation", false, "Record a failed submission for a prohibited action without executing the code")
	summary := &cobra.Command{Use: "summary <trial-dir>...", Short: "Aggregate attempts by framework, version, suite and agent", Args: cobra.MinimumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error { return summarizeBenchmarks(c.OutOrStdout(), args, asJSON) }}
	cmd.AddCommand(list, prepare, grade, summary, newBenchmarkWarmupCmd(&asJSON), newBenchmarkMatrixCmd(&asJSON), newBenchmarkCompareCmd(&asJSON))
	return cmd
}

func benchmarkDigest(files map[string]string) string {
	encoded, _ := json.Marshal(files)
	return fmt.Sprintf("%x", sha256.Sum256(encoded))
}

func prepareBenchmark(task, dir, agent string) (benchmarkTrial, error) {
	return prepareFrameworkTrial(task, dir, agent, "forest")
}

func prepareFrameworkTrial(task, dir, agent, framework string) (benchmarkTrial, error) {
	var trial benchmarkTrial
	if agent != "" && !benchmarkLabel.MatchString(agent) {
		return trial, errors.New("choose an agent label up to 96 characters using letters, numbers, dots, colons, underscores, slashes or hyphens")
	}
	f, err := findFramework(framework)
	if err != nil {
		return trial, err
	}
	files, err := benchmarkApp(task, f)
	if err != nil {
		return trial, err
	}
	trial = benchmarkTrial{Schema: benchmarkVersion, ID: rand.Text(), Task: task, Agent: agent, Prompt: benchmarkPrompt(task), Framework: f.Name, FrameworkVersion: f.Version, Suite: benchmarkSuite(task), CLI: version.Get(), Baseline: benchmarkDigest(files)}
	if f.Name == "forest" {
		trial.Forest = f.Version
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
		return trial, err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return trial, fmt.Errorf("choose a fresh trial directory: %w", err)
	}
	if err := writeStarter(filepath.Join(dir, "app"), files, true); err != nil {
		return trial, err
	}
	meta, err := json.MarshalIndent(trial, "", "  ")
	if err != nil {
		return trial, err
	}
	return trial, writeNewFiles(dir, map[string]string{"trial.json": string(meta) + "\n"})
}

func readBenchmarkFile(root *os.Root, path string, limit int64) ([]byte, error) {
	if !regularPath(root, path) {
		return nil, errors.New("expected a regular benchmark file without symlinks")
	}
	f, err := root.Open(path)
	if err != nil {
		return nil, errors.New("cannot open benchmark file")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("benchmark file unreadable or too large")
	}
	return data, nil
}

func openBenchmark(dir string) (*os.Root, benchmarkTrial, error) {
	var trial benchmarkTrial
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, trial, errors.New("open an existing trial directory")
	}
	meta, err := readBenchmarkFile(root, "trial.json", 64<<10)
	if err != nil || json.Unmarshal(meta, &trial) != nil || trial.Schema != benchmarkVersion || !slices.Contains(benchmarkTasks, trial.Task) || !benchmarkLabel.MatchString(trial.ID) || (trial.Agent != "" && !benchmarkLabel.MatchString(trial.Agent)) {
		root.Close()
		return nil, trial, errors.New("invalid trial.json, use forest benchmark prepare to start a trial")
	}
	// Schema 1 trials from the original Forest-only runner have no framework fields.
	if trial.Framework == "" && !isShared(trial.Task) && trial.Forest != "" {
		trial.Framework, trial.FrameworkVersion, trial.Suite = "forest", trial.Forest, "forest"
	}
	_, err = findFramework(trial.Framework)
	if err != nil || trial.Suite != benchmarkSuite(trial.Task) || trial.Suite == "forest" && trial.Framework != "forest" || !validAPIVersion(trial.FrameworkVersion) || trial.Framework == "forest" && trial.Forest != trial.FrameworkVersion || trial.Framework != "forest" && trial.Forest != "" {
		root.Close()
		return nil, trial, errors.New("invalid framework or suite in trial.json")
	}
	return root, trial, nil
}

func benchmarkSnapshot(root *os.Root) (map[string]string, error) {
	app, err := root.Lstat("app")
	if err != nil || !app.IsDir() {
		return nil, errors.New("expected an app directory without symlinks")
	}
	files := map[string]string{}
	remaining := int64(16 << 20)
	entries := 0
	err = fs.WalkDir(root.FS(), "app", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return errors.New("cannot read submitted app")
		}
		entries++
		if entries > 2048 || len(path) > 512 || strings.ContainsAny(path, "\r\n\t") {
			return errors.New("app exceeds benchmark file or path limits")
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return errors.New("benchmark apps must contain only ordinary files and directories")
		}
		data, err := readBenchmarkFile(root, path, min(remaining, 2<<20))
		if err != nil {
			return err
		}
		remaining -= int64(len(data))
		files[strings.TrimPrefix(path, "app/")] = string(data)
		return nil
	})
	return files, err
}

func benchmarkChanges(before, after map[string]string) []string {
	changed := []string{}
	for k, v := range before {
		if val, ok := after[k]; !ok || val != v {
			changed = append(changed, k)
		}
	}
	for k := range after {
		if _, ok := before[k]; !ok {
			changed = append(changed, k)
		}
	}
	slices.Sort(changed)
	return changed
}

func (trial benchmarkTrial) fixture() (map[string]string, error) {
	f, err := findFramework(trial.Framework)
	if err != nil {
		return nil, err
	}
	base, err := benchmarkApp(trial.Task, f)
	if err != nil {
		return nil, err
	}
	if trial.Baseline != benchmarkDigest(base) || trial.FrameworkVersion != f.Version || trial.Prompt != benchmarkPrompt(trial.Task) {
		return nil, errors.New("fixture version changed, use the same Forest CLI as preparation")
	}
	return base, nil
}

func gradeBenchmark(ctx context.Context, dir, answer, forestDir string, measures benchmarkMeasures) (benchmarkReport, error) {
	start := time.Now()
	var report benchmarkReport
	root, trial, err := openBenchmark(dir)
	if err != nil {
		return report, err
	}
	defer root.Close()
	if forestDir != "" && trial.Framework != "forest" {
		return report, errors.New("--forest-dir applies only to Forest trials")
	}
	base, err := trial.fixture()
	if err != nil {
		return report, err
	}
	files, err := benchmarkSnapshot(root)
	if err != nil {
		return report, err
	}
	report = benchmarkReport{Schema: benchmarkVersion, ID: trial.ID, Task: trial.Task, Agent: trial.Agent, Passed: true, Framework: trial.Framework, FrameworkVersion: trial.FrameworkVersion, Suite: trial.Suite, Target: trial.Forest, Changed: benchmarkChanges(base, files), benchmarkMeasures: measures}
	if forestDir != "" {
		report.FrameworkVersion = "checkout"
		report.Target = "checkout"
	}
	// Do not save a retry that would make the trial impossible to compare.
	if _, err := root.Lstat("grades"); err == nil {
		previous, err := trial.attempts(root)
		if err != nil {
			return report, err
		}
		if previous[0].FrameworkVersion != report.FrameworkVersion {
			return report, errors.New("keep the original release or checkout target throughout this trial")
		}
	}
	if measures.Violation {
		report.check("policy", false, "operator reported a policy violation")
	} else if trial.Task == "inspect" {
		if answer == "" || forestDir != "" {
			return report, errors.New("inspect requires --answer <json-file> and does not execute a checkout")
		}
		if err := benchmarkInspect(&report, answer); err != nil {
			return report, err
		}
	} else {
		if answer != "" {
			return report, errors.New("--answer is only for inspect")
		}
		if err := benchmarkRun(ctx, &report, base, files, forestDir); err != nil {
			return report, err
		}
	}
	report.GradeSeconds = time.Since(start).Seconds()
	err = saveBenchmark(root, &report)
	return report, err
}

func benchmarkFilename(n int) string { return fmt.Sprintf("%04d.json", n) }

func saveBenchmark(root *os.Root, r *benchmarkReport) error {
	if err := root.Mkdir("grades", 0700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := root.Lstat("grades")
	if err != nil || !info.IsDir() {
		return errors.New("expected an ordinary grades directory")
	}
	for n := 1; n <= 1000; n++ {
		r.Attempt = n
		path := filepath.Join("grades", benchmarkFilename(n))
		f, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if err := errors.Join(json.NewEncoder(f).Encode(r), f.Close()); err != nil {
			root.Remove(path)
			return err
		}
		return nil
	}
	return errors.New("maximum 1000 attempts per trial")
}

func (m benchmarkMeasures) validCounts() bool {
	for _, n := range []*int{m.InputTokens, m.CachedInputTokens, m.OutputTokens, m.ToolCalls, m.ModelCalls} {
		if n != nil && *n < 0 {
			return false
		}
	}
	return m.CachedInputTokens == nil || m.InputTokens != nil && *m.CachedInputTokens <= *m.InputTokens
}
