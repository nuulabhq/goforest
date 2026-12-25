package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
)

func TestInspectMultiPackageService(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("GOWORK", "off")
	if err := writeNewFiles(".", map[string]string{
		"go.mod": doctorManifest,
		"go.sum": "",
		"main.go": `package main
import f "github.com/nuulabhq/goforest"
func makeApp() {
 app := f.New(nil, f.WithGlobalPrefix("/v1"))
 r := app.Router()
 r.GET("/orders/:id", wrap(s.Order))
 mountFeature(s, r.Group("/orders"))
}
`,
		"feature.go": `package main
import "github.com/nuulabhq/goforest"
func mountFeature(s *Service, r *forest.Router) {
//line outside:999
 r.Add("get", "/{order}", wrap(s.Get))
 r.POST("/returns", wrap(func() { println("private-value") }))
}
`,
		"internal/shop/store.go": `package shop
import ("database/sql"; _ "modernc.org/sqlite")
func open() { sql.Open("sqlite", "private-value") }
`,
		"internal/team/team.go":         "package team",
		"internal/shop/store_test.go":   "package shop\nimport _ \"github.com/go-sql-driver/mysql\"",
		"internal/hidden/debug_test.go": "package hidden",
		"internal/nested/go.mod":        "module nested",
		"internal/nested/s.go":          "package nested",
		"internal/invalid name/s.go":    "package invalid",
	}); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "other.go"), []byte("package other"), 0600); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(other, filepath.Join(dir, "internal", "linked"))
	raw, err := testCLI(t, "context", "--json")
	if err != nil || strings.Contains(raw, "private-value") {
		t.Fatal(raw, err)
	}
	var info projectContext
	if err := json.Unmarshal([]byte(raw), &info); err != nil || !slices.Equal(info.InternalPackages, []string{"internal/shop", "internal/team"}) || !slices.Equal(info.Features, []string{"database/sql", "http", "sqlite"}) || !slices.Contains(info.Files, "feature.go") || info.Truncated {
		t.Fatal(raw, err)
	}
	srv, err := (&cliServer{root: dir, readOnly: true}).server()
	if err != nil {
		t.Fatal(err)
	}
	tc, err := mcp.NewTestClient(t.Context(), srv)
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	var fromMCP projectContext
	if err := tc.CallToolJSON(t.Context(), "forest_context", projectInput{}, &fromMCP); err != nil || !slices.Equal(fromMCP.InternalPackages, info.InternalPackages) || !slices.Equal(fromMCP.Features, info.Features) {
		t.Fatal(fromMCP, err)
	}
	raw, err = testCLI(t, "routes", "--json")
	if err != nil || strings.Contains(raw, "private-value") {
		t.Fatal(raw, err)
	}
	response, err := routeResponse(cliOutput{Output: raw})
	want := []discoveredRoute{
		{Method: "GET", Path: "/orders/:id", Handler: "wrap(s.Order)", File: "main.go", Line: 6},
		{Method: "POST", Path: "/returns", Handler: "wrap(func)", File: "feature.go", Line: 6},
		{Method: "GET", Path: "/{order}", Handler: "wrap(s.Get)", File: "feature.go", Line: 5},
	}
	if err != nil || !slices.Equal(response.Routes, want) || !strings.Contains(response.Output, "wrap(s.Order)") {
		t.Fatal(raw, response, err)
	}
	result := doctorCLI(t)
	doctorCodes(t, result, "route.collision")
	if result.FilesChecked != 4 || result.Diagnostics[0].File != "feature.go" || result.Diagnostics[0].Line != 5 {
		t.Fatal(result)
	}
	// Unmounted helpers and routes mounted at a different prefix can't collide.
	doctorWrite(t, "main.go", `package main
import "github.com/nuulabhq/goforest"
func app(){
 r:=forest.New(nil).Router()
 r.GET("/orders/:id", wrap(s.Order))
 mountFeature(s,r.Group("/other"))
}
func unused(r *forest.Router){r.GET("/orders/{id}",wrap(s.Other))}
`)
	doctorCodes(t, doctorCLI(t))
}

func TestRouteResponseBounded(t *testing.T) {
	const partial = `[{"method":"GET","path":"/","file":"main.go","line":1},{"path":"`
	response, err := routeResponse(cliOutput{Output: partial, Truncated: true})
	if err != nil || len(response.Routes) != 1 || !response.Truncated || response.Routes[0].Path != "/" {
		t.Fatal(response, err)
	}
	if _, err := routeResponse(cliOutput{Output: partial}); err == nil {
		t.Fatal("silently accepted malformed route data")
	}
	t.Chdir(t.TempDir())
	raw, err := testCLI(t, "routes", "--json")
	if err != nil || strings.TrimSpace(raw) != "[]" {
		t.Fatal(raw, err)
	}
}
