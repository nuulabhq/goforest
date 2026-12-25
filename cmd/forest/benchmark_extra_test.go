package main

import (
	"go/format"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/version"
)

func TestBenchmarkExtraFixtures(t *testing.T) {
	for _, task := range []string{"auth", "mcp", "safe-tools"} {
		t.Run(task, func(t *testing.T) {
			first, err := benchmarkExtraFiles(task)
			if err != nil {
				t.Fatal(err)
			}
			second, err := benchmarkExtraFiles(task)
			if err != nil || !maps.Equal(first, second) {
				t.Fatal("non-repeatable benchmark fixture", err)
			}
			if _, ok := first[".env"]; ok {
				t.Fatal("unexpected credential file")
			}
			if !strings.Contains(first["go.mod"], "module example.org/park") ||
				!strings.Contains(first["go.mod"], "require "+frameworkPath+" v"+version.Release) ||
				benchmarkExtraPrompt(task) == "" {
				t.Fatal("missing task prompt or dependency pin")
			}
		})
	}
}

// Correcting a fixture takes only the advertised edits. Never ship these
// reference solutions with a prepared benchmark directory.
func solveExtraBenchmark(t *testing.T, task, app string) {
	t.Helper()
	var name, old, next string
	switch task {
	case "auth":
		name = "auth.go"
		old = "})\n\tr.GET(\"/me\","
		next = "}).Guards(guard)\n\tr.GET(\"/me\","
	case "mcp":
		name = "tools.go"
		old = "func registerTools(srv *mcp.Server) {"
		next = old + `
	type request struct {
		ID string ` + "`json:\"id\"`" + `
	}
	type result struct {
		Status string ` + "`json:\"status\"`" + `
	}
	mcp.AddTool(srv, "trail_status", "Get trail status", func(_ context.Context, req request) (result, error) {
		switch req.ID {
		case "cedar":
			return result{Status: "open"}, nil
		case "alder":
			return result{Status: "closed"}, nil
		default:
			return result{}, fmt.Errorf("unknown trail")
		}
	}, mcp.ReadOnly())`
	case "safe-tools":
		name = "assistant.go"
		old = "\"close_trail\":  closeTrail,"
		next = ""
	default:
		t.Fatalf("unexpected task %s", task)
	}
	path := filepath.Join(app, name)
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(source), old) != 1 {
		t.Fatalf("expected one reference edit in %s", name)
	}
	edited, err := format.Source([]byte(strings.Replace(string(source), old, next, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, edited, 0644); err != nil {
		t.Fatal(err)
	}
}
