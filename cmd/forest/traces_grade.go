package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/nuulabhq/goforest/eval"
	"github.com/nuulabhq/goforest/trace"
	"github.com/spf13/cobra"
)

func newTracesGradeCmd() *cobra.Command {
	var tracePath, policyPath, traceID string
	cmd := &cobra.Command{
		Use: "grade", Short: "Grade a saved Forest trace locally and write a JSON report",
		Long: `Evaluate one complete trace without running models or tools.
The JSON policy accepts required_tools, forbidden_tools, fail_on_tool_error,
max_model_calls, max_tokens and max_cost_usd. A missed check prints the
report and exits with a failure. Invalid input produces no report.`,
		Example: "  forest traces grade --trace run.json --policy policy.json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			if tracePath == "" || policyPath == "" {
				return errors.New("both --trace and --policy are required")
			}
			policyData, err := readGradeFile(policyPath, "policy", 64<<10)
			if err != nil {
				return err
			}
			policy, err := gradePolicy(policyData)
			if err != nil {
				return err
			}
			data, err := readGradeFile(tracePath, "trace", 64<<20)
			if err != nil {
				return err
			}
			spans, err := gradeSpans(data, traceID)
			if err != nil {
				return err
			}
			report, err := eval.EvaluateTrajectory(spans, policy)
			if err != nil && !errors.Is(err, eval.ErrTrajectoryFailed) {
				return err
			}
			if writeErr := json.NewEncoder(cmd.OutOrStdout()).Encode(report); writeErr != nil {
				return writeErr
			}
			if err != nil {
				return eval.ErrTrajectoryFailed
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&tracePath, "trace", "", "Forest FileRecorder JSONL or JSON span array file (up to 64 MiB)")
	cmd.Flags().StringVar(&policyPath, "policy", "", "JSON trajectory policy file (up to 64 KiB)")
	cmd.Flags().StringVar(&traceID, "trace-id", "", "Select one trace when the file contains several")
	return cmd
}

func readGradeFile(path, label string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected a regular %s file", label)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%s file exceeds %d bytes", label, limit)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("cannot open %s file", label)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, fmt.Errorf("cannot read %s file within %d bytes", label, limit)
	}
	return bytes.TrimSpace(data), nil
}

// Reject duplicate, unknown and null fields instead of silently disabling
// checks. Decoder errors can include raw user input, so keep them private.
func gradePolicy(data []byte) (eval.TrajectoryPolicy, error) {
	var p eval.TrajectoryPolicy
	fields := map[string]any{
		"required_tools": &p.RequiredTools, "forbidden_tools": &p.ForbiddenTools,
		"fail_on_tool_error": &p.FailOnToolError, "max_model_calls": &p.MaxModelCalls,
		"max_tokens": &p.MaxTokens, "max_cost_usd": &p.MaxCostUSD,
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if !json.Valid(data) || data[0] != '{' {
		return p, errors.New("expected a JSON policy object")
	}
	_, _ = d.Token() // opening brace
	for d.More() {
		key, _ := d.Token()
		name := key.(string)
		dst, ok := fields[name]
		if !ok {
			return p, errors.New("unknown or duplicate policy field")
		}
		delete(fields, name)
		var value *json.RawMessage
		if d.Decode(&value) != nil || value == nil || json.Unmarshal(*value, dst) != nil {
			return p, fmt.Errorf("invalid policy value for %s", name)
		}
	}
	return p, nil
}

// FileRecorder writes an optional running snapshot followed by the finished
// span. Unlike trace.LoadFile, grading cannot skip malformed rows or convert
// unfinished spans to cancellations. Read only the named file.
func gradeSpans(data []byte, traceID string) ([]trace.SpanData, error) {
	invalid := errors.New("expected Forest span JSONL or a JSON span array")
	if len(data) == 0 {
		return nil, invalid
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	array := data[0] == '['
	if array {
		_, _ = d.Token()
	}
	var spans []trace.SpanData
	positions := make(map[string]int)
	for d.More() {
		var s trace.SpanData
		if d.Decode(&s) != nil || s.TraceID == "" || s.SpanID == "" {
			return nil, invalid
		}
		if traceID != "" && traceID != s.TraceID {
			continue
		}
		if len(spans) > 0 && spans[0].TraceID != s.TraceID {
			return nil, errors.New("multiple traces found, select one with --trace-id")
		}
		if i, seen := positions[s.SpanID]; seen {
			start := spans[i]
			if start.Status != trace.StatusRunning || !start.End.IsZero() || s.Status == trace.StatusRunning ||
				start.ParentID != s.ParentID || start.Kind != s.Kind || !start.Start.Equal(s.Start) {
				return nil, errors.New("duplicate or inconsistent span records")
			}
			spans[i] = s
			continue
		}
		if len(spans) >= 50000 {
			return nil, errors.New("grading supports up to 50000 spans per trace")
		}
		positions[s.SpanID] = len(spans)
		spans = append(spans, s)
	}
	if array {
		if end, err := d.Token(); err != nil || end != json.Delim(']') {
			return nil, invalid
		}
	}
	if d.Decode(new(json.RawMessage)) != io.EOF {
		return nil, invalid
	}
	if len(spans) == 0 {
		return nil, errors.New("no matching trace found")
	}
	return spans, nil
}
