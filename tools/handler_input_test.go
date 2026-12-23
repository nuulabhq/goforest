package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func toolByName(t *testing.T, tk *Toolkit, name string) *Tool {
	t.Helper()
	for _, tool := range tk.Tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %q not in toolkit %q", name, tk.Name)
	return nil
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBuilderHandler_MultiParamReceivesWholeObject(t *testing.T) {
	var got string
	tool := Build("multi").
		Param("a", "string", "a").
		Param("b", "string", "b").
		Handler(func(ctx context.Context, input string) (string, error) {
			got = input
			return "ok", nil
		}).Create()
	in := `{"a":"x","b":"y"}`
	if _, err := tool.Execute(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if got != in {
		t.Fatalf("handler got %q, want whole object %q", got, in)
	}
}

func TestBuilderHandler_SingleStringParamUnwrapped(t *testing.T) {
	var got string
	tool := Build("single").
		Param("text", "string", "text").
		Handler(func(ctx context.Context, input string) (string, error) {
			got = input
			return "ok", nil
		}).Create()
	if _, err := tool.Execute(context.Background(), `{"text":"hello"}`); err != nil {
		t.Fatal(err)
	}
	if got != "hello" {
		t.Fatalf("got %q, want hello", got)
	}
	// Raw (non-JSON) input is passed through.
	if _, err := tool.Execute(context.Background(), "plain"); err != nil {
		t.Fatal(err)
	}
	if got != "plain" {
		t.Fatalf("got %q, want plain", got)
	}
}

func TestBuilderHandlerFunc_MapParams(t *testing.T) {
	tool := Build("m").
		Param("a", "string", "a").
		Param("n", "number", "n").
		HandlerFunc(func(ctx context.Context, p map[string]any) (string, error) {
			return p["a"].(string) + "/" + strings.TrimRight(strings.TrimRight(jsonNum(p["n"]), "0"), "."), nil
		}).Create()
	out, err := tool.Execute(context.Background(), `{"a":"x","n":2}`)
	if err != nil {
		t.Fatal(err)
	}
	if out != "x/2" {
		t.Fatalf("got %q", out)
	}
}

func jsonNum(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestQuickTool_ReceivesInputValue(t *testing.T) {
	tool := QuickTool("echo", "echo", func(ctx context.Context, input string) (string, error) {
		return "got:" + input, nil
	})
	out, err := tool.Execute(context.Background(), `{"input":"hi"}`)
	if err != nil {
		t.Fatal(err)
	}
	if out != "got:hi" {
		t.Fatalf("got %q", out)
	}
}

func TestWebToolkit_HTTPPost(t *testing.T) {
	var gotBody, gotCT string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		gotCT = r.Header.Get("Content-Type")
		w.Write([]byte("posted"))
	}))
	defer srv.Close()

	tool := toolByName(t, WebToolkitWithOptions(WebOptions{AllowPrivateNetwork: true}), "http_post")
	out, err := tool.Execute(context.Background(), mustJSON(t, map[string]any{
		"url": srv.URL, "body": `{"k":1}`, "content_type": "application/x-test",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if out != "posted" || gotBody != `{"k":1}` || gotCT != "application/x-test" {
		t.Fatalf("out=%q body=%q ct=%q", out, gotBody, gotCT)
	}
}

func TestWebToolkit_JSONAPI(t *testing.T) {
	var gotMethod string
	var gotData map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		json.NewDecoder(r.Body).Decode(&gotData)
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	tool := toolByName(t, WebToolkitWithOptions(WebOptions{AllowPrivateNetwork: true}), "json_api")
	out, err := tool.Execute(context.Background(), mustJSON(t, map[string]any{
		"method": "PUT", "url": srv.URL, "data": map[string]any{"x": "y"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != "PUT" || gotData["x"] != "y" || !strings.Contains(out, `"ok": true`) {
		t.Fatalf("method=%q data=%v out=%q", gotMethod, gotData, out)
	}
}

func TestWebToolkit_SSRFBlockedByDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("secret"))
	}))
	defer srv.Close()

	tool := toolByName(t, WebToolkit(), "http_get")
	if _, err := tool.Execute(context.Background(), mustJSON(t, map[string]any{"url": srv.URL})); err == nil {
		t.Fatal("expected SSRF protection to block loopback URL by default")
	}
	if _, err := tool.Execute(context.Background(), mustJSON(t, map[string]any{"url": "file:///etc/passwd"})); err == nil {
		t.Fatal("expected SSRF protection to block non-http scheme")
	}
}

func TestWebToolkit_URLEncode(t *testing.T) {
	tool := toolByName(t, WebToolkit(), "url_encode")
	out, err := tool.Execute(context.Background(), `{"action":"encode","text":"a b&c"}`)
	if err != nil {
		t.Fatal(err)
	}
	if out != "a+b%26c" {
		t.Fatalf("encode got %q", out)
	}
	out, err = tool.Execute(context.Background(), `{"action":"decode","text":"a+b%26c"}`)
	if err != nil || out != "a b&c" {
		t.Fatalf("decode got %q err=%v", out, err)
	}
}

func TestDataToolkit_TextTransform(t *testing.T) {
	tool := toolByName(t, DataToolkit(), "text_transform")
	cases := map[string]string{
		`{"operation":"uppercase","text":"abc"}`:                      "ABC",
		`{"operation":"replace","text":"a-b-c","arg":"-","arg2":"+"}`: "a+b+c",
		`{"operation":"split","text":"a,b","arg":","}`:                `["a","b"]`,
	}
	for in, want := range cases {
		out, err := tool.Execute(context.Background(), in)
		if err != nil || out != want {
			t.Errorf("%s: got %q err=%v, want %q", in, out, err, want)
		}
	}
}

func TestDataToolkit_Template(t *testing.T) {
	tool := toolByName(t, DataToolkit(), "template")
	out, err := tool.Execute(context.Background(), `{"template":"Hi {{name}}, {{n}}","variables":{"name":"Ann","n":3}}`)
	if err != nil {
		t.Fatal(err)
	}
	if out != "Hi Ann, 3" {
		t.Fatalf("got %q", out)
	}
}

func TestDataToolkit_JSONParseAndFormat(t *testing.T) {
	parse := toolByName(t, DataToolkit(), "json_parse")
	out, err := parse.Execute(context.Background(), `{"json":"{\"user\":{\"name\":\"Ann\"}}","path":"user.name"}`)
	if err != nil || out != `"Ann"` {
		t.Fatalf("json_parse got %q err=%v", out, err)
	}
	format := toolByName(t, DataToolkit(), "json_format")
	out, err = format.Execute(context.Background(), `{"json":"{\"a\":1}"}`)
	if err != nil || out != "{\n  \"a\": 1\n}" {
		t.Fatalf("json_format got %q err=%v", out, err)
	}
	out, err = format.Execute(context.Background(), `{"json":{"a":1}}`)
	if err != nil || out != "{\n  \"a\": 1\n}" {
		t.Fatalf("json_format (object) got %q err=%v", out, err)
	}
}

func TestMathToolkit_Statistics(t *testing.T) {
	tool := toolByName(t, MathToolkit(), "statistics")
	cases := map[string]string{
		`{"operation":"sum","numbers":[1,2,3]}`:     "6",
		`{"operation":"average","numbers":[1,2,3]}`: "2",
		`{"operation":"max","numbers":[1,9,3]}`:     "9",
		`{"operation":"count","numbers":[1,9,3]}`:   "3",
	}
	for in, want := range cases {
		out, err := tool.Execute(context.Background(), in)
		if err != nil || out != want {
			t.Errorf("%s: got %q err=%v, want %q", in, out, err, want)
		}
	}
}

func TestMathToolkit_Convert(t *testing.T) {
	tool := toolByName(t, MathToolkit(), "convert")
	out, err := tool.Execute(context.Background(), `{"value":100,"from":"celsius","to":"fahrenheit"}`)
	if err != nil || out != "212.00" {
		t.Fatalf("got %q err=%v", out, err)
	}
	out, err = tool.Execute(context.Background(), `{"value":1,"from":"km","to":"meters"}`)
	if err != nil || out != "1000" {
		t.Fatalf("got %q err=%v", out, err)
	}
}

func TestFileToolkit_WriteFile(t *testing.T) {
	dir := t.TempDir()
	tool := toolByName(t, FileToolkit(dir), "write_file")
	path := filepath.Join(dir, "sub", "a.txt")
	if _, err := tool.Execute(context.Background(), mustJSON(t, map[string]any{"path": path, "content": "one"})); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Execute(context.Background(), mustJSON(t, map[string]any{"path": path, "content": "two", "append": true})); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "onetwo" {
		t.Fatalf("file=%q err=%v", b, err)
	}
	// Sandbox still applies.
	if _, err := tool.Execute(context.Background(), mustJSON(t, map[string]any{"path": filepath.Join(t.TempDir(), "x"), "content": "x"})); err == nil {
		t.Fatal("expected write outside allowed dir to fail")
	}
}

func TestFileToolkit_SearchFiles(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\nneedle here\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("needle\n"), 0o644)
	tool := toolByName(t, FileToolkit(dir), "search_files")
	out, err := tool.Execute(context.Background(), mustJSON(t, map[string]any{"path": dir, "query": "needle", "pattern": "*.go"}))
	if err != nil {
		t.Fatal(err)
	}
	var matches []struct {
		File  string `json:"file"`
		Lines []int  `json:"lines"`
	}
	if err := json.Unmarshal([]byte(out), &matches); err != nil {
		t.Fatalf("bad output %q: %v", out, err)
	}
	if len(matches) != 1 || matches[0].File != "a.go" || len(matches[0].Lines) != 1 || matches[0].Lines[0] != 2 {
		t.Fatalf("matches=%+v", matches)
	}
}

func TestFileToolkit_ReadFileAndListDir(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("content"), 0o644)
	read := toolByName(t, FileToolkit(dir), "read_file")
	out, err := read.Execute(context.Background(), mustJSON(t, map[string]any{"path": filepath.Join(dir, "a.txt")}))
	if err != nil || out != "content" {
		t.Fatalf("read got %q err=%v", out, err)
	}
	list := toolByName(t, FileToolkit(dir), "list_directory")
	out, err = list.Execute(context.Background(), mustJSON(t, map[string]any{"path": dir, "pattern": "*.txt"}))
	if err != nil || !strings.Contains(out, "a.txt") {
		t.Fatalf("list got %q err=%v", out, err)
	}
}

func runCmd(t *testing.T, cfg ShellConfig, in map[string]any) (map[string]any, error) {
	t.Helper()
	tool := toolByName(t, ShellToolkit(cfg), "run_command")
	out, err := tool.Execute(context.Background(), mustJSON(t, in))
	if err != nil {
		return nil, err
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("bad output %q", out)
	}
	return res, nil
}

func TestShellToolkit_RunCommandArgs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses echo/pwd")
	}
	res, err := runCmd(t, DefaultShellConfig(), map[string]any{"command": "echo", "args": []string{"hello world", "x;y"}})
	if err != nil {
		t.Fatal(err)
	}
	if res["stdout"] != "hello world x;y\n" {
		t.Fatalf("stdout=%q", res["stdout"])
	}
	// Blocked commands in args to wrappers are still rejected.
	if _, err := runCmd(t, DefaultShellConfig(), map[string]any{"command": "env", "args": []string{"rm", "-rf", "/nonexistent"}}); err == nil {
		t.Fatal("expected env rm to be blocked")
	}
}

func TestShellToolkit_RunCommandWorkingDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses pwd")
	}
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	resolvedBase, _ := filepath.EvalSymlinks(base)

	cfg := DefaultShellConfig()
	cfg.WorkingDir = base

	res, err := runCmd(t, cfg, map[string]any{"command": "pwd", "working_dir": "sub"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := filepath.EvalSymlinks(strings.TrimSpace(res["stdout"].(string)))
	if got != filepath.Join(resolvedBase, "sub") {
		t.Fatalf("pwd=%q want %q", got, filepath.Join(resolvedBase, "sub"))
	}

	// Default is the configured WorkingDir.
	res, err = runCmd(t, cfg, map[string]any{"command": "pwd"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ = filepath.EvalSymlinks(strings.TrimSpace(res["stdout"].(string)))
	if got != resolvedBase {
		t.Fatalf("pwd=%q want %q", got, resolvedBase)
	}

	// Escaping the configured working dir is rejected.
	for _, wd := range []string{"..", t.TempDir(), "sub/../.."} {
		if _, err := runCmd(t, cfg, map[string]any{"command": "pwd", "working_dir": wd}); err == nil {
			t.Fatalf("expected working_dir %q to be rejected", wd)
		}
	}
	// Symlink escape is rejected.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(base, "link")); err == nil {
		if _, err := runCmd(t, cfg, map[string]any{"command": "pwd", "working_dir": "link"}); err == nil {
			t.Fatal("expected symlinked working_dir outside base to be rejected")
		}
	}
	// Non-existent dir errors.
	if _, err := runCmd(t, cfg, map[string]any{"command": "pwd", "working_dir": "missing"}); err == nil {
		t.Fatal("expected missing working_dir to fail")
	}

	// Without a configured WorkingDir any existing dir is accepted.
	other := t.TempDir()
	res, err = runCmd(t, DefaultShellConfig(), map[string]any{"command": "pwd", "working_dir": other})
	if err != nil {
		t.Fatal(err)
	}
	got, _ = filepath.EvalSymlinks(strings.TrimSpace(res["stdout"].(string)))
	want, _ := filepath.EvalSymlinks(other)
	if got != want {
		t.Fatalf("pwd=%q want %q", got, want)
	}
}

func TestShellToolkit_PlainCommandString(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses echo")
	}
	tool := toolByName(t, ShellToolkit(DefaultShellConfig()), "run_command")
	out, err := tool.Execute(context.Background(), `echo "a b"`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"stdout": "a b\n"`) {
		t.Fatalf("out=%q", out)
	}
}
