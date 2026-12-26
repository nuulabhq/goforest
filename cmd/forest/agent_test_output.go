package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
)

type testFailure struct {
	Package string `json:"package,omitempty"`
	Test    string `json:"test,omitempty"`
	Detail  string `json:"detail,omitempty"`
}
type testReport struct {
	Verification string        `json:"verification,omitempty"`
	Passed       int           `json:"passed"`
	Failed       int           `json:"failed"`
	Skipped      int           `json:"skipped,omitempty"`
	Coverage     string        `json:"coverage,omitempty"`
	Failures     []testFailure `json:"failures,omitempty"`
	Truncated    bool          `json:"truncated,omitempty"`
}

func (r *testReport) fail(pkg, name, detail string) {
	r.Failed++
	if len(r.Failures) >= 8 {
		r.Truncated = true
		return
	}
	if len(detail) > 1400 {
		detail = detail[:600] + " … " + detail[len(detail)-800:]
		r.Truncated = true
	}
	r.Failures = append(r.Failures, testFailure{pkg, name, strings.TrimSpace(detail)})
}

// Read test2json as a stream. Keep a small tail per active test and discard
// passing logs immediately. Process exit status always determines success.
func runAgentTests(cmd *exec.Cmd) (testReport, error) {
	var r testReport
	var stderr boundedLog
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return r, err
	}
	if err = cmd.Start(); err != nil {
		return r, err
	}
	logs := map[string]string{}
	failed := map[string]bool{}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 32<<10), 1<<20)
	for scanner.Scan() {
		var e struct{ Action, Package, Test, Output, ImportPath string }
		if json.Unmarshal(scanner.Bytes(), &e) != nil {
			r.Truncated = true
			continue
		}
		if e.Package == "" {
			e.Package = e.ImportPath
		}
		key := e.Package + "\n" + e.Test
		switch e.Action {
		case "output", "build-output":
			if strings.HasPrefix(e.Output, "=== ") || strings.HasPrefix(e.Output, "--- ") {
				continue
			}
			if _, ok := logs[key]; !ok && len(logs) >= 512 {
				r.Truncated = true
				continue
			}
			s := logs[key] + e.Output
			if len(s) > 4096 {
				s = s[len(s)-4096:]
			}
			logs[key] = s
		case "pass", "skip":
			delete(logs, key)
			if e.Test != "" {
				if e.Action == "pass" {
					r.Passed++
				} else {
					r.Skipped++
				}
			}
		case "fail", "build-fail":
			if e.Test != "" || !failed[e.Package] {
				r.fail(e.Package, e.Test, logs[key])
				failed[e.Package] = true
			}
			delete(logs, key)
		}
	}
	if scanner.Err() != nil {
		_ = stdout.Close()
	}
	err = cmd.Wait()
	if scanner.Err() != nil {
		err = errors.New("incomplete go test stream")
		r.Truncated = true
	}
	if err != nil {
		if r.Failed == 0 {
			r.fail("", "", stderr.buf.String())
		}
		return r, errors.New("tests failed")
	}
	if r.Failed > 0 {
		return r, errors.New("test reported a failure")
	}
	return r, nil
}
