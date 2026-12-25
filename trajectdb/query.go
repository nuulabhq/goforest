package trajectdb

import (
	"context"
	"errors"
	"fmt"
	"regexp"
)

// Summary is a single trace aggregated within the configured project.
type Summary struct {
	ProjectID    string  `json:"project_id"`
	TraceID      string  `json:"trace_id"`
	StartNS      int64   `json:"start_ns"`
	EndNS        int64   `json:"end_ns"`
	SpanCount    int     `json:"span_count"`
	Failures     int     `json:"failures"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

// Span exposes execution metadata only. Payloads, errors, free-form span names
// and arbitrary attributes stay in the database.
type Span struct {
	ProjectID        string  `json:"project_id"`
	TraceID          string  `json:"trace_id"`
	SpanID           string  `json:"span_id"`
	ParentID         string  `json:"parent_span_id,omitempty"`
	Kind             string  `json:"kind"`
	Status           string  `json:"status"`
	Agent            string  `json:"agent_name,omitempty"`
	Tool             string  `json:"tool_name,omitempty"`
	Model            string  `json:"model,omitempty"`
	Provider         string  `json:"provider,omitempty"`
	StartNS          int64   `json:"start_ns"`
	DurationMS       float64 `json:"duration_ms"`
	InputTokens      int64   `json:"input_tokens,omitempty"`
	OutputTokens     int64   `json:"output_tokens,omitempty"`
	CacheReadTokens  int64   `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64   `json:"cache_write_tokens,omitempty"`
	ReasoningTokens  int64   `json:"reasoning_tokens,omitempty"`
	CostUSD          float64 `json:"cost_usd,omitempty"`
}

// Trajectory lists spans in start order. Truncated signals an incomplete tree.
type Trajectory struct {
	TraceID   string `json:"trace_id"`
	Spans     []Span `json:"spans"`
	Truncated bool   `json:"truncated"`
}

// ErrNotFound indicates the requested trace or span is not visible to this project.
var ErrNotFound = errors.New("trajectdb: trace or span not found in this project")

func query[T any](ctx context.Context, c *Client, sql string, limit int) ([]T, error) {
	var result struct {
		Rows []T `json:"rows"`
	}
	if err := c.request(ctx, "/api/v1/query", map[string]string{"query": sql}, &result); err != nil {
		return nil, err
	}
	if result.Rows == nil || len(result.Rows) > limit {
		return nil, errors.New("trajectdb: unexpected query result")
	}
	return result.Rows, nil
}

// Recent returns the newest traces in this project. Limit defaults to 10,
// with a maximum of 100. Cost is the sum of reported or inferred span costs.
func (c *Client) Recent(ctx context.Context, limit int) ([]Summary, error) {
	if limit == 0 {
		limit = 10
	}
	if limit < 1 || limit > 100 {
		return nil, errors.New("trajectdb: limit must be 1 to 100")
	}
	// Interpolated identifiers are restricted at construction and at each entry
	// point. This endpoint never accepts SQL or a caller-supplied WHERE clause.
	sql := fmt.Sprintf(`SELECT project_id, trace_id, min(start_ns) AS start_ns,
        max(end_ns) AS end_ns, count(*) AS span_count, sum(input_tokens) AS input_tokens,
        sum(output_tokens) AS output_tokens, sum(cost_usd) AS cost_usd,
        sum(CASE WHEN status = 'ERROR' THEN 1 ELSE 0 END) AS failures
        FROM spans WHERE project_id = '%s' GROUP BY project_id, trace_id
        ORDER BY start_ns DESC LIMIT %d`, c.project, limit)
	rows, err := query[Summary](ctx, c, sql, limit)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.ProjectID != c.project || !traceID.MatchString(r.TraceID) || r.SpanCount <= 0 {
			return nil, errors.New("trajectdb: unexpected trace identity or count")
		}
	}
	return rows, nil
}

var label = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._/@:+-]{0,127}$`)

func safeLabel(s string) string {
	if label.MatchString(s) {
		return s
	}
	return ""
}

// Trace fetches up to 200 projected spans, preserving parent links and order.
func (c *Client) Trace(ctx context.Context, id string) (Trajectory, error) {
	if !traceID.MatchString(id) {
		return Trajectory{}, errors.New("trajectdb: expected a 32-character lowercase hex trace ID")
	}
	const limit = 200
	sql := fmt.Sprintf(`SELECT project_id, trace_id, span_id, parent_span_id,
       kind, status, agent_name, tool_name, model, provider, start_ns, duration_ms,
       input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
       reasoning_tokens, cost_usd FROM spans
       WHERE project_id = '%s' AND trace_id = '%s'
       ORDER BY start_ns ASC, span_id ASC LIMIT %d`, c.project, id, limit+1)
	rows, err := query[Span](ctx, c, sql, limit+1)
	if err != nil {
		return Trajectory{}, err
	}
	if len(rows) == 0 {
		return Trajectory{}, ErrNotFound
	}
	result := Trajectory{TraceID: id, Truncated: len(rows) > limit, Spans: rows[:min(limit, len(rows))]}
	for i := range result.Spans {
		s := &result.Spans[i]
		if s.ProjectID != c.project || s.TraceID != id || !spanID.MatchString(s.SpanID) || (s.ParentID != "" && !spanID.MatchString(s.ParentID)) || !identifier.MatchString(s.Kind) || !identifier.MatchString(s.Status) {
			return Trajectory{}, errors.New("trajectdb: unexpected span identity or status")
		}
		s.Agent, s.Tool, s.Model, s.Provider = safeLabel(s.Agent), safeLabel(s.Tool), safeLabel(s.Model), safeLabel(s.Provider)
	}
	return result, nil
}
