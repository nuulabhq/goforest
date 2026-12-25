package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/eval"
	"github.com/nuulabhq/goforest/tools"
	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/trajectdb"
	"github.com/spf13/cobra"
)

func newTracesCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "traces", Short: "Test AI workflows locally or inspect a TrajectDB project as JSON"}
	var limit int
	read := func(use, desc string, argc int, run func(context.Context, *trajectdb.Client, []string) (any, error)) *cobra.Command {
		sub := &cobra.Command{Use: use, Short: desc, Args: cobra.ExactArgs(argc), RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			client, err := trajectdb.ReaderFromEnv()
			if err != nil {
				return err
			}
			out, err := run(cmd.Context(), client, args)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
		}}
		cmd.AddCommand(sub)
		return sub
	}
	read("check", "Check readiness and span query access", 0, func(ctx context.Context, c *trajectdb.Client, _ []string) (any, error) {
		if err := c.Ready(ctx); err != nil {
			return nil, err
		}
		if _, err := c.Recent(ctx, 1); err != nil {
			return nil, err
		}
		return map[string]bool{"ready": true, "query": true}, nil
	})
	recent := read("recent", "List recent traces in the configured project", 0, func(ctx context.Context, c *trajectdb.Client, _ []string) (any, error) {
		return c.Recent(ctx, limit)
	})
	recent.Flags().IntVar(&limit, "limit", 10, "Number of traces to return (1–100)")
	read("show <trace-id>", "Read span metadata, parent links and usage", 1, func(ctx context.Context, c *trajectdb.Client, args []string) (any, error) {
		return c.Trace(ctx, args[0])
	})
	read("scores <trace-id>", "Read programmatic scores for a trace", 1, func(ctx context.Context, c *trajectdb.Client, args []string) (any, error) {
		return c.Scores(ctx, args[0])
	})
	cmd.AddCommand(newTracesDemoCmd(), newTracesGradeCmd())
	return cmd
}

func newTracesDemoCmd() *cobra.Command {
	var publish bool
	var save string
	cmd := &cobra.Command{Use: "demo", Short: "Run and grade a scripted tool call offline", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			ctx := cmd.Context()
			spans, err := demoSpans(ctx)
			if err != nil {
				return err
			}
			report, err := eval.EvaluateTrajectory(spans, eval.TrajectoryPolicy{
				RequiredTools: []string{"trail_status"}, ForbiddenTools: []string{"close_trail"},
				FailOnToolError: true, MaxModelCalls: 2, MaxTokens: 32,
			})
			if err != nil {
				return err
			}
			if save != "" {
				file, err := os.OpenFile(save, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
				if err != nil {
					return err
				}
				if err := errors.Join(json.NewEncoder(file).Encode(spans), file.Close()); err != nil {
					return err
				}
			}
			if publish {
				client, err := trajectdb.FromEnv()
				if err != nil {
					return err
				}
				out, err := client.Exporter()
				if err != nil {
					return err
				}
				for _, span := range spans {
					out.OnEnd(span)
				}
				if err := out.Shutdown(ctx); err != nil {
					return err
				}
				if out.Dropped() != 0 {
					return errors.New("trace export incomplete")
				}
				if err := client.WriteScore(ctx, trajectdb.Score{
					TraceID: report.TraceID, SpanID: report.RootSpanID, Name: "trail_check", Version: "v1", Value: report.Score, Pass: report.Passed,
				}); err != nil {
					return fmt.Errorf("trace %s exported, score failed: %w", report.TraceID, err)
				}
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
		}}
	cmd.Flags().BoolVar(&publish, "publish", false, "Send demo metadata and score to the configured TrajectDB project")
	cmd.Flags().StringVar(&save, "save", "", "Save metadata as a new JSON file for offline grading")
	return cmd
}

func demoSpans(ctx context.Context) ([]trace.SpanData, error) {
	model := ai.NewFakeModel().
		RespondToolCall("call1", "trail_status", map[string]any{}, core.Usage{InputTokens: 4, OutputTokens: 2, TotalTokens: 6}).
		RespondText("The trail is open.", core.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15})
	registry := tools.NewRegistry()
	if err := registry.Register(tools.Build("trail_status").Description("Read the trail status").
		Handler(func(context.Context, string) (string, error) { return "open", nil }).Create()); err != nil {
		return nil, err
	}
	store := trace.NewMemoryStore(1)
	ctx, root := trace.Start(trace.WithRecorder(ctx, trace.MetadataOnly(store)), trace.KindWorkflow, "trail check")
	_, err := ai.GenerateText(ctx, ai.GenerateTextRequest{Model: model, Prompt: "Is the trail open?", Tools: registry})
	root.End(err)
	if err != nil {
		return nil, err
	}
	spans, ok := store.Trace(root.TraceID)
	if !ok {
		return nil, errors.New("demo trace missing")
	}
	return spans, nil
}
