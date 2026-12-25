package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func runStarter(t *testing.T, input string, args ...string) error {
	t.Helper()
	cmd := newRootCmd()
	var output bytes.Buffer
	cmd.SetArgs(append([]string{"new"}, args...))
	cmd.SetIn(strings.NewReader(input))
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	err := cmd.Execute()
	t.Log(output.String())
	return err
}

func checkStarterFile(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), want) {
		t.Errorf("%s is missing %q", path, want)
	}
}

func TestStarterAPI(t *testing.T) {
	for _, tc := range []struct {
		name, answers, module, port string
		args                        []string
	}{
		{"defaults", "\nmy-api\n\n\n\n\n\n\n\n", "my-api", "8080", nil},
		{"custom", "api\nmy-api\nexample.org/rangers\n9091\n\n\n\n\nyes\n", "example.org/rangers", "9091", nil},
		{"module flag", "1\nmy-api\n9092\n\n\n\n\ny\n", "example.org/team", "9092", []string{"--module", "example.org/team"}},
		{"retry invalid answers", "x\n1\n../dir\nmy-api\n../pkg\nexample.org/good\n0\n65536\nabc\n8081\n\n\n\n\nmaybe\ny\n", "example.org/good", "8081", nil},
		{"name only", "", "my-api", "8080", []string{"my-api"}},
		{"positional", "", "example.org/team", "8080", []string{"my-api", "--module", "example.org/team"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if err := runStarter(t, tc.answers, tc.args...); err != nil {
				t.Fatal(err)
			}
			checkStarterFile(t, "my-api/go.mod", "module "+tc.module+"\n")
			checkStarterFile(t, "my-api/main.go", tc.module+"/modules/greeting")
			checkStarterFile(t, "my-api/main.go", `addr := ":`+tc.port+`"`)
			checkStarterFile(t, "my-api/.env.example", "PORT="+tc.port+"\n")
		})
	}
}

func TestStarterInvalidArguments(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, args := range [][]string{{"one", "two"}, {"--module", "bad path"}, {"--module", "github.com/nuulabhq/goforest"}} {
		if err := runStarter(t, "\nmy-api\n8080\ny\n", args...); err == nil {
			t.Errorf("accepted invalid arguments %q", args)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("invalid arguments wrote files: %v, %v", entries, err)
	}
}

func TestStarterMCP(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := runStarter(t, "mcp\nBad Name\nweather\nexample.org/team/weather\nyes\n"); err != nil {
		t.Fatal(err)
	}
	checkStarterFile(t, "weather/go.mod", "module example.org/team/weather\n")
	checkStarterFile(t, "weather/tools_test.go", "func Test")
}

func TestStarterAbortedBeforeCreation(t *testing.T) {
	for _, tc := range []struct {
		name, answers string
		wantErr       bool
	}{
		{"cancelled", "api\nmy-api\n\n\n\n\n\n\nno\n", false},
		{"EOF before confirmation", "api\nmy-api\n\n\n\n\n\n\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if err := runStarter(t, tc.answers); (err != nil) != tc.wantErr {
				t.Errorf("error = %v, want error = %v", err, tc.wantErr)
			}
			if _, err := os.Lstat("my-api"); !os.IsNotExist(err) {
				t.Fatalf("expected no project directory, got %v", err)
			}
		})
	}
}

func TestStarterProtectsExistingFiles(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("my-api", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("my-api/main.go", []byte("// keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runStarter(t, "api\nmy-api\nfresh-api\n\n\n\n\n\n\nyes\n"); err != nil {
		t.Fatal(err)
	}
	checkStarterFile(t, "fresh-api/go.mod", "module fresh-api\n")
	checkStarterFile(t, "my-api/main.go", "// keep me\n")
	if entries, err := os.ReadDir("my-api"); err != nil || len(entries) != 1 {
		t.Fatalf("expected only the original file, got %v, %v", entries, err)
	}
}

func TestMinimalWizard(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := runStarter(t, "3\nhello\n\n7071\ny\n"); err != nil {
		t.Fatal(err)
	}
	checkStarterFile(t, "hello/main.go", "func newRouter() http.Handler")
	checkStarterFile(t, "hello/main.go", "7071")
	checkStarterFile(t, "hello/main_test.go", "httptest.NewRecorder")
	if err := runStarter(t, "", "mixed", "--starter", "minimal", "--auth", "jwt"); err == nil {
		t.Fatal("silently ignored auth")
	}
}
