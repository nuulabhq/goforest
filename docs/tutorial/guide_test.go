package main

import (
	"os"
	"strings"
	"testing"
)

// Keep the copyable files in Learn in sync with the app exercised by the tests.
func TestLearnGuide(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(data), "\r\n", "\n")
	}
	guide := read("../content/17-learn.md")
	checkBlock := func(name, code string) {
		t.Helper()
		if !strings.Contains(guide, "```go\n"+strings.TrimSpace(code)+"\n```") {
			t.Errorf("update the Learn guide's %s example to match docs/tutorial", name)
		}
	}

	// Readers start with a list, insert a registration call, then enable OpenAPI.
	main := read("main.go")
	const register = "addTrailRoutes(app.Router(), trails)"
	const openAPI = `app := forest.New(nil, forest.WithOpenAPI(forest.OpenAPIConfig{Title: "Trail log"}))`
	checkBlock("route registration", register)
	checkBlock("OpenAPI", openAPI)
	main = strings.Replace(main, "\t"+register+"\n", "", 1)
	main = strings.Replace(main, openAPI, "app := forest.New(nil)", 1)
	checkBlock("main.go", main)
	for _, name := range []string{"trails.go", "main_test.go", "mount_test.go"} {
		checkBlock(name, read(name))
	}
}
