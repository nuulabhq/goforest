package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/spf13/cobra"
)

// Operate only on trusted, embedded starters, never an agent's submission.
// Exercise the HTTP-only and SQLite module graphs separately. Adding SQLite
// can change selected transitive dependencies even at identical router pins.
func warmBenchmark(ctx context.Context, f benchmarkFramework, download bool) error {
	for _, task := range []string{"endpoint", "migrations"} {
		files, err := benchmarkApp(task, f)
		if err != nil {
			return err
		}
		if download {
			if err := fetchBenchmarkModules(ctx, files); err != nil {
				return fmt.Errorf("%s %s: %w", f.Name, task, err)
			}
		}
		result, err := runBenchmarkTests(ctx, files, "-run", "^TestParkHealth$", ".")
		if err != nil {
			return fmt.Errorf("%s %s: %w", f.Name, task, err)
		}
		if !result.ok {
			return fmt.Errorf("%s %s starter failed the health check, verify your Go toolchain and local cache", f.Name, task)
		}
	}
	return nil
}

func fetchBenchmarkModules(ctx context.Context, files map[string]string) error {
	parent, err := os.MkdirTemp("", "forest-deps-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(parent)
	dir := filepath.Join(parent, "app")
	if err = writeStarter(dir, files, true); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "go", "mod", "tidy")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOTOOLCHAIN=local", "GOTELEMETRY=off")
	cancelChildGroup(cmd)
	cmd.WaitDelay = 2 * time.Second
	if err = cmd.Run(); err != nil {
		return errors.New("go mod tidy failed on the trusted starter, check your Go module proxy and toolchain")
	}
	return nil
}

func newBenchmarkWarmupCmd(asJSON *bool) *cobra.Command {
	var frameworks []string
	var download bool
	cmd := &cobra.Command{Use: "warmup", Short: "Check the shared suite's local dependency cache and starter HTTP routes", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			var selected []benchmarkFramework
			for i, name := range frameworks {
				f, err := findFramework(name)
				if err != nil {
					return err
				}
				if slices.Contains(frameworks[:i], name) {
					return errors.New("duplicate framework")
				}
				selected = append(selected, f)
			}
			if len(selected) == 0 {
				return errors.New("select at least one framework")
			}
			for _, f := range selected {
				if err := warmBenchmark(c.Context(), f, download); err != nil {
					return err
				}
				if !*asJSON {
					fmt.Fprintf(c.OutOrStdout(), "PASS %s %s\n", f.Name, f.Version)
				}
			}
			if *asJSON {
				return json.NewEncoder(c.OutOrStdout()).Encode(selected)
			}
			return nil
		},
	}
	cmd.Flags().StringSliceVar(&frameworks, "frameworks", frameworkNames(), "Comma-separated frameworks to check")
	cmd.Flags().BoolVar(&download, "download", false, "Run go mod tidy on disposable, embedded starters before offline checks")
	return cmd
}
