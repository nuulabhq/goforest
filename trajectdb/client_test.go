package trajectdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	tid = "0123456789abcdef0123456789abcdef"
	sid = "0123456789abcdef"
	key = "sample-key"
)

func testClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(Config{URL: srv.URL + "/", ProjectID: "test", APIKey: key, HTTPClient: srv.Client(), Timeout: time.Second * 5})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestValidateBeforeSending(t *testing.T) {
	for _, cfg := range []Config{
		{URL: "http://remote.example", APIKey: key, ProjectID: "test"},
		{URL: "https://invalid.example?token=" + key, APIKey: key, ProjectID: "test"},
		{URL: "https://user:" + key + "@invalid.example", APIKey: key, ProjectID: "test"},
		{URL: "http://127.0.0.1", APIKey: key + "\n", ProjectID: "test"},
		{URL: "https://example.org", APIKey: key, ProjectID: "test'"},
		{URL: "https://example.org", APIKey: key, ProjectID: "test", ServiceName: "a b"},
	} {
		if _, err := New(cfg); err == nil || strings.Contains(err.Error(), key) {
			t.Fatal("invalid config or leaked secret", err)
		}
	}
	ctx := t.Context()
	c := testClient(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	for _, id := range []string{"", tid + "'", strings.ToUpper(tid), sid} {
		if _, err := c.Trace(ctx, id); err == nil {
			t.Fatal("accepted bad trace id")
		}
		if _, err := c.Scores(ctx, id); err == nil {
			t.Fatal("accepted bad score id")
		}
	}
	for _, limit := range []int{-1, 101} {
		if _, err := c.Recent(ctx, limit); err == nil {
			t.Fatal("accepted invalid limit")
		}
	}
	for _, score := range []Score{
		{tid, sid, "bad name", "v1", 1, true}, {tid, sid, "exact", "", 1, true},
		{tid, sid, "exact", "v1", -1, false}, {tid, sid, "exact", "v1", math.NaN(), false},
		{tid, sid, "exact", "v1", 1.1, true}, {tid, tid, "exact", "v1", 1, true},
	} {
		if err := c.WriteScore(ctx, score); err == nil {
			t.Fatal("invalid score accepted")
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := c.Ready(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestReaderKeyAndFailureHandling(t *testing.T) {
	t.Setenv("TRAJECTDB_URL", "")
	t.Setenv("OTEL_SERVICE_NAME", "")
	t.Setenv("TRAJECTDB_PROJECT_ID", "test")
	t.Setenv("TRAJECTDB_API_KEY", "write")
	t.Setenv("TRAJECTDB_READ_KEY", key)
	reader, err := ReaderFromEnv()
	if err != nil || reader.key != key || reader.base != "http://127.0.0.1:4318" {
		t.Fatal("reader configuration")
	}
	writer, err := FromEnv()
	if err != nil || writer.key != "write" {
		t.Fatal("writer configuration")
	}
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusForbidden, http.StatusOK} {
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/query" || r.Header.Get("X-API-Key") != key {
				t.Error("unexpected redirect or auth")
			}
			w.Header().Set("Location", "/untrusted")
			w.WriteHeader(status)
			if status == http.StatusOK {
				io.WriteString(w, strings.Repeat(" ", (2<<20)+1))
			}
			io.WriteString(w, key)
		})
		if _, err := c.Recent(t.Context(), 0); err == nil || strings.Contains(err.Error(), key) {
			t.Error("did not reject response safely", err)
		}
	}
}

func TestValidateReturnedRows(t *testing.T) {
	for _, body := range []string{`{}`, `{"rows":null}`, `{"rows":[{"project_id":"other","trace_id":"` + tid + `","span_id":"` + sid + `","kind":"LLM","status":"OK","span_count":1,"name":"test","evaluator_version":"1","value_num":1,"pass":true}]}`} {
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/query" {
				t.Error("unexpected write")
			}
			io.WriteString(w, body)
		})
		if _, err := c.Recent(t.Context(), 0); err == nil {
			t.Fatal("unexpected summary accepted")
		}
		if _, err := c.Trace(t.Context(), tid); err == nil {
			t.Fatal("unexpected span accepted")
		}
		if _, err := c.Scores(t.Context(), tid); err == nil {
			t.Fatal("unexpected score accepted")
		}
		if err := c.WriteScore(t.Context(), Score{tid, sid, "exact", "v1", 1, true}); err == nil {
			t.Fatal("unexpected span accepted for write")
		}
	}
}

func TestScopedQueriesAndScore(t *testing.T) {
	score := Score{tid, sid, "exact", "v1", 0.75, false}
	var writes atomic.Int32
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" {
			if r.Header.Get("X-API-Key") != "" || r.Method != "GET" {
				t.Error("unexpected ready request")
			}
			io.WriteString(w, `{"status":"ready"}`)
			return
		}
		if r.Header.Get("X-API-Key") != key || r.Method != "POST" {
			t.Error("wrong api key or method")
		}
		if r.URL.Path == "/api/v1/scores" {
			var body struct {
				Score
				Project string `json:"project_id"`
				Source  string `json:"source"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Score != score || body.Project != "test" || body.Source != "PROGRAMMATIC" {
				t.Error("wrong score payload")
			}
			writes.Add(1)
			io.WriteString(w, `{"upserted":1}`)
			return
		}
		var in struct {
			Query string `json:"query"`
		}
		if r.URL.Path != "/api/v1/query" || json.NewDecoder(r.Body).Decode(&in) != nil || !strings.Contains(in.Query, "project_id = 'test'") {
			t.Error("unscoped request")
		}
		switch {
		case strings.Contains(in.Query, "GROUP BY"):
			if !strings.Contains(in.Query, "LIMIT 10") {
				t.Error("wrong limit")
			}
			fmt.Fprintf(w, `{"rows":[{"project_id":"test","trace_id":"%s","span_count":3}]}`, tid)
		case strings.Contains(in.Query, "FROM scores"):
			if strings.Count(in.Query, "project_id = 'test'") != 2 {
				t.Error("score and span must be project-scoped")
			}
			fmt.Fprintf(w, `{"rows":[{"project_id":"test","trace_id":"%s","span_id":"%s","name":"exact","evaluator_version":"v1","value_num":0.75,"pass":false}]}`, tid, sid)
		case strings.Contains(in.Query, "parent_span_id"):
			rows := make([]Span, 201)
			for i := range rows {
				rows[i] = Span{ProjectID: "test", TraceID: tid, SpanID: fmt.Sprintf("%016x", i+1), Status: "OK", Kind: "TOOL", Tool: "lookup", Agent: "private sentence"}
			}
			json.NewEncoder(w).Encode(map[string]any{"rows": rows})
		case strings.Contains(in.Query, "span_id = '"+sid+"'"):
			fmt.Fprintf(w, `{"rows":[{"project_id":"test","trace_id":"%s","span_id":"%s"}]}`, tid, sid)
		default:
			t.Error("unknown query")
		}
	})
	ctx := t.Context()
	if err := c.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, err := c.Recent(ctx, 0); err != nil || len(rows) != 1 || rows[0].SpanCount != 3 {
		t.Fatal(rows, err)
	}
	if got, err := c.Trace(ctx, tid); err != nil || !got.Truncated || len(got.Spans) != 200 || got.Spans[0].Agent != "" || got.Spans[0].Tool != "lookup" {
		t.Fatal("trace metadata", err)
	}
	if err := c.WriteScore(ctx, score); err != nil || writes.Load() != 1 {
		t.Fatal("score write", err)
	}
	if rows, err := c.Scores(ctx, tid); err != nil || len(rows) != 1 || rows[0] != score {
		t.Fatal("score read", err)
	}
}
