package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// Store the planned roster outside the apps. A missing or ungraded trial
// must surface to the operator instead of quietly improving a score.
type benchmarkMatrix struct {
	Schema     int           `json:"schema_version"`
	Frameworks []string      `json:"frameworks"`
	Tasks      []string      `json:"tasks"`
	Repeat     int           `json:"repeat"`
	Agent      string        `json:"agent,omitempty"`
	Trials     []matrixTrial `json:"trials"`
}

type matrixTrial struct {
	Directory string `json:"directory"`
	ID        string `json:"trial_id"`
}

type benchmarkComparison struct {
	Summary []*benchmarkSummary `json:"summary"`
	ByTask  []*benchmarkSummary `json:"by_task"`
}

func frameworkNames() []string {
	names := make([]string, 0, len(benchmarkFrameworks))
	for _, f := range benchmarkFrameworks {
		names = append(names, f.Name)
	}
	return names
}

func newBenchmarkMatrixCmd(asJSON *bool) *cobra.Command {
	var plan benchmarkMatrix
	cmd := &cobra.Command{
		Use: "matrix <new-dir>", Short: "Prepare balanced trials for shared tasks across frameworks",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			m, err := prepareMatrix(c.Context(), args[0], plan)
			if err != nil {
				return err
			}
			if *asJSON {
				return json.NewEncoder(c.OutOrStdout()).Encode(m)
			}
			fmt.Fprintf(c.OutOrStdout(), "Prepared %d independent trials in %s\n", len(m.Trials), args[0])
			for _, trial := range m.Trials {
				fmt.Fprintln(c.OutOrStdout(), filepath.Join(args[0], trial.Directory, "app"))
			}
			return nil
		},
	}
	flags := cmd.Flags()
	flags.StringSliceVar(&plan.Frameworks, "frameworks", frameworkNames(), "Comma-separated list of at least two frameworks")
	flags.StringSliceVar(&plan.Tasks, "tasks", sharedTasks, "Comma-separated shared tasks")
	flags.IntVar(&plan.Repeat, "repeat", 1, "Independent runs per task and framework (1–50)")
	flags.StringVar(&plan.Agent, "agent", "", "Same agent label for every framework")
	return cmd
}

func (p benchmarkMatrix) validate() error {
	if len(p.Frameworks) < 2 || len(p.Frameworks) > len(benchmarkFrameworks) || len(p.Tasks) < 1 || len(p.Tasks) > len(sharedTasks) || p.Repeat < 1 || p.Repeat > 50 {
		return errors.New("choose at least two distinct frameworks, one or more shared tasks and 1 to 50 repetitions")
	}
	if p.Agent != "" && !benchmarkLabel.MatchString(p.Agent) {
		return errors.New("invalid benchmark agent label")
	}
	for i, name := range p.Frameworks {
		if _, err := findFramework(name); err != nil {
			return err
		}
		if slices.Contains(p.Frameworks[:i], name) {
			return errors.New("duplicate framework")
		}
	}
	for i, name := range p.Tasks {
		if !isShared(name) || slices.Contains(p.Tasks[:i], name) {
			return fmt.Errorf("choose distinct shared tasks from %s", strings.Join(sharedTasks, ", "))
		}
	}
	return nil
}

type matrixCell struct{ framework, task, dir string }

// Rotate which framework goes first to spread order effects across repeats.
func (p benchmarkMatrix) cells() []matrixCell {
	var cells []matrixCell
	for n := range p.Repeat {
		for j, task := range p.Tasks {
			for i := range p.Frameworks {
				name := p.Frameworks[(i+j+n)%len(p.Frameworks)]
				cells = append(cells, matrixCell{name, task, fmt.Sprintf("%s-%s-%03d", name, task, n+1)})
			}
		}
	}
	return cells
}

func prepareMatrix(ctx context.Context, dir string, plan benchmarkMatrix) (benchmarkMatrix, error) {
	plan.Schema = benchmarkVersion
	if err := plan.validate(); err != nil {
		return plan, err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
		return plan, err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return plan, fmt.Errorf("choose a fresh matrix directory: %w", err)
	}
	for _, cell := range plan.cells() {
		if err := ctx.Err(); err != nil {
			return plan, err
		}
		trial, err := prepareFrameworkTrial(cell.task, filepath.Join(dir, cell.dir), plan.Agent, cell.framework)
		if err != nil {
			return plan, err
		}
		plan.Trials = append(plan.Trials, matrixTrial{cell.dir, trial.ID})
	}
	meta, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return plan, err
	}
	return plan, writeNewFiles(dir, map[string]string{"matrix.json": string(meta) + "\n"})
}

func matrixDirectories(dir string) ([]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	raw, err := readBenchmarkFile(root, "matrix.json", 1<<20)
	var plan benchmarkMatrix
	if err != nil || json.Unmarshal(raw, &plan) != nil || plan.Schema != benchmarkVersion || plan.validate() != nil {
		return nil, errors.New("expected a matrix directory with a valid matrix.json")
	}
	cells := plan.cells()
	if len(cells) != len(plan.Trials) {
		return nil, errors.New("incomplete matrix roster")
	}
	dirs := make([]string, 0, len(cells))
	for i, cell := range cells {
		member := plan.Trials[i]
		info, err := root.Lstat(cell.dir)
		if member.Directory != cell.dir || err != nil || !info.IsDir() {
			return nil, fmt.Errorf("missing or invalid matrix member %s", cell.dir)
		}
		path := filepath.Join(dir, cell.dir)
		app, trial, err := openBenchmark(path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", cell.dir, err)
		}
		app.Close()
		if trial.ID != member.ID || trial.Task != cell.task || trial.Framework != cell.framework || trial.Agent != plan.Agent {
			return nil, fmt.Errorf("mismatched matrix member %s", cell.dir)
		}
		dirs = append(dirs, path)
	}
	return dirs, nil
}

// Require the same definitions even for loose trials prepared by different
// builds. Historical reports remain readable through summary.
func comparisonAttempts(dir string) ([]benchmarkReport, error) {
	root, trial, err := openBenchmark(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if _, err := trial.fixture(); err != nil {
		return nil, err
	}
	return trial.attempts(root)
}

// Comparisons must be balanced. An arbitrary selection remains available via
// summary, which never silently pools frameworks, versions or agent labels.
func compareBenchmarks(dirs []string) (benchmarkComparison, error) {
	var result benchmarkComparison
	if len(dirs) == 1 {
		var err error
		dirs, err = matrixDirectories(dirs[0])
		if err != nil {
			return result, err
		}
	}
	grouped, byTask := benchmarkGroups{}, benchmarkGroups{}
	seen := map[string]bool{}
	targets := map[string]string{}
	counts := map[[2]string]int{}
	tasks := map[string]bool{}
	var label string
	for i, dir := range dirs {
		attempts, err := comparisonAttempts(dir)
		if err != nil {
			return result, fmt.Errorf("%s: %w", filepath.Base(dir), err)
		}
		first := attempts[0]
		if i == 0 {
			label = first.Agent
		}
		if seen[first.ID] || first.Suite != "shared" || first.Agent != label {
			return result, errors.New("compare distinct shared trials with the same agent label")
		}
		seen[first.ID] = true
		if target, ok := targets[first.Framework]; ok && target != first.FrameworkVersion {
			return result, errors.New("mixed framework versions in comparison")
		}
		targets[first.Framework] = first.FrameworkVersion
		tasks[first.Task] = true
		counts[[2]string{first.Framework, first.Task}]++
		grouped.add(attempts, false)
		byTask.add(attempts, true)
	}
	if len(targets) < 2 {
		return result, errors.New("a comparison requires at least two frameworks")
	}
	repeats := len(dirs) / (len(tasks) * len(targets))
	for framework := range targets {
		for task := range tasks {
			if repeats == 0 || counts[[2]string{framework, task}] != repeats {
				return result, errors.New("unbalanced comparison, supply the same tasks and repetition counts for every framework")
			}
		}
	}
	result.Summary = grouped.results()
	result.ByTask = byTask.results()
	return result, nil
}

func newBenchmarkCompareCmd(asJSON *bool) *cobra.Command {
	return &cobra.Command{
		Use: "compare <matrix-dir> | <trial-dir> <trial-dir>...", Short: "Compare completed balanced trials, overall and per task",
		Args: cobra.MinimumNArgs(1), RunE: func(c *cobra.Command, args []string) error {
			result, err := compareBenchmarks(args)
			if err != nil {
				return err
			}
			return writeComparison(c.OutOrStdout(), result, *asJSON)
		},
	}
}

func writeComparison(w io.Writer, result benchmarkComparison, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(w).Encode(result)
	}
	fmt.Fprintln(w, "All shared tasks")
	printBenchmarkSummaries(w, result.Summary)
	fmt.Fprintln(w, "By task")
	printBenchmarkSummaries(w, result.ByTask)
	return nil
}
