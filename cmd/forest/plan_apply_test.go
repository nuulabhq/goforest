package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestApplyExactPlan(t *testing.T) {
	t.Chdir(t.TempDir())
	run := func(input string, ok bool, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		cmd := newRootCmd()
		cmd.SetArgs(append([]string{"plan", "--json"}, args...))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetIn(strings.NewReader(input))
		if err := cmd.ExecuteContext(t.Context()); (err == nil) != ok {
			t.Fatalf("%q: %v %s", args, err, out.String())
		}
		return out.String()
	}
	for i, task := range []string{"Track customers and orders", "Add discounts"} {
		preview := run("", true, task, "--dry-run")
		var item struct{ Digest string }
		if err := json.Unmarshal([]byte(preview), &item); err != nil || len(item.Digest) != 64 {
			t.Fatal(err, preview)
		}
		apply := func(raw, digest string, ok bool) { t.Helper(); run(raw, ok, "apply", "--digest", digest) }
		apply(preview, strings.Repeat("0", 64), false)
		apply(strings.ReplaceAll(preview, "Customer", "Altered"), item.Digest, false)
		apply(preview+"{}", item.Digest, false)
		if i > 0 {
			prev, err := os.ReadFile("forest.yaml")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile("forest.yaml", append(prev, []byte("\n# edited\n")...), 0600); err != nil {
				t.Fatal(err)
			}
			apply(preview, item.Digest, false)
			if err := os.WriteFile("forest.yaml", prev, 0600); err != nil {
				t.Fatal(err)
			}
		}
		apply(preview, item.Digest, true)
		apply(preview, item.Digest, false)
		if text := run("", true, "show"); !strings.Contains(text, `"saved":"forest.yaml"`) {
			t.Fatal(text)
		}
	}
}

func TestBlueprintVerificationReportsCompilationOnly(t *testing.T) {
	root := t.TempDir()
	if err := writeNewFiles(root, map[string]string{"go.mod": "module example.org/empty\n\ngo 1.26.0\n", "main.go": "package main;func main(){}"}); err != nil {
		t.Fatal(err)
	}
	result, err := checkBlueprint(t.Context(), root, false, false)
	if err != nil || result.Verification != "compiled_only" || result.Passed != 0 {
		t.Fatal(result, err)
	}
}
