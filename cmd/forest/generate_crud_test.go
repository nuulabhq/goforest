package main

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerateResource(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	t.Setenv("GOWORK", "off")
	if _, err := testCLI(t, "new", "shop", "--module", "example.org/shop"); err != nil {
		t.Fatal(err)
	}
	t.Chdir("shop")
	if output, err := exec.Command("go", "mod", "edit", "-replace="+frameworkPath+"="+repo).CombinedOutput(); err != nil {
		t.Fatal(string(output), err)
	}
	// Every combination of the three HTTP switches gets its own generated
	// regression suite. All modules share an app to catch registration conflicts.
	for mask := range 8 {
		args := []string{"generate", "resource", fmt.Sprintf("Order%d", mask), "--tests"}
		for bit, option := range []string{"--tenant", "--pagination", "--validation"} {
			if mask&(1<<bit) != 0 {
				args = append(args, option)
			}
		}
		before := generationSnapshot(t, ".")
		dry, err := testCLI(t, append(args, "--dry-run")...)
		if err != nil || !strings.Contains(dry, "WOULD REGISTER main.go") || strings.Count(dry, "WOULD CREATE") != 2 || !maps.Equal(before, generationSnapshot(t, ".")) {
			t.Fatal(dry, err)
		}
		if strings.Contains(dry, "WithTenant") != (mask&1 != 0) {
			t.Fatal(dry)
		}
		got, err := testCLI(t, args...)
		if err != nil || got != strings.ReplaceAll(dry, "WOULD ", "") {
			t.Fatal(got, err)
		}
		file := fmt.Sprintf("modules/order%d/order%d_resource.go", mask, mask)
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for bit, pattern := range []string{"forest.TenantResource(", "forest.Paginate(", `validate:"required,max=120"`} {
			if strings.Contains(string(data), pattern) != (mask&(1<<bit) != 0) {
				t.Fatalf("wrong flag handling for %s in %s", pattern, file)
			}
		}
		after := generationSnapshot(t, ".")
		if _, err := testCLI(t, args...); err == nil || !maps.Equal(after, generationSnapshot(t, ".")) {
			t.Fatal("resource generator changed an existing module")
		}
	}
	routes, err := scanProjectRoutes("modules")
	if err != nil || len(routes) != 41 {
		t.Fatalf("%d routes, %v", len(routes), err)
	}
	if out, err := testCLI(t, "g", "resource", "books", "--no-register", "--dir", "internal"); err != nil || strings.Contains(out, "REGISTER") || strings.Contains(out, "_test.go") || !strings.Contains(out, "at /books ") {
		t.Fatal(out, err)
	}
	if testing.Short() {
		return
	}
	if output, err := exec.Command("go", "test", "-mod=mod", "./...").CombinedOutput(); err != nil {
		t.Fatal(string(output), err)
	}
}

func TestResourceGeneratorPreflight(t *testing.T) {
	t.Chdir(t.TempDir())
	latest := strings.Replace(doctorManifest, "v0.5.0", "v0.6.0", 1)
	for _, c := range []struct {
		mod     string
		allowed bool
	}{
		{doctorManifest, false},
		{"module example.org/shop\n", false},
		{latest, true},
		{latest + "replace " + frameworkPath + " => " + frameworkPath + " v0.5.0\n", false},
		{doctorManifest + "replace " + frameworkPath + " v0.4.0 => ../private-value\n", false},
		{doctorManifest + "replace " + frameworkPath + " => ../private-value\n", true},
		{doctorManifest + "replace " + frameworkPath + " => ../private-value\nreplace " + frameworkPath + " v0.5.0 => " + frameworkPath + " v0.4.0\n", false},
	} {
		doctorWrite(t, "go.mod", c.mod)
		before := generationSnapshot(t, ".")
		out, err := testCLI(t, "g", "resource", "Order", "--dry-run")
		if (err == nil) != c.allowed || strings.Contains(fmt.Sprint(out, err), "private-value") || !maps.Equal(before, generationSnapshot(t, ".")) {
			t.Fatal(out, err)
		}
	}
	doctorWrite(t, "go.mod", latest)
	if err := writeNewFiles(".", map[string]string{
		"modules/existing/user.go":             "package existing\ntype ExistingInput struct{}",
		"modules/order/order_resource_test.go": "package order",
	}); err != nil {
		t.Fatal(err)
	}
	before := generationSnapshot(t, ".")
	for _, args := range []string{"module Order --tenant", "service Order --tests", "command list --pagination", "mod Order --validation", "resource Module", "resource WithTenant --tenant", "resource Existing", "resource Order --tests", "resource Order --dir ../outside"} {
		for _, dry := range []string{"", " --dry-run"} {
			if _, err := testCLI(t, append([]string{"g"}, strings.Fields(args+dry)...)...); err == nil || !maps.Equal(before, generationSnapshot(t, ".")) {
				t.Fatal("should have refused", args, dry)
			}
		}
	}
}

func TestResourceRoutesAndDoctor(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GOWORK", "off")
	if err := writeNewFiles(".", map[string]string{
		"go.mod": strings.Replace(doctorManifest, "v0.5.0", "v0.6.0", 1),
		"go.sum": "",
		"main.go": `package main
import f "github.com/nuulabhq/goforest"
func main() {
	app := f.New([]*f.Module{},f.WithGlobalPrefix("/api"))
	r := app.Router()
	r.GET("/tenants/:team/orders/{number}",h.get)
	f.Resource(r, "/meta", f.ResourceHandlers{List: h.list, Delete: nil})
	f.Resource(r, "/computed", handlers)
}`,
	}); err != nil {
		t.Fatal(err)
	}
	if out, err := testCLI(t, "g", "resource", "Order", "--tenant"); err != nil {
		t.Fatal(out, err)
	}
	rows, err := scanProjectRoutes(".")
	if err != nil || len(rows) != 7 || rows[0].Path != "/meta" || rows[0].Handler != "h.list" {
		t.Fatal(rows, err)
	}
	for _, factory := range []string{"order.Module()", "order.WithTenant(verifiedTenant).Guards(authenticate)"} {
		src, err := os.ReadFile("main.go")
		if err != nil {
			t.Fatal(err)
		}
		doctorWrite(t, "main.go", strings.Replace(string(src), "order.Module()", factory, 1))
		r := doctorCLI(t)
		found := false
		for _, d := range r.Diagnostics {
			if d.Code == "module.unregistered" || d.Code == "bootstrap.dynamic" {
				t.Fatal(d)
			}
			found = found || d.Code == "route.collision"
		}
		if !found {
			t.Fatal(factory, r)
		}
	}
}
