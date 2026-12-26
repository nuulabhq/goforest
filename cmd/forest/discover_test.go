package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
)

func TestDiscoverMinimalPreviewAndRegistration(t *testing.T) {
	t.Setenv("GOWORK", "off")
	dir := t.TempDir()
	t.Chdir(dir)
	if err := runStarter(t, "", "woods", "--starter", "minimal", "--module", "example.org/woods"); err != nil {
		t.Fatal(err)
	}
	t.Chdir("woods")
	main, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll("internal/shop", 0755); err != nil {
		t.Fatal(err)
	}
	t.Chdir("internal/shop")
	out, err := testCLI(t, "discover", "--resource", "Order", "--tenant", "--json")
	var d discovery
	if err != nil || json.Unmarshal([]byte(out), &d) != nil || d.Kind != "forest" || d.Root != "../.." || d.Plan == nil || d.Plan.Registration != "automatic" || len(d.Plan.Files) != 2 || !strings.Contains(d.Preview, "--tenant") || !strings.HasSuffix(d.Preview, "--dry-run") {
		t.Fatalf("discovery: %s %v", out, err)
	}
	t.Chdir("../..")
	if _, err := os.Stat("modules"); !os.IsNotExist(err) {
		t.Fatal("preview wrote modules")
	}
	if current, err := os.ReadFile("main.go"); err != nil || string(current) != string(main) {
		t.Fatal("preview changed main.go")
	}
	args := strings.Fields(d.Preview)
	if out, err := testCLI(t, args[1:len(args)-1]...); err != nil || !strings.Contains(out, "REGISTER main.go") {
		t.Fatal(out, err)
	}
	checkStarterFile(t, "main.go", "forest.New([]*forest.Module{order.Module()})")
	if _, err := testCLI(t, "discover", "--resource", "Order"); err == nil {
		t.Fatal("second preview failed to detect collision")
	}
	for _, name := range []string{"../Order", "A;echo", "--help", "A B", "type"} {
		if _, err := testCLI(t, "discover", "--resource", name); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
}

func TestDiscoverWorkspaceBoundaries(t *testing.T) {
	t.Setenv("GOWORK", "off")
	dir := t.TempDir()
	t.Chdir(dir)
	if err := writeNewFiles(".", map[string]string{
		"go.mod":   "module example.org/private\nrequire github.com/nuulabhq/goforest v0.6.1\nreplace github.com/nuulabhq/goforest => ../private-value\n",
		"app/.git": "gitdir: private-value", "app/.env": "private-value",
	}); err != nil {
		t.Fatal(err)
	}
	out, err := testCLI(t, "discover", "--json")
	if err != nil || strings.Contains(out, "private") || !strings.Contains(out, `"verify_version":true`) {
		t.Fatal(out, err)
	}
	t.Chdir("app")
	out, err = testCLI(t, "discover", "--json")
	if err != nil || !strings.Contains(out, `"kind":"new"`) || strings.Contains(out, "private") {
		t.Fatal(out, err)
	}
	if err := os.Remove(".git"); err != nil {
		t.Fatal(err)
	}
	srv, err := (&cliServer{root: ".", profile: "task", readOnly: true}).server()
	if err != nil {
		t.Fatal(err)
	}
	tc, err := mcp.NewTestClient(t.Context(), srv)
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	r, err := tc.ReadResource(t.Context(), "forest://discover")
	if err != nil || len(r.Contents) != 1 {
		t.Fatal(r, err)
	}
	var d discovery
	if err := json.Unmarshal([]byte(r.Contents[0].Text), &d); err != nil || d.Kind != "new" || d.Declared != "" || d.Root != "." {
		t.Fatalf("resource escaped workspace: %+v %v", d, err)
	}
	if err := os.Symlink(filepath.Join(dir, "go.mod"), "go.mod"); err == nil {
		if _, err := testCLI(t, "discover"); err == nil {
			t.Fatal("followed symlink")
		}
		if _, err := tc.ReadResource(t.Context(), "forest://discover"); err == nil {
			t.Fatal("resource followed symlink")
		}
	}
}

func TestDiscoverRouterAndVersion(t *testing.T) {
	t.Setenv("GOWORK", "off")
	dir := t.TempDir()
	t.Chdir(dir)
	for _, tc := range []struct {
		manifest, kind, routers string
		preview                 bool
	}{
		{"module " + frameworkPath, "framework", "", false},
		{"module example.org/demo\nrequire " + frameworkPath + " v0.5.0", "forest", "forest", false},
		{"module example.org/demo\nrequire " + frameworkPath + " v0.6.1", "forest", "forest", true},
		{"module example.org/demo\nrequire github.com/gin-gonic/gin v1.12.0\nrequire github.com/go-chi/chi/v5 v5.5.0\nrequire github.com/gofiber/fiber/v3 v3.8.0 // indirect", "go", "chi,gin", false},
	} {
		if err := os.WriteFile("go.mod", []byte(tc.manifest+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		d, err := discover(".", "", false)
		if err != nil || d.Kind != tc.kind || strings.Join(d.Routers, ",") != tc.routers || (d.Preview != "") != tc.preview {
			t.Errorf("%s: %+v %v", tc.manifest, d, err)
		}
	}
	if err := os.WriteFile("go.mod", []byte("private-value"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := discover(".", "", false); err == nil || strings.Contains(err.Error(), "private-value") {
		t.Fatal("bad manifest exposed")
	}
}

func TestRegisterMinimalAndCustomRoots(t *testing.T) {
	mod := []byte("module example.org/shop\n")
	prefix := `package main
import f "github.com/nuulabhq/goforest"
func main(){ `
	for _, body := range []string{"f.New(custom)", "f.New(nil);f.New(custom)", "f.New(nil);f.New([]*f.Module{})", "f:=other;f.New(nil)", "nil:=custom; f.New(nil)"} {
		if _, err := registrationEdit(mod, []byte(prefix+body+"}"), "modules/order", "order"); err == nil {
			t.Errorf("rewrote ambiguous %s", body)
		}
	}
	first, err := registrationEdit(mod, []byte(prefix+"f.New(/* empty */ nil,f.WithHealthCheck(false))}"), "modules/order", "order")
	if err != nil || !strings.Contains(string(first), "/* empty */ []*f.Module{order.Module()}") || !strings.Contains(string(first), "f.WithHealthCheck(false)") {
		t.Fatal(string(first), err)
	}
	if second, err := registrationEdit(mod, first, "modules/order", "order"); err != nil || second != nil {
		t.Fatal("not idempotent", string(second), err)
	}
}
