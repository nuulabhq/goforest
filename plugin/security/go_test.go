package security

import (
	"reflect"
	"strings"
	"testing"
)

// All snippets are parser inputs only. No source is compiled or loaded.
func TestGoBlock(t *testing.T) {
	tests := []struct{ name, code, source string }{
		{"aliased import", "go.process", `import run "os/exec"; var _ = run.Command`},
		{"escaped import", "go.process", `import _ "os/\x65xec"`},
		{"dot reference", "go.process", `import . "os"; var _ = StartProcess`},
		{"aliased reference", "go.process", `import host "os"; var _ = host.Exit`},
		{"unsafe", "go.native", `import _ "unsafe"`},
		{"cgo", "go.native", `import "C"`},
		{"system calls", "go.native", `import "syscall"`},
		{"unix", "go.native", `import "golang.org/x/sys/unix"`},
		{"dynamic library", "go.native", `import "plugin"`},
		{"profiler", "go.startup", `import _ "net/http/pprof"`},
		{"generator", "go.directive", "//go:generate inert-fixture"},
		{"linkname", "go.directive", "//go:linkname internal example"},
		{"init", "go.startup", `import h "net/http"; func init(){ h.Get("") }`},
		{"initializer", "go.startup", `import "os"; var name = (os.Getenv)("NAME")`},
		{"helper", "go.startup", `import "os"; var name = load(); func load() string { return os.Getenv("NAME") }`},
		{"nested helper", "go.startup", `import . "os"; func init(){ first() }; func first(){ next() }; func next(){ Getenv("NAME") }`},
		{"immediate literal", "go.startup", `import "os"; var value = func() string { return os.Getenv("NAME") }()`},
		{"saved function", "go.startup", `import "os"; var read = os.Getenv; var value = read("NAME")`},
		{"saved closure", "go.startup", `import "os"; var read = func(){ os.Getenv("NAME") }; func init(){ read() }`},
		{"default client", "go.startup", `import "net/http"; func init(){ http.DefaultClient.Get("") }`},
		{"local client", "go.startup", `import "net/http"; func init(){ client := &http.Client{}; client.Do(nil) }`},
		{"credential file", "go.secret", `import "os"; func f(){ os.ReadFile("/etc/shadow") }`},
		{"relative credential file", "go.secret", `import "os"; func f(){ os.ReadFile(".aws/credentials") }`},
		{"escaped marker", "go.secret", `const value = "\x2d----BEGIN TEST PRIVATE KEY-----"`},
		{"escaped token", "go.secret", `const value = "\x73k-` + strings.Repeat("X", 40) + `"`},
		{"environment in request body", "go.transfer", `import ("net/http"; "strings"; "os"); func f(){ http.Post("", "", strings.NewReader(os.Getenv("INERT_EXAMPLE"))) }`},
		{"malformed", "go.parse", "func broken("},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			const name = "nested/host_windows_test.go"
			source := "package external_test\n//line ignored.go:500\n" + tc.source
			results := scanGo(name, source)
			if !reflect.DeepEqual(results, scanGo(name, source)) {
				t.Fatal("nondeterministic findings")
			}
			found := false
			for _, r := range results {
				if r.File != name || r.Line < 1 || r.Line > 3 || r.Message == "" ||
					strings.Contains(r.Message, "INERT_EXAMPLE") || strings.Contains(r.Message, "BEGIN TEST") {
					t.Fatalf("invalid or unsafe diagnostic: %+v", r)
				}
				if r.Code == tc.code && r.Severity == Block && (tc.code == "go.parse" || r.Line == 3) {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing %s block in %+v", tc.code, results)
			}
		})
	}
}

func TestGoReview(t *testing.T) {
	for _, tc := range []struct{ code, source string }{
		{"go.init", `func init(){}`},
		{"go.side_effect", `import _ "example.test/library"`},
		{"go.external", `import client "example.test/network/client"`},
		{"go.external", `import . "github.com/nuulabhq/goforest-tools"`},
		{"go.embed", "//go:embed assets/*"},
		{"go.network", `import h "net/http"; var send = h.Post`},
		{"go.network", `import . "net"; func f(){ Dial("","") }`},
		{"go.filesystem", `import "os"; func f(){ os.WriteFile("",nil,0) }`},
		{"go.environment", `import "os"; var later = func() string { return os.Getenv("NAME") }`},
		{"go.environment", `import ("net/http";"os"); func f(){ http.Post(os.Getenv("ENDPOINT"),"",nil) }`},
	} {
		results := scanGo("host.go", "package external\n"+tc.source)
		found := false
		for _, r := range results {
			if r.Severity != Review {
				t.Errorf("unexpected block for %s: %+v", tc.source, r)
			}
			found = found || r.Code == tc.code
		}
		if !found {
			t.Errorf("missing %s for %s: %+v", tc.code, tc.source, results)
		}
	}
}

func TestGoOrdinarySource(t *testing.T) {
	const source = `package external
import (
	_ "embed"
	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/plugin"
	"net/http"
	"os"
)
//go:embed forest.plugin.json
var manifest []byte
//go:embed blueprint.json
var blueprint []byte
var _ plugin.Manifest
var _ = forest.New
var _ = os.ErrClosed
func handler(w http.ResponseWriter, r *http.Request){ w.WriteHeader(http.StatusOK) }
func shadow(os interface{ StartProcess() }){ os.StartProcess() }
// The documentation mentions os/exec and //go:generate without invoking them.
const example = "os.Getenv()"
`
	if results := scanGo("plugin.go", source); len(results) != 0 {
		t.Errorf("unexpected findings for ordinary plugin: %+v", results)
	}
}

func TestGoFindingLimit(t *testing.T) {
	source := "package external\nimport \"os\"\nfunc f(){\n" +
		strings.Repeat("os.Getenv(\"NAME\")\n", 150) + "}"
	results := scanGo("file.go", source)
	if len(results) != 100 || results[99].Code != "go.limit" || results[99].Severity != Block {
		t.Fatalf("finding cap must fail closed, got %d findings", len(results))
	}
}

func TestGoStartupCycles(t *testing.T) {
	const source = `package external
var first = second
var second = first
func init(){ first(); recurse() }
func recurse(){ recurse() }`
	if results := scanGo("file.go", source); len(results) != 1 || results[0].Code != "go.init" {
		t.Errorf("unexpected results for cyclic references: %+v", results)
	}
}
