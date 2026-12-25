package trajectdb

import (
	"context"
	"errors"
	"fmt"
	"math"
)

// Score is a programmatic, versioned evaluation of a specific span. Identity
// includes trace ID, span ID, name and evaluator version. Regrading the same
// span with that identity updates its score. Never put example text in Name.
type Score struct {
	TraceID string  `json:"trace_id"`
	SpanID  string  `json:"span_id"`
	Name    string  `json:"name"`
	Version string  `json:"evaluator_version"`
	Value   float64 `json:"value_num"`
	Pass    bool    `json:"pass"`
}

func (s Score) valid() bool {
	return traceID.MatchString(s.TraceID) && spanID.MatchString(s.SpanID) &&
		identifier.MatchString(s.Name) && identifier.MatchString(s.Version) &&
		!math.IsNaN(s.Value) && s.Value >= 0 && s.Value <= 1
}

// WriteScore verifies a visible span before recording a score. Flush the
// trace exporter first. The credential needs span query and score write access.
func (c *Client) WriteScore(ctx context.Context, s Score) error {
	if !s.valid() {
		return errors.New("trajectdb: supply valid trace and span IDs, metric name, version and score from 0 to 1")
	}
	sql := fmt.Sprintf(`SELECT project_id, trace_id, span_id FROM spans
        WHERE project_id = '%s' AND trace_id = '%s' AND span_id = '%s' LIMIT 1`, c.project, s.TraceID, s.SpanID)
	rows, err := query[Span](ctx, c, sql, 1)
	if err != nil {
		return err
	}
	if len(rows) == 0 || rows[0].ProjectID != c.project || rows[0].TraceID != s.TraceID || rows[0].SpanID != s.SpanID {
		return ErrNotFound
	}
	body := struct {
		Score
		Project string `json:"project_id"`
		Source  string `json:"source"`
	}{s, c.project, "PROGRAMMATIC"}
	var result struct {
		Upserted int `json:"upserted"`
	}
	if err := c.request(ctx, "/api/v1/scores", body, &result); err != nil {
		return err
	}
	if result.Upserted != 1 {
		return errors.New("trajectdb: score write was not acknowledged")
	}
	return nil
}

// Scores returns the latest 100 numeric Forest-style grades on visible spans.
// Constrain both the score's project and the underlying span's visibility.
func (c *Client) Scores(ctx context.Context, id string) ([]Score, error) {
	if !traceID.MatchString(id) {
		return nil, errors.New("trajectdb: invalid trace ID")
	}
	sql := fmt.Sprintf(`SELECT project_id, trace_id, span_id, name, evaluator_version, value_num, pass
        FROM scores WHERE project_id = '%s' AND trace_id = '%s' AND source = 'PROGRAMMATIC'
        AND value_num IS NOT NULL AND pass IS NOT NULL
        AND span_id IN (SELECT span_id FROM spans WHERE project_id = '%s' AND trace_id = '%s')
        ORDER BY created_ns DESC LIMIT 100`, c.project, id, c.project, id)
	type row struct {
		Score
		Project string `json:"project_id"`
	}
	rows, err := query[row](ctx, c, sql, 100)
	if err != nil {
		return nil, err
	}
	scores := make([]Score, len(rows))
	for i, s := range rows {
		if s.Project != c.project || s.TraceID != id || !s.valid() {
			return nil, errors.New("trajectdb: unexpected score result")
		}
		scores[i] = s.Score
	}
	return scores, nil
}
