package datalake

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/orm"
)

/* ───────────────────────── 5. Trino / Presto HTTP Executor ───────────────────────── */

// TrinoConfig configures the pure-Go Trino / Presto HTTP /v1/statement orm.Executor.
type TrinoConfig struct {
	Endpoint   string // e.g. "http://localhost:8080"
	User       string // defaults to "forest"
	Password   string // optional Basic auth
	Token      string // optional Bearer auth
	Catalog    string // e.g. "iceberg", "hive", "delta", "memory"
	Schema     string // e.g. "default"
	HTTPClient *http.Client
}

// TrinoExecutor implements orm.Executor over Trino's native HTTP /v1/statement protocol.
type TrinoExecutor struct {
	cfg    TrinoConfig
	client *http.Client
}

// NewTrino creates a pure-Go Trino / Presto orm.Executor.
func NewTrino(cfg TrinoConfig) *TrinoExecutor {
	if cfg.User == "" {
		cfg.User = "forest"
	}
	return &TrinoExecutor{cfg: cfg, client: defaultHTTPClient(cfg.HTTPClient)}
}

// OpenTrinoEngine creates a ready-to-use *orm.Engine targeting Trino / Presto.
func OpenTrinoEngine(cfg TrinoConfig, opts ...orm.EngineOption) *orm.Engine {
	return orm.New(NewTrino(cfg), orm.TrinoDialect{}, opts...)
}

type trinoPage struct {
	NextURI string `json:"nextUri"`
	Columns []struct {
		Name string `json:"name"`
	} `json:"columns"`
	Data  [][]any `json:"data"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (t *TrinoExecutor) setHeaders(req *http.Request) {
	req.Header.Set("X-Trino-User", t.cfg.User)
	if t.cfg.Catalog != "" {
		req.Header.Set("X-Trino-Catalog", t.cfg.Catalog)
	}
	if t.cfg.Schema != "" {
		req.Header.Set("X-Trino-Schema", t.cfg.Schema)
	}
	if t.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+t.cfg.Token)
	} else if t.cfg.Password != "" {
		req.Header.Set("Authorization", basicAuthHeader(t.cfg.User, t.cfg.Password))
	}
}

func (t *TrinoExecutor) run(ctx context.Context, query string, args []any) (*ResultSet, error) {
	stmt := InterpolateSQL(query, args)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.cfg.Endpoint, "/")+"/v1/statement", strings.NewReader(stmt))
	if err != nil {
		return nil, err
	}
	t.setHeaders(req)

	var cols []string
	var rows [][]any

	nextReq := req
	for nextReq != nil {
		resp, err := t.client.Do(nextReq)
		if err != nil {
			return nil, fmt.Errorf("trino: request failed: %w", err)
		}
		body, rerr := readBodyLimited(resp.Body)
		_ = resp.Body.Close()
		if rerr != nil {
			return nil, rerr
		}
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("trino: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		var page trinoPage
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if err := dec.Decode(&page); err != nil {
			return nil, fmt.Errorf("trino: decode page: %w", err)
		}
		if page.Error != nil {
			return nil, fmt.Errorf("trino: %s", page.Error.Message)
		}
		if len(cols) == 0 && len(page.Columns) > 0 {
			cols = make([]string, len(page.Columns))
			for i, c := range page.Columns {
				cols[i] = c.Name
			}
		}
		if len(page.Data) > 0 {
			rows = append(rows, page.Data...)
		}
		if page.NextURI == "" {
			break
		}
		nextReq, err = http.NewRequestWithContext(ctx, http.MethodGet, page.NextURI, nil)
		if err != nil {
			return nil, err
		}
		t.setHeaders(nextReq)
	}
	return NewResultSet(cols, rows), nil
}

func (t *TrinoExecutor) Exec(ctx context.Context, query string, args ...any) (orm.ExecResult, error) {
	_, err := t.run(ctx, query, args)
	return orm.ExecResult{}, err
}
func (t *TrinoExecutor) Query(ctx context.Context, query string, args ...any) (orm.Rows, error) {
	return t.run(ctx, query, args)
}
func (t *TrinoExecutor) QueryRow(ctx context.Context, query string, args ...any) orm.Row {
	rs, err := t.run(ctx, query, args)
	return singleRow{rs: rs, err: err}
}
func (t *TrinoExecutor) Begin(context.Context) (orm.TxExecutor, error) {
	return nil, ErrTransactionsUnsupported
}
func (t *TrinoExecutor) Close() error { return nil }

/* ───────────────────────── 6. AWS Athena Pure-Go SigV4 Executor ───────────────────────── */

// AthenaConfig configures the pure-Go AWS Athena orm.Executor (zero AWS SDK deps).
type AthenaConfig struct {
	Endpoint       string // defaults to "https://athena.<Region>.amazonaws.com"
	Region         string // e.g. "us-east-1"
	AccessKeyID    string
	SecretAccessKey string
	SessionToken   string
	Database       string
	WorkGroup      string
	OutputLocation string // e.g. "s3://my-athena-results/prefix/"
	PollInterval   time.Duration
	HTTPClient     *http.Client
}

// AthenaExecutor implements orm.Executor over AWS Athena's JSON-RPC SigV4 API.
type AthenaExecutor struct {
	cfg    AthenaConfig
	client *http.Client
}

// NewAthena creates a pure-Go AWS Athena orm.Executor.
func NewAthena(cfg AthenaConfig) *AthenaExecutor {
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if cfg.Endpoint == "" {
		cfg.Endpoint = fmt.Sprintf("https://athena.%s.amazonaws.com", cfg.Region)
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 250 * time.Millisecond
	}
	return &AthenaExecutor{cfg: cfg, client: defaultHTTPClient(cfg.HTTPClient)}
}

// OpenAthenaEngine creates a ready-to-use *orm.Engine targeting AWS Athena.
func OpenAthenaEngine(cfg AthenaConfig, opts ...orm.EngineOption) *orm.Engine {
	return orm.New(NewAthena(cfg), orm.AthenaDialect{}, opts...)
}

func (a *AthenaExecutor) rpc(ctx context.Context, target string, payload any, out any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.Endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "AmazonAthena."+target)
	signAWSv4(req, raw, a.cfg.AccessKeyID, a.cfg.SecretAccessKey, a.cfg.SessionToken, a.cfg.Region, "athena", time.Now())

	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("athena.%s: %w", target, err)
	}
	defer resp.Body.Close()
	body, err := readBodyLimited(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("athena.%s HTTP %d: %s", target, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if out != nil {
		return json.Unmarshal(body, out)
	}
	return nil
}

func (a *AthenaExecutor) run(ctx context.Context, query string, args []any, fetchRows bool) (*ResultSet, error) {
	startReq := map[string]any{
		"QueryString": InterpolateSQL(query, args),
	}
	if a.cfg.Database != "" {
		startReq["QueryExecutionContext"] = map[string]string{"Database": a.cfg.Database}
	}
	if a.cfg.WorkGroup != "" {
		startReq["WorkGroup"] = a.cfg.WorkGroup
	}
	if a.cfg.OutputLocation != "" {
		startReq["ResultConfiguration"] = map[string]string{"OutputLocation": a.cfg.OutputLocation}
	}

	var startResp struct {
		QueryExecutionId string `json:"QueryExecutionId"`
	}
	if err := a.rpc(ctx, "StartQueryExecution", startReq, &startResp); err != nil {
		return nil, err
	}

	// Poll GetQueryExecution until terminal state.
	for {
		var statusResp struct {
			QueryExecution struct {
				Status struct {
					State             string `json:"State"`
					StateChangeReason string `json:"StateChangeReason"`
				} `json:"Status"`
			} `json:"QueryExecution"`
		}
		if err := a.rpc(ctx, "GetQueryExecution", map[string]string{"QueryExecutionId": startResp.QueryExecutionId}, &statusResp); err != nil {
			return nil, err
		}
		switch statusResp.QueryExecution.Status.State {
		case "SUCCEEDED":
			goto done
		case "FAILED", "CANCELLED":
			return nil, fmt.Errorf("athena: query %s %s: %s",
				startResp.QueryExecutionId,
				statusResp.QueryExecution.Status.State,
				statusResp.QueryExecution.Status.StateChangeReason)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(a.cfg.PollInterval):
		}
	}

done:
	if !fetchRows {
		return NewResultSet(nil, nil), nil
	}

	var resResp struct {
		ResultSet struct {
			ResultSetMetadata struct {
				ColumnInfo []struct {
					Name string `json:"Name"`
				} `json:"ColumnInfo"`
			} `json:"ResultSetMetadata"`
			Rows []struct {
				Data []struct {
					VarCharValue *string `json:"VarCharValue"`
				} `json:"Data"`
			} `json:"Rows"`
		} `json:"ResultSet"`
	}
	if err := a.rpc(ctx, "GetQueryResults", map[string]string{"QueryExecutionId": startResp.QueryExecutionId}, &resResp); err != nil {
		return nil, err
	}

	cols := make([]string, len(resResp.ResultSet.ResultSetMetadata.ColumnInfo))
	for i, ci := range resResp.ResultSet.ResultSetMetadata.ColumnInfo {
		cols[i] = ci.Name
	}

	// Athena returns the header row as Rows[0] for SELECT statements.
	startRow := 0
	if len(resResp.ResultSet.Rows) > 0 && len(cols) > 0 && isAthenaHeaderRow(resResp.ResultSet.Rows[0].Data, cols) {
		startRow = 1
	}
	rows := make([][]any, 0, max(0, len(resResp.ResultSet.Rows)-startRow))
	for _, r := range resResp.ResultSet.Rows[startRow:] {
		vals := make([]any, len(r.Data))
		for j, cell := range r.Data {
			if cell.VarCharValue != nil {
				vals[j] = *cell.VarCharValue
			}
		}
		rows = append(rows, vals)
	}
	return NewResultSet(cols, rows), nil
}

func isAthenaHeaderRow(cells []struct {
	VarCharValue *string `json:"VarCharValue"`
}, cols []string) bool {
	if len(cells) != len(cols) {
		return false
	}
	for i, c := range cols {
		if cells[i].VarCharValue == nil || *cells[i].VarCharValue != c {
			return false
		}
	}
	return true
}

func (a *AthenaExecutor) Exec(ctx context.Context, query string, args ...any) (orm.ExecResult, error) {
	_, err := a.run(ctx, query, args, false)
	return orm.ExecResult{}, err
}
func (a *AthenaExecutor) Query(ctx context.Context, query string, args ...any) (orm.Rows, error) {
	return a.run(ctx, query, args, true)
}
func (a *AthenaExecutor) QueryRow(ctx context.Context, query string, args ...any) orm.Row {
	rs, err := a.run(ctx, query, args, true)
	return singleRow{rs: rs, err: err}
}
func (a *AthenaExecutor) Begin(context.Context) (orm.TxExecutor, error) {
	return nil, ErrTransactionsUnsupported
}
func (a *AthenaExecutor) Close() error { return nil }

/* ───────────────────────── 7. Turso / libSQL Hrana v2 HTTP Executor ───────────────────────── */

// TursoConfig configures the pure-Go Turso / libSQL Hrana v2 HTTP orm.Executor.
type TursoConfig struct {
	URL        string // e.g. "https://<db>-<org>.turso.io" (or libsql:// automatically mapped to https://)
	AuthToken  string
	HTTPClient *http.Client
}

// TursoExecutor implements orm.Executor over libSQL's Hrana v2 HTTP /v2/pipeline API.
type TursoExecutor struct {
	endpoint string
	token    string
	client   *http.Client
}

// NewTurso creates a pure-Go Turso / libSQL HTTP orm.Executor.
func NewTurso(cfg TursoConfig) *TursoExecutor {
	ep := strings.TrimRight(cfg.URL, "/")
	if strings.HasPrefix(ep, "libsql://") {
		ep = "https://" + strings.TrimPrefix(ep, "libsql://")
	}
	return &TursoExecutor{
		endpoint: ep + "/v2/pipeline",
		token:    cfg.AuthToken,
		client:   defaultHTTPClient(cfg.HTTPClient),
	}
}

// OpenTursoEngine creates a ready-to-use *orm.Engine targeting Turso / libSQL.
func OpenTursoEngine(cfg TursoConfig, opts ...orm.EngineOption) *orm.Engine {
	return orm.New(NewTurso(cfg), orm.TursoDialect{}, opts...)
}

func hranaArg(v any) map[string]any {
	if v == nil {
		return map[string]any{"type": "null"}
	}
	switch x := v.(type) {
	case int:
		return map[string]any{"type": "integer", "value": fmt.Sprintf("%d", x)}
	case int64:
		return map[string]any{"type": "integer", "value": fmt.Sprintf("%d", x)}
	case float64:
		return map[string]any{"type": "float", "value": x}
	case bool:
		if x {
			return map[string]any{"type": "integer", "value": "1"}
		}
		return map[string]any{"type": "integer", "value": "0"}
	case time.Time:
		return map[string]any{"type": "text", "value": x.UTC().Format(time.RFC3339Nano)}
	default:
		return map[string]any{"type": "text", "value": toString(v)}
	}
}

func (t *TursoExecutor) execute(ctx context.Context, query string, args []any) (*ResultSet, orm.ExecResult, error) {
	hArgs := make([]map[string]any, len(args))
	for i, a := range args {
		hArgs[i] = hranaArg(a)
	}
	reqBody := map[string]any{
		"requests": []any{
			map[string]any{
				"type": "execute",
				"stmt": map[string]any{
					"sql":  query,
					"args": hArgs,
				},
			},
			map[string]any{"type": "close"},
		},
	}
	raw, _ := json.Marshal(reqBody)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, orm.ExecResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if t.token != "" {
		req.Header.Set("Authorization", "Bearer "+t.token)
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, orm.ExecResult{}, fmt.Errorf("turso: request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := readBodyLimited(resp.Body)
	if err != nil {
		return nil, orm.ExecResult{}, err
	}
	if resp.StatusCode >= 400 {
		return nil, orm.ExecResult{}, fmt.Errorf("turso: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Results []struct {
			Type  string `json:"type"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error,omitempty"`
			Response struct {
				Result struct {
					Cols []struct {
						Name string `json:"name"`
					} `json:"cols"`
					Rows [][]struct {
						Type  string `json:"type"`
						Value any    `json:"value"`
					} `json:"rows"`
					AffectedRowCount int64  `json:"affected_row_count"`
					LastInsertRowID  string `json:"last_insert_rowid"`
				} `json:"result"`
			} `json:"response"`
		} `json:"results"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		return nil, orm.ExecResult{}, fmt.Errorf("turso: decode response: %w", err)
	}
	if len(parsed.Results) == 0 {
		return NewResultSet(nil, nil), orm.ExecResult{}, nil
	}
	first := parsed.Results[0]
	if first.Type == "error" && first.Error != nil {
		return nil, orm.ExecResult{}, fmt.Errorf("turso: %s", first.Error.Message)
	}
	r := first.Response.Result
	cols := make([]string, len(r.Cols))
	for i, c := range r.Cols {
		cols[i] = c.Name
	}
	rows := make([][]any, len(r.Rows))
	for i, row := range r.Rows {
		vals := make([]any, len(row))
		for j, cell := range row {
			if cell.Type == "null" {
				vals[j] = nil
			} else {
				vals[j] = cell.Value
			}
		}
		rows[i] = vals
	}
	var lastID int64
	if r.LastInsertRowID != "" {
		lastID, _ = toInt64(r.LastInsertRowID)
	}
	return NewResultSet(cols, rows), orm.ExecResult{RowsAffected: r.AffectedRowCount, LastInsertID: lastID}, nil
}

func (t *TursoExecutor) Exec(ctx context.Context, query string, args ...any) (orm.ExecResult, error) {
	_, er, err := t.execute(ctx, query, args)
	return er, err
}
func (t *TursoExecutor) Query(ctx context.Context, query string, args ...any) (orm.Rows, error) {
	rs, _, err := t.execute(ctx, query, args)
	return rs, err
}
func (t *TursoExecutor) QueryRow(ctx context.Context, query string, args ...any) orm.Row {
	rs, _, err := t.execute(ctx, query, args)
	return singleRow{rs: rs, err: err}
}
func (t *TursoExecutor) Begin(context.Context) (orm.TxExecutor, error) {
	return nil, ErrTransactionsUnsupported
}
func (t *TursoExecutor) Close() error { return nil }

/* ───────────────────────── 8. Cloudflare D1 REST Executor ───────────────────────── */

// CloudflareD1Config configures the pure-Go Cloudflare D1 REST orm.Executor.
type CloudflareD1Config struct {
	Endpoint   string // defaults to "https://api.cloudflare.com"
	AccountID  string
	DatabaseID string
	APIToken   string
	HTTPClient *http.Client
}

// CloudflareD1Executor implements orm.Executor over Cloudflare's D1 REST API.
type CloudflareD1Executor struct {
	endpoint string
	token    string
	client   *http.Client
}

// NewCloudflareD1 creates a pure-Go Cloudflare D1 REST orm.Executor.
func NewCloudflareD1(cfg CloudflareD1Config) *CloudflareD1Executor {
	base := cfg.Endpoint
	if base == "" {
		base = "https://api.cloudflare.com"
	}
	ep := fmt.Sprintf("%s/client/v4/accounts/%s/d1/database/%s/query",
		strings.TrimRight(base, "/"), url.PathEscape(cfg.AccountID), url.PathEscape(cfg.DatabaseID))
	return &CloudflareD1Executor{
		endpoint: ep,
		token:    cfg.APIToken,
		client:   defaultHTTPClient(cfg.HTTPClient),
	}
}

// OpenCloudflareD1Engine creates a ready-to-use *orm.Engine targeting Cloudflare D1.
func OpenCloudflareD1Engine(cfg CloudflareD1Config, opts ...orm.EngineOption) *orm.Engine {
	return orm.New(NewCloudflareD1(cfg), orm.CloudflareD1Dialect{}, opts...)
}

func (d *CloudflareD1Executor) execute(ctx context.Context, query string, args []any) (*ResultSet, orm.ExecResult, error) {
	payload := map[string]any{"sql": query}
	if len(args) > 0 {
		payload["params"] = args
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, orm.ExecResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if d.token != "" {
		req.Header.Set("Authorization", "Bearer "+d.token)
	}

	resp, err := d.client.Do(req)
	if err != nil {
		return nil, orm.ExecResult{}, fmt.Errorf("cloudflare-d1: request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := readBodyLimited(resp.Body)
	if err != nil {
		return nil, orm.ExecResult{}, err
	}
	if resp.StatusCode >= 400 {
		return nil, orm.ExecResult{}, fmt.Errorf("cloudflare-d1: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Success bool `json:"success"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
		Result []struct {
			Results []map[string]any `json:"results"`
			Meta    struct {
				Changes   int64 `json:"changes"`
				LastRowID int64 `json:"last_row_id"`
			} `json:"meta"`
		} `json:"result"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		return nil, orm.ExecResult{}, fmt.Errorf("cloudflare-d1: decode response: %w", err)
	}
	if !parsed.Success && len(parsed.Errors) > 0 {
		return nil, orm.ExecResult{}, fmt.Errorf("cloudflare-d1: %s", parsed.Errors[0].Message)
	}
	if len(parsed.Result) == 0 {
		return NewResultSet(nil, nil), orm.ExecResult{}, nil
	}
	r := parsed.Result[0]
	var cols []string
	var rows [][]any
	if len(r.Results) > 0 {
		for k := range r.Results[0] {
			cols = append(cols, k)
		}
		// Preserve deterministic column ordering.
		sortStrings(cols)
		rows = make([][]any, len(r.Results))
		for i, rec := range r.Results {
			vals := make([]any, len(cols))
			for j, c := range cols {
				vals[j] = rec[c]
			}
			rows[i] = vals
		}
	}
	return NewResultSet(cols, rows), orm.ExecResult{RowsAffected: r.Meta.Changes, LastInsertID: r.Meta.LastRowID}, nil
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j-1] > s[j]; j-- {
			s[j-1], s[j] = s[j], s[j-1]
		}
	}
}

func (d *CloudflareD1Executor) Exec(ctx context.Context, query string, args ...any) (orm.ExecResult, error) {
	_, er, err := d.execute(ctx, query, args)
	return er, err
}
func (d *CloudflareD1Executor) Query(ctx context.Context, query string, args ...any) (orm.Rows, error) {
	rs, _, err := d.execute(ctx, query, args)
	return rs, err
}
func (d *CloudflareD1Executor) QueryRow(ctx context.Context, query string, args ...any) orm.Row {
	rs, _, err := d.execute(ctx, query, args)
	return singleRow{rs: rs, err: err}
}
func (d *CloudflareD1Executor) Begin(context.Context) (orm.TxExecutor, error) {
	return nil, ErrTransactionsUnsupported
}
func (d *CloudflareD1Executor) Close() error { return nil }

/* ───────────────────────── 9. Apache Iceberg REST Catalog Client ───────────────────────── */

// IcebergRESTConfig configures the pure-Go Apache Iceberg REST Catalog client
// (compatible with AWS Glue Iceberg REST, Polaris, Tabular, Lakekeeper, Nessie, Unity Catalog).
type IcebergRESTConfig struct {
	URI        string // e.g. "https://catalog.example.com"
	Prefix     string // optional catalog prefix (e.g. "v1/warehouse")
	Token      string // Bearer OAuth token
	HTTPClient *http.Client
}

// IcebergTableIdentifier identifies a table in an Iceberg namespace.
type IcebergTableIdentifier struct {
	Namespace []string `json:"namespace"`
	Name      string   `json:"name"`
}

// IcebergSnapshot describes an immutable snapshot in an Iceberg table's history.
type IcebergSnapshot struct {
	SnapshotID  int64             `json:"snapshot-id"`
	ParentID    int64             `json:"parent-snapshot-id,omitempty"`
	TimestampMs int64             `json:"timestamp-ms"`
	Summary     map[string]string `json:"summary,omitempty"`
}

// IcebergTableMetadata contains loaded metadata for an Iceberg table.
type IcebergTableMetadata struct {
	MetadataLocation string `json:"metadata-location"`
	Metadata         struct {
		FormatVersion     int               `json:"format-version"`
		TableUUID         string            `json:"table-uuid"`
		Location          string            `json:"location"`
		CurrentSnapshotID int64             `json:"current-snapshot-id"`
		Snapshots         []IcebergSnapshot `json:"snapshots"`
		Properties        map[string]string `json:"properties"`
	} `json:"metadata"`
}

// IcebergRESTClient speaks the official Apache Iceberg REST Catalog OpenAPI spec.
type IcebergRESTClient struct {
	base   string
	token  string
	client *http.Client
}

// NewIcebergREST creates a pure-Go Apache Iceberg REST Catalog client.
func NewIcebergREST(cfg IcebergRESTConfig) *IcebergRESTClient {
	base := strings.TrimRight(cfg.URI, "/") + "/v1"
	if p := strings.Trim(cfg.Prefix, "/"); p != "" {
		base += "/" + p
	}
	return &IcebergRESTClient{
		base:   base,
		token:  cfg.Token,
		client: defaultHTTPClient(cfg.HTTPClient),
	}
}

func (c *IcebergRESTClient) doJSON(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("iceberg-rest: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	rb, err := readBodyLimited(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("iceberg-rest: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rb)))
	}
	if out != nil && len(bytes.TrimSpace(rb)) > 0 {
		return json.Unmarshal(rb, out)
	}
	return nil
}

// ListNamespaces lists all namespaces in the Iceberg catalog.
func (c *IcebergRESTClient) ListNamespaces(ctx context.Context) ([][]string, error) {
	var resp struct {
		Namespaces [][]string `json:"namespaces"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/namespaces", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Namespaces, nil
}

// CreateNamespace creates a new Iceberg namespace with optional properties.
func (c *IcebergRESTClient) CreateNamespace(ctx context.Context, ns []string, props map[string]string) error {
	return c.doJSON(ctx, http.MethodPost, "/namespaces", map[string]any{
		"namespace":  ns,
		"properties": props,
	}, nil)
}

// ListTables lists all tables under namespace ns.
func (c *IcebergRESTClient) ListTables(ctx context.Context, ns string) ([]IcebergTableIdentifier, error) {
	var resp struct {
		Identifiers []IcebergTableIdentifier `json:"identifiers"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/namespaces/"+url.PathEscape(ns)+"/tables", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Identifiers, nil
}

// LoadTable fetches full table metadata (location, format version, snapshots, properties).
func (c *IcebergRESTClient) LoadTable(ctx context.Context, ns, table string) (*IcebergTableMetadata, error) {
	var meta IcebergTableMetadata
	path := fmt.Sprintf("/namespaces/%s/tables/%s", url.PathEscape(ns), url.PathEscape(table))
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}

// DropTable deletes a table from the Iceberg catalog (with optional purge).
func (c *IcebergRESTClient) DropTable(ctx context.Context, ns, table string, purge bool) error {
	path := fmt.Sprintf("/namespaces/%s/tables/%s", url.PathEscape(ns), url.PathEscape(table))
	if purge {
		path += "?purgeRequested=true"
	}
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil)
}
