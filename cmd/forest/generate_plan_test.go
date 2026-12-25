package main

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
)

// Include directories as well as file contents. A preview must not even leave
// an empty package directory or a temporary file behind.
func generationSnapshot(t *testing.T, root string) map[string][32]byte {
	t.Helper()
	files := map[string][32]byte{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		var data []byte
		if d.Type().IsRegular() {
			data, err = os.ReadFile(path)
		}
		files[path] = sha256.Sum256(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestDryRunGenerators(t *testing.T) {
	t.Chdir(t.TempDir())
	if _, err := testCLI(t, "new", "camp"); err != nil {
		t.Fatal(err)
	}
	t.Chdir("camp")
	for _, kind := range []string{"module", "controller", "service", "entity", "resolver", "microservice", "guard", "interceptor", "job", "workflow", "command"} {
		t.Run(kind, func(t *testing.T) {
			name := "preview" + kind
			args := []string{"generate", kind, name}
			before := generationSnapshot(t, ".")
			dry, err := testCLI(t, append(args, "--dry-run")...)
			if err != nil || !strings.Contains(dry, "WOULD CREATE") || !maps.Equal(before, generationSnapshot(t, ".")) {
				t.Fatal(dry, err)
			}
			if kind == "module" && (!strings.Contains(dry, "WOULD REGISTER main.go") || strings.Count(dry, "WOULD CREATE") != 3) {
				t.Fatal(dry)
			}
			if kind == "command" && !strings.Contains(dry, "WOULD REGISTER in the application console") {
				t.Fatal(dry)
			}
			got, err := testCLI(t, args...)
			if err != nil {
				t.Fatal(got, err)
			}
			want := strings.ReplaceAll(strings.TrimSuffix(dry, "  WOULD REGISTER in the application console\n"), "WOULD ", "")
			if got != want {
				t.Fatalf("preview and generation differed: %q versus %q", dry, got)
			}
			after := generationSnapshot(t, ".")
			if _, err := testCLI(t, append(args, "--dry-run")...); err == nil || !maps.Equal(after, generationSnapshot(t, ".")) {
				t.Fatal("preview missed a collision or changed files")
			}
		})
	}
}

func TestDryRunRegistrationAndDeclarations(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := writeNewFiles(".", map[string]string{
		"go.mod": "module example.org/camp\n",
		"main.go": `package main
import (
    "github.com/nuulabhq/goforest"
    f "example.org/camp/modules/ready"
)
func main(){forest.New([]*forest.Module{f.Module()})}`,
		"modules/existing/custom.go":            "package existing\ntype ExistingService struct{}",
		"modules/used/custom.go":                "package used\nfunc Module() {}",
		"modules/bad/custom.go":                 "private-value",
		"modules/collide/collide_controller.go": "package collide",
	}); err != nil {
		t.Fatal(err)
	}
	before := generationSnapshot(t, ".")
	for _, tc := range []struct{ args, want string }{
		{"mod ready", "ALREADY REGISTERED main.go"},
		{"mod ready --no-register", "SKIP registration"},
		{"module forest --dir internal/features", "WOULD REGISTER main.go"},
		{"controller existing", "WOULD CREATE modules/existing/existing_controller.go"},
		{"co existing", "WOULD CREATE modules/existing/existing_controller.go"},
	} {
		out, err := testCLI(t, append([]string{"g", "--dry-run"}, strings.Fields(tc.args)...)...)
		if err != nil || !strings.Contains(filepath.ToSlash(out), tc.want) || strings.Contains(out, "existing_service.go") {
			t.Fatal(tc.args, out, err)
		}
	}
	for _, args := range []string{"module main", "module type", "mod 123", "module used", "controller collide", "controller bad", "what tags", "command greet", "command test", "module denied -d ../other"} {
		out, err := testCLI(t, append([]string{"g", "--dry-run"}, strings.Fields(args)...)...)
		if err == nil || strings.Contains(fmt.Sprint(out, err), "private-value") {
			t.Fatal(args, out, err)
		}
	}
	if !maps.Equal(before, generationSnapshot(t, ".")) {
		t.Fatal("preview changed files")
	}
	if err := os.WriteFile("main.go", []byte("package main\nfunc main(){ private-value"), 0644); err != nil {
		t.Fatal(err)
	}
	out, err := testCLI(t, "g", "mod", "trails", "--dry-run")
	if err != nil || !strings.Contains(out, "Register trails.Module() manually") || strings.Contains(out, "private-value") {
		t.Fatal(out, err)
	}
}

func TestMCPGeneratePlan(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if _, err := testCLI(t, "new", "camp"); err != nil {
		t.Fatal(err)
	}
	before := generationSnapshot(t, dir)
	for _, readonly := range []bool{true, false} {
		srv, err := (&cliServer{root: dir, readOnly: readonly, allowWrite: !readonly}).server()
		if err != nil {
			t.Fatal(err)
		}
		tc, err := mcp.NewTestClient(t.Context(), srv)
		if err != nil {
			t.Fatal(err)
		}
		defer tc.Close()
		tools, err := tc.ListTools(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		const plan = "forest_generate_plan"
		var found, writeAllowed bool
		for _, tool := range tools {
			if tool.Name == plan {
				found = tool.Annotations != nil && tool.Annotations.ReadOnlyHint && tool.Annotations.OpenWorldHint != nil && !*tool.Annotations.OpenWorldHint
			}
			writeAllowed = writeAllowed || tool.Name == "forest_generate"
		}
		if !found || writeAllowed == readonly {
			t.Fatal("incorrect generator permissions")
		}
		for _, tt := range []struct {
			kind, name, registration string
			skipped                  bool
			files                    []string
		}{
			{"module", "permit", "automatic", false, []string{"modules/permit/permit_service.go", "modules/permit/permit_controller.go", "modules/permit/permit_module.go"}},
			{"mod", "permit", "skipped", true, []string{"modules/permit/permit_service.go", "modules/permit/permit_controller.go", "modules/permit/permit_module.go"}},
			{"command", "report", "console", false, []string{"command_report_cmd.go"}},
			{"service", "permit", "none", false, []string{"modules/permit/permit_service.go"}},
		} {
			var out generationPlan
			in := generateInput{Project: "camp", Kind: tt.kind, Name: tt.name, NoRegister: tt.skipped}
			if err := tc.CallToolJSON(t.Context(), plan, in, &out); err != nil {
				t.Fatal(err)
			}
			for i, path := range out.Files {
				out.Files[i] = filepath.ToSlash(path)
			}
			if !slices.Equal(out.Files, tt.files) || out.Registration != tt.registration || out.Warning != "" {
				t.Fatal(out)
			}
		}
		for _, in := range []generateInput{
			{Project: "../other", Kind: "module", Name: "trail"},
			{Project: "camp", Kind: "module", Name: "../trail"},
			{Project: "camp", Kind: "--help", Name: "trail"},
			{Project: "camp", Kind: "module", Name: "greeting"},
			{Project: "camp", Kind: "command", Name: "help"},
		} {
			if err := tc.CallToolJSON(t.Context(), plan, in, nil); err == nil {
				t.Fatal("accepted", in)
			}
		}
	}
	if !maps.Equal(before, generationSnapshot(t, dir)) {
		t.Fatal("planning changed project")
	}
}

func TestDryRunSymlinks(t *testing.T) {
	other := t.TempDir()
	if err := writeNewFiles(other, map[string]string{"secret.go": "private-value"}); err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{"main.go", "go.mod", "modules", "modules/permit", "modules/permit/handwritten.go", "command_report_cmd.go"} {
		root := t.TempDir()
		kind, name := "module", "permit"
		if link == "command_report_cmd.go" {
			kind, name = "command", "report"
			if err := writeNewFiles(root, map[string]string{"main.go": "package main\nfunc main(){runConsole()}"}); err != nil {
				t.Fatal(err)
			}
		}
		dest := filepath.Join(root, link)
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			t.Fatal(err)
		}
		source := other
		if strings.HasSuffix(link, ".go") || link == "go.mod" {
			source = filepath.Join(other, "secret.go")
		}
		if err := os.Symlink(source, dest); err != nil {
			t.Skip("requires symlinks")
		}
		if _, err := previewGeneration(root, "modules", kind, name, false, resourceOptions{}); err == nil || strings.Contains(err.Error(), "private-value") {
			t.Fatal(link, err)
		}
	}
}
