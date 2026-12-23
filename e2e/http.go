package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Request builds an E2E HTTP request executed over the real network.
type Request struct {
	suite   *Suite
	method  string
	path    string
	headers http.Header
	query   url.Values
	body    []byte
	cookies []*http.Cookie
}

func (s *Suite) Request(method, path string) *Request {
	hdrs := make(http.Header, len(s.defaultHdrs))
	for k, vals := range s.defaultHdrs {
		hdrs[k] = append([]string(nil), vals...)
	}
	return &Request{
		suite:   s,
		method:  method,
		path:    path,
		headers: hdrs,
		query:   make(url.Values),
	}
}

func (s *Suite) Get(path string) *Request     { return s.Request(http.MethodGet, path) }
func (s *Suite) Post(path string) *Request    { return s.Request(http.MethodPost, path) }
func (s *Suite) Put(path string) *Request     { return s.Request(http.MethodPut, path) }
func (s *Suite) Patch(path string) *Request   { return s.Request(http.MethodPatch, path) }
func (s *Suite) Delete(path string) *Request  { return s.Request(http.MethodDelete, path) }
func (s *Suite) Options(path string) *Request { return s.Request(http.MethodOptions, path) }

func (r *Request) Header(k, v string) *Request {
	r.headers.Set(k, v)
	return r
}

func (r *Request) Bearer(token string) *Request {
	r.headers.Set("Authorization", "Bearer "+token)
	return r
}

func (r *Request) Query(k, v string) *Request {
	r.query.Add(k, v)
	return r
}

func (r *Request) Cookie(c *http.Cookie) *Request {
	r.cookies = append(r.cookies, c)
	return r
}

func (r *Request) JSON(payload any) *Request {
	r.suite.t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		r.suite.t.Fatalf("e2e: failed to marshal request JSON: %v", err)
	}
	r.body = b
	r.headers.Set("Content-Type", "application/json")
	return r
}

func (r *Request) Body(contentType string, data []byte) *Request {
	r.body = data
	if contentType != "" {
		r.headers.Set("Content-Type", contentType)
	}
	return r
}

// Do executes the HTTP request over real TCP and returns an assertable Response.
func (r *Request) Do() *Response {
	r.suite.t.Helper()
	resp, err := r.DoErr()
	if err != nil {
		r.suite.t.Fatalf("e2e: %s %s failed: %v", r.method, r.path, err)
	}
	return resp
}

// DoErr executes the HTTP request and returns an error instead of failing the test.
func (r *Request) DoErr() (*Response, error) {
	target := r.suite.URL(r.path)
	if len(r.query) > 0 {
		sep := "?"
		if strings.Contains(target, "?") {
			sep = "&"
		}
		target += sep + r.query.Encode()
	}
	var reader io.Reader
	if r.body != nil {
		reader = bytes.NewReader(r.body)
	}
	httpReq, err := http.NewRequest(r.method, target, reader)
	if err != nil {
		return nil, err
	}
	for k, vals := range r.headers {
		for _, v := range vals {
			httpReq.Header.Add(k, v)
		}
	}
	for _, c := range r.cookies {
		httpReq.AddCookie(c)
	}

	start := time.Now()
	httpResp, err := r.suite.client.Do(httpReq)
	dur := time.Since(start)
	if err != nil {
		return nil, err
	}
	defer httpResp.Body.Close()

	bodyBytes, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return nil, err
	}

	return &Response{
		t:        r.suite.t,
		Raw:      httpResp,
		Status:   httpResp.StatusCode,
		Headers:  httpResp.Header,
		Body:     bodyBytes,
		Duration: dur,
	}, nil
}

// Response wraps a completed E2E HTTP response with rich chainable assertions.
type Response struct {
	t        testing.TB
	Raw      *http.Response
	Status   int
	Headers  http.Header
	Body     []byte
	Duration time.Duration

	parsedOnce bool
	parsedJSON any
}

func (r *Response) ExpectStatus(want int) *Response {
	r.t.Helper()
	if r.Status != want {
		r.t.Fatalf("e2e: expected HTTP %d, got %d; body: %s", want, r.Status, string(r.Body))
	}
	return r
}

func (r *Response) ExpectOK() *Response        { r.t.Helper(); return r.ExpectStatus(http.StatusOK) }
func (r *Response) ExpectCreated() *Response   { r.t.Helper(); return r.ExpectStatus(http.StatusCreated) }
func (r *Response) ExpectNoContent() *Response { r.t.Helper(); return r.ExpectStatus(http.StatusNoContent) }

func (r *Response) ExpectHeader(k, want string) *Response {
	r.t.Helper()
	if got := r.Headers.Get(k); got != want {
		r.t.Fatalf("e2e: expected header %s=%q, got %q", k, want, got)
	}
	return r
}

func (r *Response) ExpectHeaderContains(k, substr string) *Response {
	r.t.Helper()
	if got := r.Headers.Get(k); !strings.Contains(got, substr) {
		r.t.Fatalf("e2e: expected header %s to contain %q, got %q", k, substr, got)
	}
	return r
}

func (r *Response) ExpectBodyContains(substr string) *Response {
	r.t.Helper()
	if !strings.Contains(string(r.Body), substr) {
		r.t.Fatalf("e2e: expected body to contain %q, got %q", substr, string(r.Body))
	}
	return r
}

// ExpectTitle asserts an HTML page contains `<title>...want...</title>`.
func (r *Response) ExpectTitle(want string) *Response {
	r.t.Helper()
	body := string(r.Body)
	start := strings.Index(strings.ToLower(body), "<title>")
	end := strings.Index(strings.ToLower(body), "</title>")
	if start < 0 || end < 0 || end <= start+7 {
		r.t.Fatalf("e2e: HTML response has no <title> element")
	}
	title := strings.TrimSpace(body[start+7 : end])
	if !strings.Contains(title, want) {
		r.t.Fatalf("e2e: expected HTML <title> containing %q, got %q", want, title)
	}
	return r
}

func (r *Response) ExpectLatencyUnder(max time.Duration) *Response {
	r.t.Helper()
	if r.Duration > max {
		r.t.Fatalf("e2e: response latency %v exceeded limit %v", r.Duration, max)
	}
	return r
}

// DecodeJSON unmarshals the JSON body into dst.
func (r *Response) DecodeJSON(dst any) *Response {
	r.t.Helper()
	if err := json.Unmarshal(r.Body, dst); err != nil {
		r.t.Fatalf("e2e: failed to decode JSON (%s): %v", string(r.Body), err)
	}
	return r
}

func (r *Response) jsonRoot() any {
	r.t.Helper()
	if !r.parsedOnce {
		if err := json.Unmarshal(r.Body, &r.parsedJSON); err != nil {
			r.t.Fatalf("e2e: response body is not valid JSON (%s): %v", string(r.Body), err)
		}
		r.parsedOnce = true
	}
	return r.parsedJSON
}

// ExpectJSONPath evaluates a JSONPath expression (e.g. "$.items[0].title") and asserts equality.
func (r *Response) ExpectJSONPath(path string, want any) *Response {
	r.t.Helper()
	got, ok := EvalJSONPath(r.jsonRoot(), path)
	if !ok {
		r.t.Fatalf("e2e: JSONPath %q not found in body: %s", path, string(r.Body))
	}
	if !jsonValuesEqual(got, want) {
		r.t.Fatalf("e2e: JSONPath %q = %#v (%T), want %#v (%T)", path, got, got, want, want)
	}
	return r
}

// ExpectJSONExists asserts that the given JSONPath resolves to a non-nil value.
func (r *Response) ExpectJSONExists(path string) *Response {
	r.t.Helper()
	got, ok := EvalJSONPath(r.jsonRoot(), path)
	if !ok || got == nil {
		r.t.Fatalf("e2e: expected JSONPath %q to exist in body: %s", path, string(r.Body))
	}
	return r
}

// ExpectJSONLen asserts the length of an array or map at JSONPath.
func (r *Response) ExpectJSONLen(path string, want int) *Response {
	r.t.Helper()
	got, ok := EvalJSONPath(r.jsonRoot(), path)
	if !ok {
		r.t.Fatalf("e2e: JSONPath %q not found in body: %s", path, string(r.Body))
	}
	rv := reflect.ValueOf(got)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Map && rv.Kind() != reflect.String {
		r.t.Fatalf("e2e: JSONPath %q is %T, has no length", path, got)
	}
	if rv.Len() != want {
		r.t.Fatalf("e2e: JSONPath %q length = %d, want %d", path, rv.Len(), want)
	}
	return r
}

// CaptureJSONPath extracts a value at JSONPath into dst (e.g. capturing a created ID for the next E2E step).
func (r *Response) CaptureJSONPath(path string, dst any) *Response {
	r.t.Helper()
	got, ok := EvalJSONPath(r.jsonRoot(), path)
	if !ok {
		r.t.Fatalf("e2e: CaptureJSONPath %q not found in body: %s", path, string(r.Body))
	}
	raw, err := json.Marshal(got)
	if err != nil {
		r.t.Fatalf("e2e: CaptureJSONPath %q marshal failed: %v", path, err)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		r.t.Fatalf("e2e: CaptureJSONPath %q decode into %T failed: %v", path, dst, err)
	}
	return r
}

// ExpectSnapshot compares the pretty-printed JSON response against a golden file
// under snapshotDir/<name>.snap.json. Set UPDATE_SNAPSHOTS=1 to create/update snapshots.
func (r *Response) ExpectSnapshot(snapshotDir, name string) *Response {
	r.t.Helper()
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, bytes.TrimSpace(r.Body), "", "  "); err != nil {
		pretty.Write(r.Body)
	}
	pretty.WriteByte('\n')

	snapPath := filepath.Join(snapshotDir, name+".snap.json")
	if os.Getenv("UPDATE_SNAPSHOTS") == "1" {
		if err := os.MkdirAll(snapshotDir, 0o755); err != nil {
			r.t.Fatalf("e2e: mkdir snapshot dir: %v", err)
		}
		if err := os.WriteFile(snapPath, pretty.Bytes(), 0o644); err != nil {
			r.t.Fatalf("e2e: write snapshot %s: %v", snapPath, err)
		}
		return r
	}

	want, err := os.ReadFile(snapPath)
	if err != nil {
		r.t.Fatalf("e2e: snapshot %s missing (run with UPDATE_SNAPSHOTS=1 to create): %v", snapPath, err)
	}
	if string(want) != pretty.String() {
		r.t.Fatalf("e2e: snapshot mismatch for %s:\n--- want ---\n%s--- got ---\n%s", name, string(want), pretty.String())
	}
	return r
}

/* ───────────────────────── JSONPath Evaluator ───────────────────────── */

// EvalJSONPath evaluates simple dot & index JSONPath expressions:
//   - "$"
//   - "$.user.email"
//   - "$.items[0].title"
//   - "items[1].tags[0]"
func EvalJSONPath(root any, path string) (any, bool) {
	p := strings.TrimSpace(path)
	p = strings.TrimPrefix(p, "$")
	p = strings.TrimPrefix(p, ".")
	if p == "" {
		return root, true
	}

	cur := root
	for _, segment := range strings.Split(p, ".") {
		if segment == "" {
			continue
		}
		// Handle field[idx][idx2] syntax
		for segment != "" {
			if strings.HasPrefix(segment, "[") {
				end := strings.IndexByte(segment, ']')
				if end < 0 {
					return nil, false
				}
				idxStr := segment[1:end]
				idx, err := strconv.Atoi(idxStr)
				if err != nil {
					return nil, false
				}
				slice, ok := cur.([]any)
				if !ok || idx < 0 || idx >= len(slice) {
					return nil, false
				}
				cur = slice[idx]
				segment = segment[end+1:]
				continue
			}

			key := segment
			if br := strings.IndexByte(segment, '['); br >= 0 {
				key = segment[:br]
				segment = segment[br:]
			} else {
				segment = ""
			}
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, false
			}
			val, exists := m[key]
			if !exists {
				return nil, false
			}
			cur = val
		}
	}
	return cur, true
}

func jsonValuesEqual(got, want any) bool {
	if reflect.DeepEqual(got, want) {
		return true
	}
	// Handle JSON float64 vs Go int/int64 comparisons cleanly
	if gf, ok := toFloat64(got); ok {
		if wf, ok := toFloat64(want); ok {
			return gf == wf
		}
	}
	return fmt.Sprint(got) == fmt.Sprint(want) && reflect.TypeOf(got) == reflect.TypeOf(want)
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	default:
		return 0, false
	}
}
