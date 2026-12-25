package apicatalog

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPublicCatalog(t *testing.T) {
	src := map[string][]byte{
		"api.go": []byte(`package forest

// New creates the forest.
//line /private/source.go:985
func New[T any](value T) T { panic("must not run") }

type Tree struct {
	Name string
	private string
}

func (t *Tree) Grow() {}
func (t *Tree) hidden() {}
const (
 Small = iota
 Large
)
`),
		"api_test.go": []byte(`package forest_test
import (
	"test"
	app "github.com/nuulabhq/goforest"
)

func TestCall(t *test.T) {
	app.New[int](7)
}
`),
		"mcp/toolhub/hub.go": []byte("package toolhub\ntype Tool struct{}\n"),
		"internal/hidden.go": []byte("invalid"),
		"cmd/hidden.go":      []byte("invalid"),
		"ai/internal/foo.go": []byte("invalid"),
		"examples/hello.go":  []byte("invalid"),
		"docs/fake.go":       []byte("invalid"),
		"testdata/input.go":  []byte("invalid"),
		"data.txt":           []byte("invalid"),
	}
	pkgs, err := Build(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 2 || pkgs[0].Meta.Key != "forest" || pkgs[0].Meta.Path != Module || pkgs[0].Meta.Count != 5 ||
		pkgs[1].Meta.Key != "mcp/toolhub" || pkgs[1].Meta.Path != Module+"/mcp/toolhub" {
		t.Fatal(pkgs)
	}
	root := pkgs[0]
	if len(root.Tests) != 1 || root.Tests[0].Name != "TestCall" {
		t.Fatal(root.Tests)
	}
	decls := map[string]Symbol{}
	for _, s := range root.Symbols {
		decls[s.ID] = s
	}
	newFn := decls["New"]
	if newFn.Code != "func New[T any](value T) T" || newFn.Source != "api.go#L5" || newFn.Use == nil || newFn.Use.Code != "app.New[int](7)" || newFn.Use.File != "api_test.go#L8" {
		t.Fatal(newFn)
	}
	if decls["Tree.Grow"].Kind != "method" || !strings.Contains(decls["Large"].Code, "iota") {
		t.Fatal(decls)
	}
	raw, _ := json.Marshal(pkgs)
	for _, s := range []string{"must not run", "hidden", "private"} {
		if strings.Contains(string(raw), s) {
			t.Errorf("exported %q in public index", s)
		}
	}
}

func TestInvalidCatalogSource(t *testing.T) {
	if _, err := Build(map[string][]byte{"broken.go": []byte("package broken\nfunc bad( {")}); err == nil {
		t.Fatal("expected parse error")
	}
}
