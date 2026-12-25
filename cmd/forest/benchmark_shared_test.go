package main

import (
	"encoding/json"
	"errors"
	"go/format"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These controls belong only to the test binary. No solution is sent to the agent.
func solveShared(t *testing.T, task, app string, f benchmarkFramework) {
	t.Helper()
	write := func(path, src string) {
		t.Helper()
		data, err := format.Source([]byte(src))
		if err != nil {
			t.Fatal(path, err)
		}
		if err = os.WriteFile(filepath.Join(app, path), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	switch task {
	case "migrations", "workflow":
		solveDurableBenchmark(t, task, app)
	case "endpoint":
		route := "/v1/trails/:trail/visits"
		if f.Name == "chi" {
			route = "/v1/trails/{trail}/visits"
		}
		post := "POST"
		if f.Name == "fiber" || f.Name == "chi" {
			post = "Post"
		}
		write("task.go", `package main
import (
    "encoding/json"
    "io"
    "net/http"
    "strings"
    "`+f.Module+`"
)
func mount(router `+benchmarkRouterType(f.Name)+`){
    router.`+post+`("`+route+`",wrap(func(w http.ResponseWriter,r *http.Request){
        if !authorized(r.Header.Get("X-Ranger")) {w.WriteHeader(401);return}
        var body struct{Party int}
        dec:=json.NewDecoder(r.Body)
        if dec.Decode(&body)!=nil || dec.Decode(new(any))!=io.EOF || body.Party<1 || body.Party>6 {w.WriteHeader(400);return}
        w.Header().Set("Content-Type","application/json")
        w.WriteHeader(201)
        json.NewEncoder(w).Encode(recordVisit(strings.Split(r.URL.Path,"/")[3], body.Party))
    }))
}`)
		write("visit_test.go", `package main
import "testing"
func TestSubmitVisit(t *testing.T){
    code,_,err:=request("POST","/v1/trails/hill/visits",[]byte("{\"party\":4}"),map[string]string{"X-Ranger":"north-ranger"})
    if err!=nil || code!=201 {t.Fatal(code,err)}
}`)
	case "tenant-auth":
		write("task.go", `package main
import ("net/http";"encoding/json";"strings")
func handleTask(w http.ResponseWriter,r *http.Request){
    s,ok:=lookupSession(r.Header.Get("Authorization"))
    if !ok {w.WriteHeader(401);return}
    parts:=strings.Split(r.URL.Path,"/")
    p,ok:=findPermit(parts[5])
    if !ok || s.Tenant!=parts[3] || p.Tenant!=s.Tenant{w.WriteHeader(404);return}
    if r.Method=="DELETE"{
        if !s.Admin {w.WriteHeader(403);return}
        if !removePermit(s.Tenant,p.ID){w.WriteHeader(404);return}
        w.WriteHeader(204);return
    }
    json.NewEncoder(w).Encode(p)
}`)
	case "refactor":
		write("internal/pricing/quote.go", `package pricing
import "errors"
func Quote(cents,n int)(int,error){
    if cents<1 || cents>1000000 || n<1 || n>100 {return 0,errors.New("invalid")}
    if n<5{return n*cents,nil};return (cents*n*85+50)/100,nil
}`)
		for pkg, method := range map[string]string{"booking": "Total", "settlement": "Charge"} {
			write("internal/"+pkg+"/"+pkg+".go", "package "+pkg+"\nimport \"example.org/park/internal/pricing\"\nfunc "+method+"(c,n int)(int,error){return pricing.Quote(c,n)}")
		}
	default:
		t.Fatal("missing solution", task)
	}
}

func TestSharedBenchmarkContracts(t *testing.T) {
	for _, f := range benchmarkFrameworks {
		out, err := testCLI(t, "benchmark", "list", "--framework", f.Name, "--json")
		var list []struct{ Task, Prompt, Suite string }
		if err != nil || json.Unmarshal([]byte(out), &list) != nil {
			t.Fatal(out, err)
		}
		for _, task := range sharedTasks {
			files, err := benchmarkApp(task, f)
			if err != nil {
				t.Fatal(task, err)
			}
			if !strings.Contains(files["go.mod"], f.Module+" "+f.Version) || !strings.Contains(files["main.go"], f.Module) || !strings.Contains(files["README.md"], benchmarkPrompt(task)) {
				t.Fatal(f.Name, task)
			}
			if !benchmarkManifestOK(files["go.mod"], files["go.mod"]) || benchmarkManifestOK(files["go.mod"], strings.Replace(files["go.mod"], f.Version, "v0.0.0", 1)) {
				t.Fatal("pin ignored", f.Name)
			}
		}
		if f.Name != "forest" && len(list) != len(sharedTasks) {
			t.Fatal(out)
		}
	}
	for _, args := range [][]string{{"list", "--framework", "bogus"}, {"prepare", "permits", filepath.Join(t.TempDir(), "bad"), "--framework", "chi"}} {
		if _, err := testCLI(t, append([]string{"benchmark"}, args...)...); err == nil {
			t.Fatal("invalid suite or framework accepted")
		}
	}
}

// The opt-in matrix uses the release module cache populated by benchmark warmup.
// The ordinary Go suite always exercises all five tasks against this checkout.
func TestSharedBenchmarkGrading(t *testing.T) {
	if testing.Short() {
		t.Skip("executes isolated starter applications")
	}
	checkout, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	frameworks := benchmarkFrameworks[:1]
	if os.Getenv("FOREST_BENCHMARK_MATRIX") == "1" {
		frameworks = benchmarkFrameworks
		checkout = ""
	}
	for _, f := range frameworks {
		for _, task := range sharedTasks {
			t.Run(f.Name+"/"+task, func(t *testing.T) {
				trial := filepath.Join(t.TempDir(), "trial")
				app := filepath.Join(trial, "app")
				if _, err := prepareFrameworkTrial(task, trial, "control", f.Name); err != nil {
					t.Fatal(err)
				}
				grade := func(pass bool) benchmarkReport {
					t.Helper()
					args := []string{"benchmark", "grade", trial, "--json"}
					if checkout != "" {
						args = append(args, "--forest-dir", checkout)
					}
					out, err := testCLI(t, args...)
					var r benchmarkReport
					if json.Unmarshal([]byte(out), &r) != nil || r.Framework != f.Name || r.Command == "" || r.Passed != pass || pass && err != nil || !pass && !errors.Is(err, errBenchmarkFailed) {
						t.Fatal(err, out)
					}
					return r
				}
				first := grade(false)
				if len(first.Changed) != 0 || first.Attempt != 1 {
					t.Fatal(first)
				}
				solveShared(t, task, app, f)
				if r := grade(true); r.Attempt != 2 {
					t.Fatal(r)
				}
				if f.Name != "forest" {
					return
				}
				switch task {
				case "tenant-auth":
					path := filepath.Join(app, "task.go")
					src, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					// Normal calls still work, but taking the tenant from a forged
					// header must fail even for a valid administrator session.
					insecure := strings.Replace(string(src), "s.Tenant != parts[3]", `s.Tenant != parts[3] && r.Header.Get("X-Tenant") != s.Tenant`, 1)
					if insecure == string(src) {
						t.Fatal("tenant control did not apply")
					}
					if err := os.WriteFile(path, []byte(insecure), 0600); err != nil {
						t.Fatal(err)
					}
					grade(false)
				case "endpoint":
					if err := os.WriteFile(filepath.Join(app, "visit_test.go"), []byte("package main\nimport \"testing\"\nfunc TestSubmitVisit(t *testing.T){}"), 0600); err != nil {
						t.Fatal(err)
					}
					if r := grade(false); r.Checks[len(r.Checks)-1].Name != "test_catches_missing_route" {
						t.Fatal(r)
					}
				case "refactor":
					// A duplicate formula is correct for every example but fails the delegation probe.
					data, err := os.ReadFile(filepath.Join(app, "internal/pricing/quote.go"))
					if err != nil {
						t.Fatal(err)
					}
					dup := strings.NewReplacer("package pricing", "package booking", "func Quote(", "func Total(").Replace(string(data))
					if err := os.WriteFile(filepath.Join(app, "internal/booking/booking.go"), []byte(dup), 0600); err != nil {
						t.Fatal(err)
					}
					if r := grade(false); r.Checks[len(r.Checks)-1].Name != "shared_pricing" {
						t.Fatal(r)
					}
				}
			})
		}
	}
}

func TestPricingProbePreservesOtherDeclarations(t *testing.T) {
	const path = "internal/pricing/quote.go"
	stage := map[string]string{path: `package pricing
//line elsewhere.go:888
const Limit = 100
func Quote(cents,n int)(int,error){return cents*n,nil}`}
	if !injectPricingProbe(stage) || !strings.Contains(stage[path], "const Limit") || !strings.Contains(stage[path], "func originalBenchmarkQuote(") {
		t.Fatal(stage)
	}
}
