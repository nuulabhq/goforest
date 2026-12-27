package security

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type advisoryTransport func(*http.Request) (*http.Response, error)

func (f advisoryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	return f(req)
}

func mockOSV(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func TestAdvisories(t *testing.T) {
	r := Scan(map[string]string{
		"private/go.mod":       "module example.test/host\nrequire example.test/lib v1.2.3\n",
		"private/package.json": `{"dependencies":{"@scope/sample":"2.3.4-beta.1"}}`,
	})
	calls := 0
	err := r.checkAdvisories(t.Context(), advisoryTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != "POST" || req.URL.String() != "https://api.osv.dev/v1/querybatch" ||
			req.Header.Get("Content-Type") != "application/json" {
			t.Fatal("unexpected OSV request")
		}
		if _, ok := req.Context().Deadline(); !ok {
			t.Fatal("request has no timeout")
		}
		const expected = `{"queries":[{"package":{"ecosystem":"Go","name":"example.test/lib"},"version":"1.2.3"},{"package":{"ecosystem":"npm","name":"@scope/sample"},"version":"2.3.4-beta.1"}]}`
		data, err := io.ReadAll(req.Body)
		if err != nil || string(data) != expected {
			t.Fatalf("unexpected request body %s, %v", data, err)
		}
		return mockOSV(200, `{"results":[{},{"vulns":[{"id":"GHSA-test-test-test","modified":"2025-04-07","summary":"DO_NOT_ECHO"}]}]}`), nil
	}))
	if err != nil || calls != 1 || r.AdvisoriesChecked != 2 || r.Status != Block || r.Enforce(false) == nil {
		t.Fatalf("expected one completed lookup with a block: %+v, %v", r, err)
	}
	last := r.Findings[len(r.Findings)-1]
	if last.Code != "dependency.advisory" || last.File != "private/package.json" ||
		!strings.Contains(last.Message, "GHSA-test-test-test") || !strings.Contains(last.Message, "@scope/sample@2.3.4-beta.1") ||
		strings.Contains(last.Message, "DO_NOT_ECHO") {
		t.Fatalf("incorrect finding: %+v", last)
	}
}

func TestAdvisoriesFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"redirect", 307, ""},
		{"rate limit", 429, "DO_NOT_ECHO"},
		{"empty", 200, ""},
		{"malformed", 200, "DO_NOT_ECHO"},
		{"extra document", 200, `{"results":[{}]}{}`},
		{"missing", 200, `{}`},
		{"too few", 200, `{"results":[]}`},
		{"too many", 200, `{"results":[{},{}]}`},
		{"null result", 200, `{"results":[null]}`},
		{"null list", 200, `{"results":[{"vulns":null}]}`},
		{"unknown", 200, `{"results":[{"error":"DO_NOT_ECHO"}]}`},
		{"pagination", 200, `{"results":[{"vulns":[],"next_page_token":"DO_NOT_ECHO"}]}`},
		{"missing id", 200, `{"results":[{"vulns":[{}]}]}`},
		{"invalid id", 200, `{"results":[{"vulns":[{"id":"GO-123\nDO_NOT_ECHO"}]}]}`},
		{"oversized", 200, `{"results":[{}]}` + strings.Repeat(" ", osvMaxResponse)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Scan(map[string]string{"package.json": `{"dependencies":{"sample":"1.0.0"}}`})
			calls := 0
			err := r.checkAdvisories(t.Context(), advisoryTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls > 1 {
					t.Fatal("unexpected follow-up request")
				}
				res := mockOSV(tc.status, tc.body)
				res.Header.Set("Location", "https://other.invalid/")
				return res, nil
			}))
			if err == nil || strings.Contains(err.Error(), "DO_NOT_ECHO") || r.Status != Block || r.AdvisoriesChecked != 0 ||
				len(r.Findings) != 1 || r.Findings[0].Code != "dependency.incomplete" || strings.Contains(r.Findings[0].Message, "DO_NOT_ECHO") {
				t.Fatalf("incomplete response must block without leaking remote content: %+v, %v", r, err)
			}
		})
	}
}

func TestAdvisoriesValidateBeforeSending(t *testing.T) {
	noRequest := advisoryTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected lookup")
		return nil, nil
	})
	empty := Report{Status: Pass}
	if err := empty.checkAdvisories(t.Context(), noRequest); err != nil || empty.AdvisoriesChecked != 0 || empty.Status != Pass {
		t.Fatal("empty inventory must be a no-op")
	}
	for _, deps := range [][]Dependency{
		make([]Dependency, maxDependencies+1),
		{{Ecosystem: "Go", Name: "example.test/lib", Version: "v1"}},
		{{Ecosystem: "Go", Name: "invalid name", Version: "v1.2.3"}},
		{{Ecosystem: "npm", Name: "../local", Version: "1.2.3"}},
		{{Ecosystem: "npm", Name: "sample", Version: "^1.2.3"}},
		{{Ecosystem: "npm", Name: "sample", Version: "1.2.3 "}},
		{{Ecosystem: "npm", Name: "sample", Version: "1.2.3+sk-" + strings.Repeat("X", 40)}},
		{{Ecosystem: "other", Name: "sample", Version: "1.2.3"}},
	} {
		r := Report{Status: Pass, Dependencies: deps}
		if err := r.checkAdvisories(t.Context(), noRequest); err == nil || r.Status != Block || r.AdvisoriesChecked != 0 {
			t.Error("invalid dependency inventory did not block")
		}
	}
}

func TestAdvisoriesPartialFailure(t *testing.T) {
	r := Report{Status: Pass, Dependencies: make([]Dependency, osvBatchSize+1)}
	for i := range r.Dependencies {
		r.Dependencies[i] = Dependency{Ecosystem: "npm", Name: "example", Version: "1.0.0"}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	err := r.checkAdvisories(ctx, advisoryTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return mockOSV(200, `{"results":[`+strings.Repeat("{},", osvBatchSize-1)+`{"vulns":[]}]}`), nil
		}
		cancel()
		return nil, req.Context().Err()
	}))
	if !errors.Is(err, context.Canceled) || r.Status != Block || calls != 2 || r.AdvisoriesChecked != osvBatchSize {
		t.Fatalf("incorrect partial results: %d checked, %v", r.AdvisoriesChecked, err)
	}
}
