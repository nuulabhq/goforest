package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/version"
)

func doctorCLI(t *testing.T, args ...string) doctorReport {
	t.Helper()
	raw, err := testCLI(t, append([]string{"doctor", "--json"}, args...)...)
	var r doctorReport
	if e := json.Unmarshal([]byte(raw), &r); e != nil || r.SchemaVersion != 1 || r.OK != (err == nil) || r.Diagnostics == nil || strings.Contains(raw, "private-value") {
		t.Fatalf("invalid report: %s %v", raw, err)
	}
	for _, d := range r.Diagnostics {
		if d.File == "" || filepath.IsAbs(d.File) || d.Line < 1 || d.Fix == "" || d.Evidence == "" || d.Check == "" || d.Message == "" {
			t.Fatalf("missing diagnostic context %+v", d)
		}
	}
	return r
}

func doctorCodes(t *testing.T, r doctorReport, expected ...string) {
	t.Helper()
	var codes []string
	for _, d := range r.Diagnostics {
		codes = append(codes, d.Code)
	}
	if strings.Join(codes, ",") != strings.Join(expected, ",") {
		t.Fatalf("expected %v, got %+v", expected, r)
	}
}

func doctorWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorStarterAndRepair(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GOWORK", "off")
	if out, err := testCLI(t, "new", "park"); err != nil {
		t.Fatal(out, err)
	}
	t.Chdir("park")
	doctorCodes(t, doctorCLI(t), "dependencies.unresolved")
	doctorWrite(t, "go.sum", "")
	if got := doctorCLI(t, "--strict"); !got.OK || got.FilesChecked < 2 || got.Warnings != 0 || got.Truncated {
		t.Fatalf("%+v", got)
	}
	if out, err := testCLI(t, "g", "module", "permits", "--no-register"); err != nil {
		t.Fatal(out, err)
	}
	r := doctorCLI(t)
	doctorCodes(t, r, "module.unregistered")
	if !r.OK || r.Diagnostics[0].File != "modules/permits/permits_module.go" || doctorCLI(t, "--strict").OK {
		t.Fatal(r)
	}
	if err := registerModule("modules", "permits"); err != nil {
		t.Fatal(err)
	}
	doctorCodes(t, doctorCLI(t))
	const mod = "modules/permits/permits_module.go"
	data, err := os.ReadFile(mod)
	if err != nil {
		t.Fatal(err)
	}
	doctorWrite(t, mod, strings.Replace(string(data), "Providers(forest.Provider(NewPermitsService)).", "", 1))
	r = doctorCLI(t)
	doctorCodes(t, r, "provider.missing")
	if r.OK || r.Errors != 1 || r.Diagnostics[0].File != "modules/permits/permits_controller.go" || !strings.Contains(r.Diagnostics[0].Evidence, "*permits.PermitsService") {
		t.Fatal(r)
	}
	doctorWrite(t, mod, string(data))
	doctorCodes(t, doctorCLI(t))
	doctorCodes(t, doctorCLI(t, "--docs-version", "checkout"), "docs.version")
	if out, err := testCLI(t, "doctor"); err != nil || !strings.Contains(out, "0 errors, 0 warnings") {
		t.Fatal(out, err)
	}
}

const doctorManifest = "module example.org/park\n\ngo 1.26\nrequire " + frameworkPath + " v0.5.0\n"

func TestDoctorMCPStarters(t *testing.T) {
	t.Setenv("GOWORK", "off")
	for _, args := range [][]string{{"new", "park", "--starter", "mcp"}, {"mcp", "new", "park"}} {
		t.Run(args[0], func(t *testing.T) {
			t.Chdir(t.TempDir())
			if out, err := testCLI(t, args...); err != nil {
				t.Fatal(out, err)
			}
			t.Chdir("park")
			r := doctorCLI(t)
			doctorCodes(t, r, "dependencies.unresolved")
			if r.ForestVersion != "v"+version.Release || !r.OK {
				t.Fatal(r)
			}
		})
	}
}

func TestDoctorGraphAndRoutes(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GOWORK", "off")
	if err := writeNewFiles(".", map[string]string{
		"go.mod": doctorManifest, "go.sum": "",
		"modules/lake/service.go": `package lake
import "github.com/nuulabhq/goforest"
type Store struct{}
func Module() *forest.Module {
    return forest.NewModule("lake").Providers(forest.Value(&Store{}))
}`,
		"modules/park/feature.go": `package park
import (
  tree "github.com/nuulabhq/goforest"
  data "example.org/park/modules/lake"
)
type controller struct{}
func build(s *data.Store) *controller { return &controller{} }
func (*controller) Prefix() string { return "/trail" }
func (*controller) Routes(r *tree.Router) {
    g := r.Group("/permits")
    g.GET("/:name",nil)
    g.GET("/:name",nil).Version("2")
    g.POST("/:name",nil)
}
func Module() *tree.Module {
    return tree.NewModule("park").Prefix("/private-value").Imports(data.Module()).Controllers(build)
}`,
		"ignored_test.go": "broken", "hidden.go": "//go:build doctorexcluded\n\nbroken",
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	const main = `package main
import (
  f "github.com/nuulabhq/goforest"
  p "example.org/park/modules/park"
)
func init() {panic("private-value")}
func main() {
    app := f.New([]*f.Module{p.Module()}, f.WithGlobalPrefix("/api"))
    app.Router().GET("/private-value/trail/permits/{id}",nil)
}`
	doctorWrite(t, "main.go", main)
	got := doctorCLI(t)
	doctorCodes(t, got, "route.collision")
	if got.FilesChecked != 3 || got.Diagnostics[0].Line != 9 || !strings.Contains(got.Diagnostics[0].Evidence, "feature.go:") {
		t.Fatal(got)
	}
	doctorWrite(t, "main.go", strings.Replace(main, "p.Module()", "p.Missing()", 1))
	doctorCodes(t, doctorCLI(t), "module.factory", "module.unregistered", "module.unregistered")
	doctorWrite(t, "main.go", strings.Replace(main, "[]*f.Module{p.Module()}", "load()", 1))
	doctorCodes(t, doctorCLI(t), "bootstrap.dynamic")
	doctorWrite(t, "main.go", strings.Replace(main, "p.Module()", "p.Module(),p.Module()", 1))
	doctorCodes(t, doctorCLI(t), "module.duplicate", "route.collision")
	withVersions := strings.Replace(main, `app.Router().GET("/private-value/trail/permits/{id}",nil)`, `
    r := app.Router()
    r.Group("/a").Version("1","2").GET("/:id",nil)
    r.Add("get","/a/{id}",nil).Versions("1", " 2 ")
    r.GET("/a/:id",nil).Version("1")
    r.GET("/a/:id",nil).Versions(unknown...)
    r.GET("/a/:id",nil)
`, 1)
	doctorWrite(t, "main.go", withVersions)
	doctorCodes(t, doctorCLI(t), "route.collision")
}

func TestDoctorInlineConstructors(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GOWORK", "off")
	doctorWrite(t, "go.mod", doctorManifest)
	doctorWrite(t, "go.sum", "")
	const src = `package main
import f "github.com/nuulabhq/goforest"
type DB struct{}
type Repo struct{}
func repo(db *DB) *Repo { return nil }
func main() {
  app := f.New([]*f.Module{f.NewModule("a").Providers(f.Provider(repo))})
  app.Container().Register(f.Value(DB{}))
}`
	doctorWrite(t, "main.go", src)
	r := doctorCLI(t)
	doctorCodes(t, r, "provider.missing")
	if !strings.Contains(r.Diagnostics[0].Evidence, "pointer level") {
		t.Fatal(r)
	}
	doctorWrite(t, "main.go", strings.Replace(src, "DB{}", "&DB{}", 1))
	doctorCodes(t, doctorCLI(t))
	doctorWrite(t, "main.go", strings.Replace(src, "f.Provider(repo)", "f.Provider(func(){})", 1))
	doctorCodes(t, doctorCLI(t), "provider.signature")
	doctorWrite(t, "main.go", strings.Replace(src, "f.Provider(repo)", "f.Provider(func() (*Repo, bool){return nil,false})", 1))
	doctorCodes(t, doctorCLI(t), "provider.signature")
	withBinding := strings.Replace(src, "f.Provider(repo)", "f.Bind[any, *DB]()", 1)
	doctorWrite(t, "main.go", withBinding)
	doctorCodes(t, doctorCLI(t), "provider.missing")
	doctorWrite(t, "main.go", strings.Replace(withBinding, "DB{}", "&DB{}", 1))
	doctorCodes(t, doctorCLI(t))
}

func TestDoctorBoundsAndManifest(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GOWORK", "off")
	doctorCodes(t, doctorCLI(t), "module.manifest")
	doctorWrite(t, "go.mod", "module private-value bad\n")
	doctorCodes(t, doctorCLI(t), "module.invalid")
	doctorWrite(t, "go.mod", "module park\ngo 1.21\n")
	doctorWrite(t, "main.go", "package main\nimport f \""+frameworkPath+"\"\nfunc main(){f.New(nil)}")
	doctorCodes(t, doctorCLI(t), "forest.requirement", "go.version", "dependencies.unresolved")
	doctorWrite(t, "go.mod", doctorManifest+"replace "+frameworkPath+" => ../private-value\n")
	doctorWrite(t, "go.sum", "")
	doctorCodes(t, doctorCLI(t, "--docs-version", "checkout"), "forest.override")
	doctorWrite(t, "go.mod", doctorManifest)
	doctorWrite(t, "bad.go", "package main\n//line private-value:500\nvar a = }\n")
	r := doctorCLI(t)
	doctorCodes(t, r, "source.syntax")
	if r.Diagnostics[0].Line != 3 {
		t.Fatal(r)
	}
	doctorWrite(t, "bad.go", strings.Repeat("x", contextSourceLimit+1))
	r = doctorCLI(t, "--strict")
	doctorCodes(t, r, "scan.incomplete")
	if !r.Truncated || r.OK {
		t.Fatal(r)
	}
	if out, err := testCLI(t, "doctor", "--docs-version", "../private-value"); err == nil || strings.Contains(out, "private-value") {
		t.Fatal(out, err)
	}
}

func TestDoctorEnvOptInAndReadOnlyMCP(t *testing.T) {
	workspace := t.TempDir()
	t.Chdir(workspace)
	t.Setenv("GOWORK", "off")
	t.Setenv("DATABASE_URL", "")
	t.Setenv("API_KEY", "private-value")
	if out, err := testCLI(t, "new", "park", "--auth", "api-key", "--database", "postgres", "--frontend", "vue"); err != nil {
		t.Fatal(out, err)
	}
	t.Chdir("park")
	doctorWrite(t, "go.sum", "")
	doctorCodes(t, doctorCLI(t), "frontend.bundle")
	doctorCodes(t, doctorCLI(t, "--check-env"), "config.auth", "config.database", "frontend.bundle")
	t.Setenv("DATABASE_URL", "private-value")
	t.Setenv("API_KEY", strings.Repeat("a", 32))
	doctorCodes(t, doctorCLI(t, "--check-env"), "frontend.bundle")
	if err := os.Remove(".env"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(".env", 0700); err != nil {
		t.Fatal(err)
	}
	doctorCodes(t, doctorCLI(t, "--check-env"), "config.env", "frontend.bundle")
	srv, err := (&cliServer{root: workspace, readOnly: true}).server()
	if err != nil {
		t.Fatal(err)
	}
	tc, err := mcp.NewTestClient(t.Context(), srv)
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	var result doctorReport
	if err := tc.CallToolJSON(t.Context(), "forest_doctor", map[string]any{"project": "park", "strict": true}, &result); err != nil {
		t.Fatal(err)
	}
	doctorCodes(t, result, "frontend.bundle")
	if result.OK {
		t.Fatal(result)
	}
	if err := tc.CallToolJSON(t.Context(), "forest_doctor", map[string]any{"project": "../private-value"}, &result); err == nil {
		t.Fatal("accepted outside workspace")
	}
}
