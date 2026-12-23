package scaffold

import (
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilesRenderAndParse(t *testing.T) {
	files, err := Files(Options{Name: "weather-mcp", Description: "Weather tools"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"go.mod", "main.go", "tools.go", "tools_test.go", "README.md", "Dockerfile", ".gitignore"} {
		if _, ok := files[want]; !ok {
			t.Fatalf("missing %s", want)
		}
	}
	fset := token.NewFileSet()
	for name, src := range files {
		if strings.HasSuffix(name, ".go") {
			if _, err := parser.ParseFile(fset, name, src, parser.AllErrors); err != nil {
				t.Fatalf("%s does not parse: %v", name, err)
			}
		}
		if strings.Contains(src, "[[") {
			t.Fatalf("%s has unrendered template markers", name)
		}
	}
	if !strings.Contains(files["main.go"], `mcp.NewServer("weather-mcp"`) || !strings.Contains(files["go.mod"], "module weather-mcp") {
		t.Fatal("name not substituted")
	}
}

func TestRejectsBadNamesAndNonEmptyDirs(t *testing.T) {
	for _, n := range []string{"", "Bad", "a", "has space", "-x"} {
		if _, err := Files(Options{Name: n}); err == nil {
			t.Errorf("%q should be rejected", n)
		}
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "x"), nil, 0o644)
	if _, err := Write(dir, Options{Name: "ok-name"}); err == nil {
		t.Fatal("non-empty dir should be rejected")
	}
}

// TestGeneratedProjectBuildsAndPasses compiles the scaffold against this
// checkout of Forest and runs its tests.
func TestGeneratedProjectBuildsAndPasses(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "demo-mcp")
	if _, err := Write(dir, Options{Name: "demo-mcp"}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	run("mod", "edit", "-require=github.com/nuulabhq/goforest@v0.0.0", "-replace=github.com/nuulabhq/goforest="+repo)
	run("mod", "tidy")
	run("test", "./...")
}
