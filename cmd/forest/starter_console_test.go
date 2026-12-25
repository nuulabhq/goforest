package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Compile the emitted files with a user-defined command, in their own module.
func TestConsoleStarterFiles(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a generated project")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files := consoleStarterFiles()
	files["go.mod"] = "module example.org/console\n\ngo 1.26.0\n\nrequire github.com/nuulabhq/goforest v0.0.0\n"
	files["custom_test.go"] = `package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"testing"
	"time"
)

func TestCustomCommandSchedule(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	registerCommand("report", "Produce a report", func(_ context.Context, args []string, out io.Writer) error {
		fmt.Fprintln(out, "report", args)
		cancel()
		return nil
	})
	var output bytes.Buffer
	args := []string{"schedule", "run", "--every", "20ms", "--command", "report", "--", "--today"}
	if err := dispatchConsole(ctx, args, &output); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(output.Bytes(), []byte("report [--today]")) {
		t.Fatal(output.String())
	}
}
`
	for path, body := range files {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"mod", "edit", "-replace=github.com/nuulabhq/goforest=" + root},
		{"test", "-mod=mod", "-timeout=15s", "."},
	} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
}
