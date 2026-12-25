//go:build race

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The SQL driver can still be listening for cancellation when Fiber recycles
// a request. Exercise both real adapters with the race detector in the child
// test process as well as in this parent.
func TestBenchmarkFiberSQLiteRace(t *testing.T) {
	if os.Getenv("FOREST_BENCHMARK_MATRIX") != "1" || testing.Short() {
		t.Skip("requires cached Fiber and SQLite modules")
	}
	for _, task := range []string{"migrations", "workflow"} {
		t.Run(task, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "trial")
			_, err := prepareFrameworkTrial(task, dir, "race", "fiber")
			if err != nil {
				t.Fatal(err)
			}
			solveDurableBenchmark(t, task, filepath.Join(dir, "app"))
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			files, err := benchmarkSnapshot(root)
			if err != nil {
				t.Fatal(err)
			}
			checks, err := benchmarkAcceptance.ReadFile("internal/benchmark/" + task + ".go.tmpl")
			if err != nil {
				t.Fatal(err)
			}
			files["forest_acceptance_test.go"] = string(checks)
			result, err := runBenchmarkTests(t.Context(), files, "-race", "-count=5", "-run", "^TestForestAcceptance$", ".")
			if err != nil || !result.ok || !result.acceptance {
				t.Fatalf("Fiber SQLite race check failed: %v %s", err, result.reason)
			}
		})
	}
}
