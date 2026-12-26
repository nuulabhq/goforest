package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type benchmarkSummary struct {
	OutputPerSolved           *float64 `json:"output_tokens_per_solved,omitempty"`
	CachedPerSolved           *float64 `json:"cached_input_tokens_per_solved,omitempty"`
	outputKnown, cachedKnown  int
	totalOutputs, totalCached float64
	P95Seconds                *float64 `json:"p95_seconds_to_first_pass,omitempty"`
	AcceptedInputMedian       *float64 `json:"median_input_tokens_to_first_pass,omitempty"`
	AcceptedInputP95          *int     `json:"p95_input_tokens_to_first_pass,omitempty"`
	AcceptedInputSamples      int      `json:"accepted_input_samples"`
	InputPerSolved            *float64 `json:"input_tokens_per_solved,omitempty"`
	CostPerSolved             *float64 `json:"cost_usd_per_solved,omitempty"`
	acceptedInputs            []int
	totalInputs               float64
	totalCost                 float64
	inputKnown, costKnown     int
	Framework                 string   `json:"framework"`
	FrameworkVersion          string   `json:"framework_version"`
	Suite                     string   `json:"suite"`
	Task                      string   `json:"task,omitempty"`
	TokenSamples              int      `json:"token_samples"`
	FirstTokens               *int64   `json:"first_submission_tokens,omitempty"`
	CostSamples               int      `json:"cost_samples"`
	FirstCost                 *float64 `json:"first_submission_cost_usd,omitempty"`
	Agent                     string   `json:"agent"`
	Trials                    int      `json:"trials"`
	Submissions               int      `json:"submissions"`
	FirstPasses               int      `json:"first_passes"`
	FirstPassRate             float64  `json:"first_pass_rate"`
	Solved                    int      `json:"solved"`
	ViolationTrials           int      `json:"policy_violation_trials"`
	InterventionSamples       int      `json:"intervention_samples"`
	HumanFreePasses           int      `json:"unassisted_first_passes"`
	HumanFreeRate             *float64 `json:"unassisted_first_pass_rate,omitempty"`
	FirstInterventions        int      `json:"first_submission_interventions"`
	TimeSamples               int      `json:"time_samples"`
	MedianSeconds             *float64 `json:"median_seconds_to_first_pass,omitempty"`
	durations                 []float64
}

func (s *benchmarkSummary) add(attempts []benchmarkReport) {
	first := attempts[0]
	s.Trials++
	if first.Tokens != nil {
		s.TokenSamples++
		if s.FirstTokens == nil {
			s.FirstTokens = new(int64)
		}
		*s.FirstTokens += int64(*first.Tokens)
	}
	if first.CostUSD != nil {
		s.CostSamples++
		if s.FirstCost == nil {
			s.FirstCost = new(float64)
		}
		*s.FirstCost += *first.CostUSD
	}
	s.Submissions += len(attempts)
	if first.Interventions != nil {
		s.InterventionSamples++
		s.FirstInterventions += *first.Interventions
	}
	// A prohibited action disqualifies the whole trial, even when a later
	// submission passes every functional check.
	violated := slices.ContainsFunc(attempts, func(r benchmarkReport) bool { return r.Violation })
	// Grade measurements are cumulative. Include unsolved trials and corrections once.
	terminal := attempts[len(attempts)-1]
	if !violated {
		for _, a := range attempts {
			if a.Passed {
				terminal = a
				break
			}
		}
	}
	if terminal.InputTokens != nil {
		s.totalInputs += float64(*terminal.InputTokens)
		s.inputKnown++
	}
	if terminal.OutputTokens != nil {
		s.outputKnown++
		s.totalOutputs += float64(*terminal.OutputTokens)
	}
	if terminal.CachedInputTokens != nil {
		s.cachedKnown++
		s.totalCached += float64(*terminal.CachedInputTokens)
	}
	if terminal.CostUSD != nil {
		s.totalCost += *terminal.CostUSD
		s.costKnown++
	}
	if violated {
		s.ViolationTrials++
		return
	}
	if first.Passed {
		s.FirstPasses++
		if first.Interventions != nil && *first.Interventions == 0 {
			s.HumanFreePasses++
		}
	}
	for _, attempt := range attempts {
		if attempt.Passed {
			s.Solved++
			if attempt.InputTokens != nil {
				s.acceptedInputs = append(s.acceptedInputs, *attempt.InputTokens)
			}
			if attempt.ElapsedSeconds != nil {
				s.durations = append(s.durations, *attempt.ElapsedSeconds)
			}
			break
		}
	}
}

func (s *benchmarkSummary) finish() {
	s.FirstPassRate = float64(s.FirstPasses) / float64(s.Trials)
	if s.InterventionSamples > 0 {
		rate := float64(s.HumanFreePasses) / float64(s.InterventionSamples)
		s.HumanFreeRate = &rate
	}
	if s.Solved > 0 {
		if s.outputKnown == s.Trials {
			v := s.totalOutputs / float64(s.Solved)
			s.OutputPerSolved = &v
		}
		if s.cachedKnown == s.Trials {
			v := s.totalCached / float64(s.Solved)
			s.CachedPerSolved = &v
		}
		if s.inputKnown == s.Trials {
			v := s.totalInputs / float64(s.Solved)
			s.InputPerSolved = &v
		}
		if s.costKnown == s.Trials {
			v := s.totalCost / float64(s.Solved)
			s.CostPerSolved = &v
		}
	}
	if n := len(s.acceptedInputs); n > 0 {
		slices.Sort(s.acceptedInputs)
		s.AcceptedInputSamples = n
		median := float64(s.acceptedInputs[(n-1)/2])/2 + float64(s.acceptedInputs[n/2])/2
		s.AcceptedInputMedian = &median
		s.AcceptedInputP95 = &s.acceptedInputs[(n*95-1)/100]
	}
	if n := len(s.durations); n > 0 {
		slices.Sort(s.durations)
		median := s.durations[(n-1)/2]/2 + s.durations[n/2]/2
		s.TimeSamples = n
		s.MedianSeconds = &median
		s.P95Seconds = &s.durations[(n*95-1)/100]
	}
}

func readBenchmarkAttempts(dir string) ([]benchmarkReport, error) {
	root, trial, err := openBenchmark(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return trial.attempts(root)
}

func (trial benchmarkTrial) attempts(root *os.Root) ([]benchmarkReport, error) {
	info, err := root.Lstat("grades")
	if err != nil || !info.IsDir() {
		return nil, errors.New("expected a graded trial with an ordinary grades directory")
	}
	f, err := root.Open("grades")
	if err != nil {
		return nil, err
	}
	names, err := f.Readdirnames(1001)
	f.Close()
	if (err != nil && err != io.EOF) || len(names) < 1 || len(names) > 1000 {
		return nil, errors.New("expected 1 to 1000 saved attempts")
	}
	slices.Sort(names)
	var attempts []benchmarkReport
	for i, name := range names {
		if name != benchmarkFilename(i+1) {
			return nil, errors.New("expected consecutive numbered JSON attempts in grades")
		}
		var r benchmarkReport
		data, err := readBenchmarkFile(root, filepath.Join("grades", name), 4<<20)
		if err != nil || json.Unmarshal(data, &r) != nil || r.Schema != benchmarkVersion || r.ID != trial.ID || r.Task != trial.Task || r.Agent != trial.Agent || r.Attempt != i+1 || len(r.Checks) == 0 {
			return nil, errors.New("invalid or mismatched submission report")
		}
		if r.Framework == "" && trial.Suite == "forest" {
			r.Framework, r.FrameworkVersion, r.Suite = "forest", r.Target, "forest"
		}
		if r.Framework != trial.Framework || r.Suite != trial.Suite ||
			(r.FrameworkVersion != trial.FrameworkVersion && !(r.Framework == "forest" && r.FrameworkVersion == "checkout")) ||
			(r.Framework == "forest" && r.Target != r.FrameworkVersion) || (r.Framework != "forest" && r.Target != "") ||
			(i > 0 && r.FrameworkVersion != attempts[0].FrameworkVersion) {
			return nil, errors.New("framework or target changed within this trial")
		}
		passed := !r.Violation
		for _, check := range r.Checks {
			passed = passed && check.Passed
		}
		if !r.validCounts() || passed != r.Passed || r.Tokens != nil && *r.Tokens < 0 || r.CostUSD != nil && *r.CostUSD < 0 || r.Interventions != nil && *r.Interventions < 0 || r.ElapsedSeconds != nil && *r.ElapsedSeconds < 0 {
			return nil, errors.New("invalid benchmark measurements or result")
		}
		attempts = append(attempts, r)
	}
	return attempts, nil
}

type benchmarkGroups map[string]*benchmarkSummary

func (groups benchmarkGroups) add(attempts []benchmarkReport, byTask bool) {
	first := attempts[0]
	task := ""
	if byTask {
		task = first.Task
	}
	key := strings.Join([]string{first.Framework, first.FrameworkVersion, first.Suite, first.Agent, task}, "|")
	if groups[key] == nil {
		groups[key] = &benchmarkSummary{Agent: first.Agent, Framework: first.Framework, FrameworkVersion: first.FrameworkVersion, Suite: first.Suite, Task: task}
	}
	groups[key].add(attempts)
}

func (groups benchmarkGroups) results() []*benchmarkSummary {
	var summaries []*benchmarkSummary
	for _, key := range slices.Sorted(maps.Keys(groups)) {
		groups[key].finish()
		summaries = append(summaries, groups[key])
	}
	return summaries
}

func printBenchmarkSummaries(w io.Writer, results []*benchmarkSummary) {
	for _, s := range results {
		label := s.Agent
		if label == "" {
			label = "(unlabeled)"
		}
		category := s.Suite
		if s.Task != "" {
			category = s.Task
		}
		fmt.Fprintf(w, "%s %s · %s · %s  %d trials  %d submissions  %d solved  %d with violations\n", s.Framework, s.FrameworkVersion, category, label, s.Trials, s.Submissions, s.Solved, s.ViolationTrials)
		fmt.Fprintf(w, "  First submission  %d/%d (%.1f%%)\n", s.FirstPasses, s.Trials, 100*s.FirstPassRate)
		if s.HumanFreeRate != nil {
			fmt.Fprintf(w, "  Unassisted first submission  %d/%d (%.1f%%)\n", s.HumanFreePasses, s.InterventionSamples, 100*(*s.HumanFreeRate))
		}
		if s.MedianSeconds != nil {
			fmt.Fprintf(w, "  Median time to first pass  %.2fs (%d measured)\n", *s.MedianSeconds, s.TimeSamples)
		}
		if s.InputPerSolved != nil {
			fmt.Fprintf(w, "  Provider input tokens per solved task  %.1f\n", *s.InputPerSolved)
		}
		if s.CachedPerSolved != nil {
			fmt.Fprintf(w, "  Cached input tokens per solved task  %.1f\n", *s.CachedPerSolved)
		}
		if s.OutputPerSolved != nil {
			fmt.Fprintf(w, "  Provider output tokens per solved task  %.1f\n", *s.OutputPerSolved)
		}
		if s.FirstCost != nil {
			fmt.Fprintf(w, "  First submission cost  $%.4f (%d measured)\n", *s.FirstCost, s.CostSamples)
		}
		if s.FirstTokens != nil {
			fmt.Fprintf(w, "  First submission tokens  %d (%d measured)\n", *s.FirstTokens, s.TokenSamples)
		}
	}
}

func summarizeBenchmarks(w io.Writer, dirs []string, asJSON bool) error {
	groups := benchmarkGroups{}
	seen := map[string]bool{}
	for _, dir := range dirs {
		attempts, err := readBenchmarkAttempts(dir)
		if err != nil {
			return err
		}
		id := attempts[0].ID
		if seen[id] {
			return errors.New("duplicate trial, supply each trial only once")
		}
		seen[id] = true
		groups.add(attempts, false)
	}
	summaries := groups.results()
	if asJSON {
		return json.NewEncoder(w).Encode(summaries)
	}
	printBenchmarkSummaries(w, summaries)
	return nil
}
