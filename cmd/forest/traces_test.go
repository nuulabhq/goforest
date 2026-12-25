package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest/eval"
	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/trajectdb"
)

func TestTraceToolPermissions(t *testing.T) {
	const tid = "abcdabcdabcdabcdabcdabcdabcdabcd"
	const sid = "1234567812345678"
	var calls atomic.Int32
	db := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/query" || r.Header.Get("X-API-Key") != "reader" {
			t.Error("expected metadata read with reader key")
		}
		calls.Add(1)
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), "project_id = 'camp'") {
			t.Error("wrong project")
		}
		fmt.Fprintf(w, `{"rows":[{"project_id":"camp","trace_id":"%s","span_id":"%s","span_count":1,"kind":"TOOL","status":"OK","tool_name":"trail_status","name":"exact","value_num":1,"evaluator_version":"v1","pass":true,"input":"PRIVATE","output":"PRIVATE"}]}`, tid, sid)
	}))
	defer db.Close()
	t.Setenv("TRAJECTDB_URL", db.URL)
	t.Setenv("TRAJECTDB_API_KEY", "writer")
	t.Setenv("TRAJECTDB_READ_KEY", "reader")
	t.Setenv("TRAJECTDB_PROJECT_ID", "camp")
	t.Setenv("OTEL_SERVICE_NAME", "forest")
	ctx := t.Context()
	for _, enabled := range []bool{false, true} {
		srv, err := (&cliServer{root: t.TempDir(), readOnly: true, withTrajectDB: enabled}).server()
		if err != nil {
			t.Fatal(err)
		}
		client, err := mcp.NewTestClient(ctx, srv)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		tools, err := client.ListTools(ctx)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, tool := range tools {
			if !strings.HasPrefix(tool.Name, "forest_trace") {
				continue
			}
			if !enabled || tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Fatal("unexpected trace permissions")
			}
			n++
			args := map[string]any{"trace_id": tid}
			field := "spans"
			switch tool.Name {
			case "forest_traces_recent":
				args = map[string]any{"limit": 1}
				field = "traces"
			case "forest_trace_show":
			case "forest_trace_scores":
				field = "scores"
			default:
				t.Fatal(tool.Name)
			}
			var result map[string]any
			if err := client.CallToolJSON(ctx, tool.Name, args, &result); err != nil {
				t.Fatal(err)
			}
			data, _ := json.Marshal(result)
			if result[field] == nil || strings.Contains(string(data), "PRIVATE") {
				t.Fatal("wrong output", string(data))
			}
		}
		if enabled {
			if n != 3 {
				t.Fatal("missing trace tools")
			}
			if err := client.CallToolJSON(ctx, "forest_trace_show", map[string]any{"trace_id": "invalid"}, nil); err == nil {
				t.Fatal("accepted bad trace id")
			}
		}
	}
	if calls.Load() != 3 {
		t.Fatal("unexpected requests", calls.Load())
	}
	for _, args := range [][]string{{"recent", "--limit", "1"}, {"show", tid}, {"scores", tid}} {
		data, err := testCLI(t, append([]string{"traces"}, args...)...)
		if err != nil || !json.Valid([]byte(data)) || strings.Contains(data, "PRIVATE") {
			t.Fatal(data, err)
		}
	}
	path := filepath.Join(t.TempDir(), "run.json")
	for i := 0; i < 2; i++ {
		data, err := testCLI(t, "traces", "demo", "--save", path)
		if (i == 0) != (err == nil) {
			t.Fatal("expected exclusive creation", err)
		}
		if i == 0 && (!strings.Contains(data, `"passed":true`) || !strings.Contains(data, `"tokens":21`)) {
			t.Fatal(data)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "trail open") || strings.Contains(string(data), "trail is open") || calls.Load() != 6 {
		t.Fatal("demo must stay offline and metadata only", err)
	}
}

func TestTrajectDBCLIIntegration(t *testing.T) {
	if os.Getenv("FOREST_TEST_TRAJECTDB") != "1" {
		t.Skip("requires a disposable TrajectDB project")
	}
	if data, err := testCLI(t, "traces", "check"); err != nil || !strings.Contains(data, `"query":true`) {
		t.Fatal(err, data)
	}
	data, err := testCLI(t, "traces", "demo", "--publish")
	var r eval.TrajectoryReport
	if err != nil || json.Unmarshal([]byte(data), &r) != nil || !r.Passed || r.Tokens != 21 {
		t.Fatal(err, data)
	}
	data, err = testCLI(t, "traces", "show", r.TraceID)
	var run trajectdb.Trajectory
	if err != nil || json.Unmarshal([]byte(data), &run) != nil || run.Truncated || len(run.Spans) != 7 {
		t.Fatal(err, data)
	}
	var tokens int64
	tools, models := 0, 0
	for _, s := range run.Spans {
		tokens += s.InputTokens + s.OutputTokens
		if s.Kind == "TOOL" && s.Tool == "trail_status" {
			tools++
		}
		if s.Kind == "LLM" && s.Provider == "fake" {
			models++
		}
		if s.SpanID != r.RootSpanID && s.ParentID == "" {
			t.Fatal("missing parent")
		}
	}
	if tokens != 21 || tools != 1 || models != 2 {
		t.Fatal(tokens, tools, models)
	}
	data, err = testCLI(t, "traces", "scores", r.TraceID)
	var scores []trajectdb.Score
	if err != nil || json.Unmarshal([]byte(data), &scores) != nil || len(scores) != 1 || scores[0].SpanID != r.RootSpanID || !scores[0].Pass {
		t.Fatal(err, data)
	}
}
