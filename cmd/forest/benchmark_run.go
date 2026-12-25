package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/modfile"
)

func benchmarkManifestOK(base, submitted string) bool {
	want, err := modfile.Parse("go.mod", []byte(base), nil)
	if err != nil || want.Module == nil {
		return false
	}
	got, err := modfile.Parse("go.mod", []byte(submitted), nil)
	if err != nil || got.Module == nil || got.Module.Mod.Path != benchmarkModule || len(got.Replace) != 0 || len(got.Exclude) != 0 {
		return false
	}
	pins := map[string]string{}
	for _, req := range got.Require {
		if _, dup := pins[req.Mod.Path]; dup {
			return false
		}
		pins[req.Mod.Path] = req.Mod.Version
	}
	for _, req := range want.Require {
		if pins[req.Mod.Path] != req.Mod.Version {
			return false
		}
	}
	return true
}

// Build a private grading copy from the pinned starter manifest, submitted
// source and embedded checks. Never use a submitted dependency replacement
// or workspace to resolve modules.
func benchmarkRun(ctx context.Context, r *benchmarkReport, base, files map[string]string, forestDir string) error {
	manifest := base["go.mod"]
	if forestDir != "" {
		path, err := filepath.Abs(forestDir)
		if err != nil {
			return err
		}
		p, err := inspectProject(path)
		if err != nil || p.Kind != "framework" {
			return errors.New("--forest-dir must point to the trusted Forest source root")
		}
		manifest += "\nreplace " + frameworkPath + " => " + strconv.Quote(filepath.ToSlash(path)) + "\n"
		r.Target = "checkout"
	}
	r.check("module", benchmarkManifestOK(base["go.mod"], files["go.mod"]), "keep the original module and pinned dependencies without replacements or exclusions")
	intact, service := true, true
	for _, path := range r.Changed {
		if _, exists := base[path]; exists && strings.HasSuffix(path, "_test.go") {
			intact = false
		}
		if r.Task == "register" && strings.HasPrefix(path, "modules/permits/") && !strings.HasSuffix(path, "_test.go") {
			service = false
		}
		if r.Task == "controller" && path == "modules/cabins/cabins_service.go" {
			service = false
		}
		if isShared(r.Task) && (path == "main.go" || r.Task == "endpoint" && path == "visits.go" || r.Task == "tenant-auth" && path == "store.go" || r.Task == "refactor" && path == "task.go") {
			r.check("fixture", false, "keep the supplied router and protected fixture files intact")
		}
		if path == "forest_acceptance_test.go" || filepath.Base(path) == ".env" {
			r.check("reserved_files", false, "remove .env and reserved grader files from the submission")
			return nil
		}
	}
	r.check("starter_tests", intact, "leave starter tests intact and add tests in separate files")
	if r.Task == "register" || r.Task == "controller" {
		r.check("existing_implementation", service, "preserve the supplied implementation")
	}
	if !r.Passed {
		return nil
	}

	name := r.Task
	feature := "permits"
	switch r.Task {
	case "controller":
		feature = "cabins"
		name = "routes"
	case "register", "permits":
		name = "routes"
	}
	source, err := benchmarkAcceptance.ReadFile("internal/benchmark/" + name + ".go.tmpl")
	if err != nil {
		return err
	}
	stage := maps.Clone(files)
	delete(stage, "go.sum")
	delete(stage, "go.work")
	delete(stage, "go.work.sum")
	stage["go.mod"] = manifest
	stage["forest_acceptance_test.go"] = strings.NewReplacer("{{task}}", r.Task, "{{feature}}", feature).Replace(string(source))
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	r.Command = "go test -json -mod=mod -count=1 -timeout=30s ./..."
	result, err := runBenchmarkTests(ctx, stage, "./...")
	if err != nil {
		return err
	}
	r.check("go_test", result.ok, result.reason)
	r.check("acceptance", result.acceptance, benchmarkFailureHint(r.Task))
	if r.Task == "refactor" && r.Passed {
		// Replace the shared pricing rule with a probe. Duplicate arithmetic
		// in either consumer must not satisfy the refactoring task.
		check, err := benchmarkAcceptance.ReadFile("internal/benchmark/delegate.go.tmpl")
		if err != nil {
			return err
		}
		if !injectPricingProbe(stage) {
			r.check("shared_pricing", false, "define Quote in internal/pricing/quote.go so both callers can be checked")
			return nil
		}
		stage["forest_acceptance_test.go"] = string(check)
		probe, err := runBenchmarkTests(ctx, stage, "-run", "^TestForestAcceptance$", ".")
		if err != nil {
			return err
		}
		r.check("shared_pricing", probe.ok && probe.acceptance, "both modules must delegate to internal/pricing.Quote and propagate the amount and error unchanged")
	}
	if r.Task == "permits" || r.Task == "endpoint" {
		testName, passed := "TestListPermits", result.request
		if r.Task == "endpoint" {
			testName, passed = "TestSubmitVisit", result.visit
		}
		r.check("request_test", passed, "add a passing "+testName+" in a new root test file")
		// Check that the participant's test actually notices a missing route.
		// Only the temporary app is mutated.
		if passed && result.ok {
			original := files["main.go"]
			broken := strings.Replace(original, `forest.WithGlobalPrefix("/api")`, `forest.WithGlobalPrefix("/missing")`, 1)
			if r.Task == "endpoint" {
				broken = strings.Replace(original, "mount(router)", "", 1)
			}
			if broken == original {
				r.check("test_catches_missing_route", false, "preserve the starter's /api prefix declaration in main.go so the route test can be checked")
				return nil
			}
			stage["main.go"] = broken
			mutation, err := runBenchmarkTests(ctx, stage, "-run", "^"+testName+"$", ".")
			if err != nil {
				return err
			}
			failed := mutation.requestFailed
			if r.Task == "endpoint" {
				failed = mutation.visitFailed
			}
			r.check("test_catches_missing_route", failed, "make "+testName+" fail if the route disappears")
		}
	}
	return nil
}

// Rename only the submitted function. Retain helper declarations and imports
// that may be required by other files in this package or its consumers.
func injectPricingProbe(stage map[string]string) bool {
	const path = "internal/pricing/quote.go"
	src := stage[path]
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, path, src, parser.SkipObjectResolution)
	if err != nil {
		return false
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "Quote" {
			continue
		}
		at := set.PositionFor(fn.Name.Pos(), false).Offset
		stage[path] = src[:at] + "originalBenchmarkQuote" + src[at+len("Quote"):]
		stage["internal/pricing/forest_probe.go"] = `package pricing
import "errors"
var benchmarkProbeErr=errors.New("probe")
func Quote(cents,quantity int)(int,error){
    if quantity<1 || cents<1 {return 0,benchmarkProbeErr}
    return 7919*cents+quantity,nil
}
`
		return true
	}
	return false
}

func benchmarkFailureHint(task string) string {
	switch task {
	case "endpoint":
		return "check route registration, authorization order, validation and receipt creation"
	case "tenant-auth":
		return "verify tenant membership, permit ownership and delete permissions"
	case "migrations":
		return "verify conversion, schema constraints, rollback and idempotent upgrade"
	case "workflow":
		return "verify atomic enqueue, redelivery, acknowledgement loss and recovery"
	case "refactor":
		return "check pricing limits, rounding, HTTP output and settlement"
	case "permits", "register":
		return "check permits registration, GET /api/permits, OpenAPI and greetings"
	case "controller":
		return "check GET /api/cabins, the existing service, OpenAPI and greetings"
	case "paginate":
		return "verify ascending IDs, page metadata, empty pages and invalid sizes"
	case "auth":
		return "verify both routes reject invalid and missing credentials and return safe responses"
	case "mcp":
		return "check stdio discovery, typed read-only schema and handling of known and unknown IDs"
	default:
		return "allow the status lookup and prevent a scripted write"
	}
}

type benchmarkResult struct {
	ok, acceptance, request, requestFailed bool
	visit, visitFailed                     bool
	reason                                 string
}

func runBenchmarkTests(ctx context.Context, stage map[string]string, selection ...string) (benchmarkResult, error) {
	result := benchmarkResult{reason: "run go test ./... on the reviewed submission to diagnose failing tests or compilation"}
	// Each invocation starts clean, including the missing-route control.
	tmp, err := os.MkdirTemp("", "forest-grade-")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(tmp)
	dir := filepath.Join(tmp, "app")
	if err := writeStarter(dir, stage, true); err != nil {
		return result, err
	}
	args := append([]string{"test", "-json", "-mod=mod", "-count=1", "-timeout=30s"}, selection...)
	cmd := exec.CommandContext(ctx, "go", args...)
	cancelChildGroup(cmd)
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = dir
	cmd.Env = []string{"GOWORK=off", "GOENV=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOVCS=*:off", "GIT_TERMINAL_PROMPT=0", "GOTELEMETRY=off"}
	for _, key := range []string{"HOME", "USERPROFILE", "SYSTEMROOT", "PATH", "TMPDIR", "TEMP", "TMP", "GOPATH", "GOROOT", "GOCACHE", "GOMODCACHE"} {
		if value := os.Getenv(key); value != "" {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	var log boundedLog
	cmd.Stdout, cmd.Stderr = &log, &log
	err = cmd.Run()
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return result, fmt.Errorf("cannot start grading, check the local Go toolchain: %w", err)
	}
	// Do not include arbitrary test output (including credentials or messages)
	// in a report delivered to an agent. Only known test events are exported.
	for line := range bytes.Lines(log.buf.Bytes()) {
		var event struct{ Package, Test, Action string }
		if json.Unmarshal(line, &event) != nil || event.Package != benchmarkModule {
			continue
		}
		switch event.Test {
		case "TestForestAcceptance":
			result.acceptance = event.Action == "pass"
		case "TestListPermits":
			result.request = event.Action == "pass"
			result.requestFailed = event.Action == "fail"
		case "TestSubmitVisit":
			result.visit = event.Action == "pass"
			result.visitFailed = event.Action == "fail"
		}
	}
	if err != nil && (strings.Contains(log.buf.String(), "GOPROXY=off") || strings.Contains(log.buf.String(), "module lookup disabled")) {
		return result, errors.New("missing cached Go dependencies, run go mod tidy in a separate untouched fixture of this framework and task before grading")
	}
	if log.truncated {
		result.reason = "test output exceeded 64 KiB, reduce logging and retry"
	} else {
		result.ok = err == nil
	}
	return result, nil
}
