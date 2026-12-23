package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/graphql"
)

// RecordedAction is a single deterministic HTTP or GraphQL step captured during
// an agent.Act() run so subsequent CI runs replay with zero LLM calls.
type RecordedAction struct {
	Kind           string            `json:"kind"` // "http" | "graphql"
	Method         string            `json:"method,omitempty"`
	Path           string            `json:"path,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	Body           any               `json:"body,omitempty"`
	GraphQLQuery   string            `json:"graphql_query,omitempty"`
	GraphQLVars    map[string]any    `json:"graphql_vars,omitempty"`
	ExpectedStatus int               `json:"expected_status,omitempty"`
	Capture        map[string]string `json:"capture,omitempty"` // varName -> JSONPath (e.g. "task_id": "$.id")
}

// ReplayRecording is the persisted deterministic cache entry for an agent goal.
type ReplayRecording struct {
	Version    int              `json:"version"`
	Goal       string           `json:"goal"`
	Hash       string           `json:"hash"`
	RecordedAt time.Time        `json:"recorded_at"`
	Actions    []RecordedAction `json:"actions"`
}

// ReplayCache manages deterministic recordings on disk (e.g. .forest/e2e-cache/).
type ReplayCache struct {
	dir string
}

// NewReplayCache creates a ReplayCache rooted at dir (defaults to ".forest/e2e-cache").
func NewReplayCache(dir string) *ReplayCache {
	if dir == "" {
		dir = filepath.Join(".forest", "e2e-cache")
	}
	return &ReplayCache{dir: dir}
}

// KeyFor computes the deterministic SHA-256 key for a goal string.
func (c *ReplayCache) KeyFor(goal string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(goal)))
	return hex.EncodeToString(sum[:16])
}

func (c *ReplayCache) pathFor(key string) string {
	return filepath.Join(c.dir, key+".json")
}

// Load retrieves a cached ReplayRecording for goal, or (nil, false, nil) on miss.
func (c *ReplayCache) Load(goal string) (*ReplayRecording, bool, error) {
	p := c.pathFor(c.KeyFor(goal))
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var rec ReplayRecording
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, false, fmt.Errorf("e2e: corrupt replay cache %s: %w", p, err)
	}
	return &rec, true, nil
}

// Save writes a verified ReplayRecording to disk.
func (c *ReplayCache) Save(goal string, actions []RecordedAction) (*ReplayRecording, error) {
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return nil, err
	}
	key := c.KeyFor(goal)
	rec := &ReplayRecording{
		Version:    1,
		Goal:       goal,
		Hash:       key,
		RecordedAt: time.Now().UTC(),
		Actions:    actions,
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(c.pathFor(key), append(raw, '\n'), 0o644); err != nil {
		return nil, err
	}
	return rec, nil
}

// Delete invalidates a cached recording by goal.
func (c *ReplayCache) Delete(goal string) error {
	err := os.Remove(c.pathFor(c.KeyFor(goal)))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// List returns all recordings currently stored in the cache directory.
func (c *ReplayCache) List() ([]*ReplayRecording, error) {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []*ReplayRecording
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(c.dir, e.Name()))
		if err != nil {
			continue
		}
		var rec ReplayRecording
		if json.Unmarshal(raw, &rec) == nil {
			out = append(out, &rec)
		}
	}
	return out, nil
}

// executeAction runs one RecordedAction against suite, interpolating {{var}}
// placeholders from vars and capturing JSONPath outputs back into vars.
func executeAction(suite *Suite, act RecordedAction, vars map[string]string) (*Response, error) {
	kind := strings.ToLower(strings.TrimSpace(act.Kind))
	if kind == "" {
		if act.GraphQLQuery != "" {
			kind = "graphql"
		} else {
			kind = "http"
		}
	}

	var resp *Response
	var err error

	switch kind {
	case "graphql":
		path := interpolateString(act.Path, vars)
		if path == "" {
			path = suite.gqlPath
		}
		payload := graphql.Request{
			Query:     interpolateString(act.GraphQLQuery, vars),
			Variables: interpolateMap(act.GraphQLVars, vars),
		}
		req := suite.Post(path).JSON(payload)
		for k, v := range act.Headers {
			req.Header(k, interpolateString(v, vars))
		}
		resp, err = req.DoErr()
	default:
		method := strings.ToUpper(strings.TrimSpace(act.Method))
		if method == "" {
			method = "GET"
		}
		path := interpolateString(act.Path, vars)
		req := suite.Request(method, path)
		for k, v := range act.Headers {
			req.Header(k, interpolateString(v, vars))
		}
		if act.Body != nil {
			bodyVal := interpolateAny(act.Body, vars)
			b, mErr := json.Marshal(bodyVal)
			if mErr != nil {
				return nil, fmt.Errorf("e2e replay marshal body: %w", mErr)
			}
			req.Body("application/json", b)
		}
		resp, err = req.DoErr()
	}

	if err != nil {
		return nil, err
	}
	if act.ExpectedStatus > 0 && resp.Status != act.ExpectedStatus {
		return resp, fmt.Errorf("replay status mismatch on %s %s: got %d, want %d (body: %s)",
			act.Method, act.Path, resp.Status, act.ExpectedStatus, truncateStr(string(resp.Body), 240))
	}

	// Capture JSONPath values for downstream actions
	if len(act.Capture) > 0 && len(resp.Body) > 0 {
		var root any
		if json.Unmarshal(resp.Body, &root) == nil {
			for varName, jp := range act.Capture {
				if val, ok := EvalJSONPath(root, jp); ok && val != nil {
					vars[varName] = fmt.Sprint(val)
				}
			}
		}
	}

	return resp, nil
}

// ExportGoTest converts a ReplayRecording into a standalone, idiomatic Go E2E test function
// so developers can graduate recorded agent flows into pure deterministic Go code.
func ExportGoTest(testFuncName string, rec *ReplayRecording) string {
	if testFuncName == "" {
		testFuncName = "TestRecordedFlow"
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("func %s(t *testing.T, suite *e2e.Suite) {\n", testFuncName))
	b.WriteString(fmt.Sprintf("\t// Recorded goal: %s\n", rec.Goal))
	for i, act := range rec.Actions {
		b.WriteString(fmt.Sprintf("\t// Step %d\n", i+1))
		if act.Kind == "graphql" || act.GraphQLQuery != "" {
			b.WriteString(fmt.Sprintf("\tsuite.GraphQL(%q).Do().ExpectNoErrors()\n", act.GraphQLQuery))
			continue
		}
		method := strings.ToUpper(act.Method)
		if method == "" {
			method = "GET"
		}
		b.WriteString(fmt.Sprintf("\tsuite.Request(%q, %q)", method, act.Path))
		for k, v := range act.Headers {
			b.WriteString(fmt.Sprintf(".Header(%q, %q)", k, v))
		}
		if act.Body != nil {
			raw, _ := json.Marshal(act.Body)
			b.WriteString(fmt.Sprintf(".Body(\"application/json\", []byte(%q))", string(raw)))
		}
		b.WriteString(".Do()")
		if act.ExpectedStatus > 0 {
			b.WriteString(fmt.Sprintf(".ExpectStatus(%d)", act.ExpectedStatus))
		}
		b.WriteByte('\n')
	}
	b.WriteString("}\n")
	return b.String()
}

func interpolateString(s string, vars map[string]string) string {
	if len(vars) == 0 || !strings.Contains(s, "{{") {
		return s
	}
	out := s
	for k, v := range vars {
		out = strings.ReplaceAll(out, "{{"+k+"}}", v)
	}
	return out
}

func interpolateMap(m map[string]any, vars map[string]string) map[string]any {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = interpolateAny(v, vars)
	}
	return out
}

func interpolateAny(v any, vars map[string]string) any {
	switch tv := v.(type) {
	case string:
		return interpolateString(tv, vars)
	case map[string]any:
		return interpolateMap(tv, vars)
	case []any:
		out := make([]any, len(tv))
		for i, item := range tv {
			out[i] = interpolateAny(item, vars)
		}
		return out
	default:
		return v
	}
}

func truncateStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
