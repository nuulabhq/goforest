package security

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestMetadataLifecycle(t *testing.T) {
	for _, hook := range []string{"preinstall", "install", "postinstall", "prepublish", "preprepare", "prepare", "postprepare", "prepack", "postpack", "dependencies"} {
		t.Run(hook, func(t *testing.T) {
			text := fmt.Sprintf(`{"scripts":{%q:"example"}, "Scripts":{%q:""}}`, hook, hook)
			r := Scan(map[string]string{"package.json": text})
			if len(r.Findings) != 1 || r.Findings[0].Code != "npm.lifecycle" || r.Status != Block {
				t.Fatal(r)
			}
		})
	}
	r := Scan(map[string]string{"package-lock.json": `{"packages":{"node_modules/a":{"version":"1.0.0","hasInstallScript":true,"HasInstallScript":false}}}`})
	if len(r.Findings) != 1 || r.Findings[0].Code != "npm.lifecycle" || r.Status != Block {
		t.Fatal(r)
	}
}

func TestMetadataExactFields(t *testing.T) {
	const file = "web/package.json"
	r := Scan(map[string]string{file: `{
		"Scripts":{"install":"ignored"}, "scripts":{"test":"example"},
		"files":["dist","lib"], "workspaces":[{"name":"example"}],
		"dependencies":{"trail":"1.0.0"}, "Dependencies":{"trail":"9.0.0"},
		"devDependencies":{"dev":"2.0.0"}, "optionalDependencies":{"optional":"3.0.0"},
		"peerDependencies":{"@forest/peer":"4.0.0"}
	}`})
	want := []Dependency{
		{"npm", "trail", "1.0.0", file},
		{"npm", "dev", "2.0.0", file},
		{"npm", "optional", "3.0.0", file},
		{"npm", "@forest/peer", "4.0.0", file},
	}
	if r.Status != Pass || !slices.Equal(r.Dependencies, want) {
		t.Fatal(r)
	}
}

func TestMetadataRejectsAmbiguity(t *testing.T) {
	for _, text := range []string{
		`{"scripts":{"install":"example"},"scripts":{}}`,
		`{"scripts":{"preinstall":"example","pre\u0069nstall":""}}`,
		`{"dependencies":{"a":"1.0.0","a":"2.0.0"}}`,
		`{"scripts":null}`, `{"peerDependencies":[]}`, `{"scripts":{"postinstall":123}}`,
		`{} {}`, `{"scripts":{}`, strings.Repeat("[", 130) + strings.Repeat("]", 130),
	} {
		r := Scan(map[string]string{"package.json": text})
		if r.Status != Block || len(r.Findings) != 1 || r.Findings[0].Code != "metadata.invalid" {
			t.Fatalf("accepted %s: %+v", text, r)
		}
	}
	for _, text := range []string{
		`{"packages":{},"packages":{}}`,
		`{"packages":{"node_modules/a":{"hasInstallScript":true,"hasInstallScript":false}}}`,
		`{"packages":{"node_modules/a":{"version":1}}}`,
		`{"packages":{"node_modules/a":{"link":null}}}`,
		`{"Packages":{}}`,
	} {
		if r := Scan(map[string]string{"package-lock.json": text}); r.Status != Block {
			t.Fatalf("accepted %s: %+v", text, r)
		}
	}
}

func TestMetadataLockLocations(t *testing.T) {
	const file = "web/npm-shrinkwrap.json"
	r := Scan(map[string]string{file: `{"packages":{
		"": {"name":"root","version":"0.0.1"},
		"node_modules/@scope/a":{"version":"1.0.0"},
		"node_modules/@scope/a/node_modules/@other/b":{"version":"1.2.3"},
		"node_modules/alias":{"name":"original","version":"2.0.0"},
		"node_modules/local":{"link":true,"resolved":"packages/workspace"},
		"node_modules/file":{"resolved":"file:../example","version":"1.0.0"}
	}}`})
	want := []Dependency{
		{"npm", "@scope/a", "1.0.0", file},
		{"npm", "@other/b", "1.2.3", file},
		{"npm", "original", "2.0.0", file},
	}
	if r.Status != Review || len(r.Findings) != 1 || r.Findings[0].Code != "npm.link" || !slices.Equal(r.Dependencies, want) {
		t.Fatal(r)
	}
}

func TestMetadataFindingBudgets(t *testing.T) {
	var deps strings.Builder
	for i := range 200 {
		fmt.Fprintf(&deps, `"dep%d":"^1.0.0",`, i)
	}
	doc := `{"dependencies":{` + deps.String() + `"local":"workspace:*","registry":"1.0.0"}}`
	r := Scan(map[string]string{"a/package.json": doc, "b/package.json": doc})
	if r.Status != Review || len(r.Findings) != 4 || len(r.Dependencies) != 2 {
		t.Fatal(r)
	}
	for i, code := range []string{"npm.unresolved", "npm.link", "npm.unresolved", "npm.link"} {
		if r.Findings[i].Code != code {
			t.Fatal(r.Findings)
		}
	}
	deps.Reset()
	for i := range maxDependencies {
		fmt.Fprintf(&deps, `"dep%d":"1.0.0",`, i)
	}
	r = Scan(map[string]string{"package.json": `{"dependencies":{` + deps.String() + `"extra":"1.0.0"}}`})
	if r.Status != Block || len(r.Dependencies) != maxDependencies || len(r.Findings) != 1 || r.Findings[0].Code != "dependency.limit" {
		t.Fatalf("inventory length %d, findings %+v", len(r.Dependencies), r.Findings)
	}
}

func TestMetadataCredentialRedaction(t *testing.T) {
	token := "ghp_" + strings.Repeat("Z", 36)
	escaped := `gh\u0070_` + strings.Repeat("Z", 36)
	for _, files := range []map[string]string{
		{"package.json": `{"dependencies":{"` + escaped + `":"1.0.0"}}`},
		{"package.json": `{"dependencies":{"test":"1.0.0-` + token + `"}}`},
		{"package-lock.json": `{"packages":{"node_modules/` + escaped + `":{"version":"1.2.3"}}}`},
		{"go.mod": "module example.org/host\nrequire example.org/" + token + " v1.0.0\n"},
		{token + "/package.json": `{"peerDependencies":{"test":"1.0.0"}}`},
	} {
		r := Scan(files)
		data, err := json.Marshal(r)
		if err != nil || r.Status != Block || len(r.Dependencies) != 0 || strings.Contains(string(data), token) {
			t.Fatal("credential was not blocked and redacted")
		}
	}
}
