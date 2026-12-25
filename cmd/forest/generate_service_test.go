package main

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
)

func TestGenerateModuleReusesSplitService(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	if _, err := testCLI(t, "new", "park", "--module", "example.org/park"); err != nil {
		t.Fatal(err)
	}
	t.Chdir("park")
	files := map[string]string{
		"modules/cabins/catalog.go": `package cabins
//line private-value:123
type CabinsService struct{ label string }

func (s CabinsService) FindAll() []string { return []string{s.label} }
`,
		"modules/cabins/constructor.go": `package cabins

import "github.com/nuulabhq/goforest"

func NewCabinsService(c *forest.Container) (instance *CabinsService, err error) {
	return &CabinsService{label:"Cedar Lodge"}, nil
}
`,
		"modules/cabins/catalog_test.go": "package cabins_test\nfunc Module(){}\n",
	}
	if err := writeNewFiles(".", files); err != nil {
		t.Fatal(err)
	}
	before := generationSnapshot(t, ".")
	out, err := testCLI(t, "g", "module", "cabins", "--dry-run")
	want := "  WOULD REUSE modules/cabins/catalog.go\n  WOULD CREATE modules/cabins/cabins_controller.go\n  WOULD CREATE modules/cabins/cabins_module.go\n  WOULD REGISTER main.go\n"
	if err != nil || filepath.ToSlash(out) != want {
		t.Fatal(out, err)
	}

	srv, err := (&cliServer{root: dir, readOnly: true}).server()
	if err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewTestClient(t.Context(), srv)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var plan generationPlan
	if err := client.CallToolJSON(t.Context(), "forest_generate_plan", generateInput{Project: "park", Kind: "module", Name: "cabins"}, &plan); err != nil {
		t.Fatal(err)
	}
	for i, path := range plan.Files {
		plan.Files[i] = filepath.ToSlash(path)
	}
	if !slices.Equal(plan.Files, []string{"modules/cabins/cabins_controller.go", "modules/cabins/cabins_module.go"}) || filepath.ToSlash(plan.ReusedService) != "modules/cabins/catalog.go" || plan.Registration != "automatic" {
		t.Fatal(plan)
	}
	if !maps.Equal(before, generationSnapshot(t, ".")) {
		t.Fatal("preview changed the project")
	}

	got, err := testCLI(t, "g", "mod", "cabins")
	if err != nil || filepath.ToSlash(got) != strings.ReplaceAll(want, "WOULD ", "") {
		t.Fatal(got, err)
	}
	for path, src := range files {
		if b, err := os.ReadFile(path); err != nil || string(b) != src {
			t.Fatalf("modified %s: %v", path, err)
		}
	}
	if _, err := os.Stat("modules/cabins/cabins_service.go"); !os.IsNotExist(err) {
		t.Fatal("generated a duplicate service")
	}
	checkStarterFile(t, "main.go", "cabins.Module(),")
	after := generationSnapshot(t, ".")
	for _, kind := range []string{"module", "controller", "service"} {
		if _, err := testCLI(t, "g", kind, "cabins"); err == nil || !maps.Equal(after, generationSnapshot(t, ".")) {
			t.Fatalf("%s unexpectedly allowed a duplicate", kind)
		}
	}
	if testing.Short() {
		return
	}
	const check = `package main
import (
	"net/http/httptest"
	"testing"

	"example.org/park/modules/cabins"
	"github.com/nuulabhq/goforest"
)
func TestReusedService(t *testing.T) {
	app := forest.New([]*forest.Module{cabins.Module()}, forest.WithGlobalPrefix("/api"))
	if err := app.Bootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer app.Close(t.Context())
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest("GET", "/api/cabins", nil))
	if w.Code != 200 || w.Body.String() != "{\"items\":[\"Cedar Lodge\"]}\n" {
		t.Fatal(w.Code, w.Body.String())
	}
}
`
	if err := writeNewFiles(".", map[string]string{"cabins_test.go": check}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	for _, args := range [][]string{{"mod", "edit", "-replace=" + frameworkPath + "=" + repo}, {"test", "-mod=mod", "./..."}} {
		if output, err := exec.Command("go", args...).CombinedOutput(); err != nil {
			t.Fatal(string(output), err)
		}
	}
}

func TestGenerateModuleReusesGeneratedService(t *testing.T) {
	t.Chdir(t.TempDir())
	if out, err := testCLI(t, "g", "s", "day-pass", "--dir", "features"); err != nil {
		t.Fatal(out, err)
	}
	for _, opts := range [][]string{{"--dry-run"}, nil} {
		out, err := testCLI(t, append([]string{"g", "mod", "day-pass", "--dir", "features", "--no-register"}, opts...)...)
		if err != nil || !strings.Contains(filepath.ToSlash(out), "REUSE features/daypass/daypass_service.go") || strings.Count(out, "CREATE ") != 2 || strings.Contains(out, "main.go") {
			t.Fatal(out, err)
		}
	}
}

func TestGenerateModuleChecksTargetPackage(t *testing.T) {
	for name, src := range map[string]string{
		"excluded":      "//go:build neverbuild\n\n" + serviceTemplate("cabins", "Cabins"),
		"other-package": serviceTemplate("other", "Cabins"),
		"linked-parent": serviceTemplate("cabins", "Cabins"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			base := "modules"
			if name == "linked-parent" {
				base = t.TempDir()
				if err := os.Symlink(base, "modules"); err != nil {
					t.Skip("requires symlinks")
				}
			}
			if err := writeNewFiles(base, map[string]string{"cabins/store.go": src}); err != nil {
				t.Fatal(err)
			}
			before := generationSnapshot(t, base)
			for _, opts := range [][]string{{"--dry-run"}, nil} {
				if _, err := testCLI(t, append([]string{"g", "module", "cabins"}, opts...)...); err == nil || !maps.Equal(before, generationSnapshot(t, base)) {
					t.Fatal("unsafe service reuse")
				}
			}
		})
	}
}

func TestGenerateModuleRejectsConflictsBeforeWriting(t *testing.T) {
	const decl = "type CabinsService struct{}\n"
	const ctor = "func NewCabinsService() *CabinsService {return &CabinsService{}}\n"
	const find = "func (*CabinsService) FindAll() []string {return nil}\n"
	for name, src := range map[string]string{
		"missing type":              ctor + find,
		"missing constructor":       decl + find,
		"missing method":            decl + ctor,
		"constructor returns value": decl + find + "func NewCabinsService() CabinsService{return CabinsService{}}",
		"invalid error":             decl + find + "func NewCabinsService() (*CabinsService,bool){return nil,false}",
		"generic constructor":       decl + find + "func NewCabinsService[T any]() *CabinsService{return nil}",
		"variadic constructor":      decl + find + "func NewCabinsService(...int) *CabinsService{return nil}",
		"unrelated receiver":        decl + ctor + "type Other struct{}\nfunc (Other) FindAll() []string{return nil}",
		"method needs input":        decl + ctor + "func (*CabinsService) FindAll(int) []string{return nil}",
		"multiple results":          decl + ctor + "func (*CabinsService) FindAll() ([]string,error){return nil,nil}",
		"existing controller":       decl + ctor + find + "type CabinsController struct{}",
		"existing constructor":      decl + ctor + find + "func NewCabinsController(){}",
		"existing module":           decl + ctor + find + "var Module int",
		"value in type slot":        "const CabinsService = 1",
		"duplicate declaration":     decl + ctor + find + decl,
		"syntax error":              "func private-value",
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if err := writeNewFiles(".", map[string]string{"modules/cabins/handwritten.go": "package cabins\n" + src, "go.mod": "module park\n", "main.go": `package main
import "github.com/nuulabhq/goforest"
func main(){forest.New([]*forest.Module{})}`}); err != nil {
				t.Fatal(err)
			}
			before := generationSnapshot(t, ".")
			for _, opts := range [][]string{{"--dry-run"}, nil} {
				out, err := testCLI(t, append([]string{"g", "module", "cabins"}, opts...)...)
				if err == nil || strings.Contains(out+err.Error(), "private-value") || !maps.Equal(before, generationSnapshot(t, ".")) {
					t.Fatal(out, err)
				}
			}
		})
	}
}
