package security

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestSourceRules(t *testing.T) {
	for _, tc := range []struct{ file, text, status, code string }{
		{"db.sql", "COPY records TO '/tmp/example';", Block, "sql.privileged"},
		{"db.sql", "DROP TABLE other;", Review, "sql.destructive"},
		{"lib/index.mts", "import {spawn} from 'node:child_process'", Block, "js.execute"},
		{"src/App.tsx", "const f = fetch", Review, "js.network"},
		{"binding.gyp", "{}", Block, "source.native"},
		{"build.s", "", Block, "source.native"},
		{"README.md", "example\n\u202e", Block, "source.bidi"},
		{"lib/test.py", "# source", Review, "source.unknown"},
		{"entry.go", "package p\nimport _ \"example.com/client\"", Review, "go.external"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			r := Scan(map[string]string{tc.file: tc.text})
			if r.Status != tc.status || len(r.Findings) == 0 || r.Findings[0].Code != tc.code || r.Enforce(true) == nil || (r.Enforce(false) != nil) != (tc.status == Block) {
				t.Fatalf("%#v", r)
			}
		})
	}
	if (Report{}).Enforce(false) == nil || Scan(nil).Enforce(false) == nil {
		t.Fatal("empty scan accepted")
	}
}
func TestSourceLimitsAndRedaction(t *testing.T) {
	marker := "ghp_" + strings.Repeat("A", 37)
	r := Scan(map[string]string{"README.md": "intro\n" + marker, marker + ".md": "test"})
	raw, _ := json.Marshal(r)
	if r.Status != Block || strings.Contains(string(raw), marker) || r.Findings[0].Line != 2 {
		t.Fatal(string(raw))
	}
	files := map[string]string{}
	for i := range 120 {
		files[fmt.Sprintf("%03d.ts", i)] = "fetch"
	}
	r = Scan(files)
	if r.Status != Block || len(r.Findings) != 100 || r.Findings[99].Code != "scan.limit" || !reflect.DeepEqual(r, Scan(files)) {
		t.Fatal("scan truncation or ordering")
	}
}
