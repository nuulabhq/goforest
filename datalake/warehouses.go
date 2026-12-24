package datalake

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/orm"
)

/* ───────────────────────── 1. ClickHouse HTTP Executor ───────────────────────── */

// ClickHouseConfig configures the pure-Go ClickHouse HTTP orm.Executor.
type ClickHouseConfig struct {
	Endpoint   string // e.g. "http://localhost:8123" or "https://xyz.clickhouse.cloud:8443"
	Database   string // default: "default"
	Username   string
	Password   string
	HTTPClient *http.Client
}

// ClickHouseExecutor implements orm.Executor over ClickHouse's native HTTP API.
type ClickHouseExecutor struct {
	cfg    ClickHouseConfig
	client *http.Client
}

// NewClickHouse creates a pure-Go ClickHouse HTTP orm.Executor.
func NewClickHouse(cfg ClickHouseConfig) *ClickHouseExecutor {
	if cfg.Database == "" {
		cfg.Database = "default"
	}
	return &ClickHouseExecutor{cfg: cfg, client: defaultHTTPClient(cfg.HTTPClient)}
}

// OpenClickHouseEngine creates a ready-to-use *orm.Engine targeting ClickHouse.
func OpenClickHouseEngine(cfg ClickHouseConfig, opts ...orm.EngineOption) *orm.Engine {
	return orm.New(NewClickHouse(cfg), orm.ClickHouseDialect{}, opts...)
}

func (c *ClickHouseExecutor) run(ctx context.Context, query string, args []any, wantRows bool) (*ResultSet, error) {
	sqlText := strings.TrimSpace(InterpolateSQL(query, args))
	if wantRows && !strings.Contains(strings.ToUpper(sqlText), " FORMAT ") {
		sqlText += " FORMAT JSONCompact"
	}
	u, err := url.Parse(strings.TrimRight(c.cfg.Endpoint, "/") + "/")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("database", c.cfg.Database)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(sqlText))
	if err != nil {
		return nil, err
	}
	if c.cfg.Username != "" {
		req.Header.Set("X-ClickHouse-User", c.cfg.Username)
	}
	if c.cfg.Password != "" {
		req.Header.Set("X-ClickHouse-Key", c.cfg.Password)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("clickhouse: request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := readBodyLimited(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("clickhouse: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if !wantRows || len(bytes.TrimSpace(body)) == 0 {
		return NewResultSet(nil, nil), nil
	}

	var parsed struct {
		Meta []struct {
			Name string `json:"name"`
		} `json:"meta"`
		Data [][]any `json:"data"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		return nil, fmt.Errorf("clickhouse: decode JSONCompact: %w", err)
	}
	cols := make([]string, len(parsed.Meta))
	for i, m := range parsed.Meta {
		cols[i] = m.Name
	}
	return NewResultSet(cols, parsed.Data), nil
}

func (c *ClickHouseExecutor) Exec(ctx context.Context, query string, args ...any) (orm.ExecResult, error) {
	_, err := c.run(ctx, query, args, false)
	return orm.ExecResult{}, err
}

func (c *ClickHouseExecutor) Query(ctx context.Context, query string, args ...any) (orm.Rows, error) {
	return c.run(ctx, query, args, true)
}

func (c *ClickHouseExecutor) QueryRow(ctx context.Context, query string, args ...any) orm.Row {
	rs, err := c.run(ctx, query, args, true)
	return singleRow{rs: rs, err: err}
}

func (c *ClickHouseExecutor) Begin(context.Context) (orm.TxExecutor, error) {
	return nil, ErrTransactionsUnsupported
}

func (c *ClickHouseExecutor) Close() error { return nil }

/* ───────────────────────── 2. Snowflake SQL REST API v2 Executor ───────────────────────── */

// SnowflakeConfig configures the pure-Go Snowflake SQL REST API v2 orm.Executor.
type SnowflakeConfig struct {
	Endpoint     string // e.g. "https://<account>.snowflakecomputing.com"
	Token        string // OAuth or key-pair JWT Bearer token
	TokenType    string // "KEYPAIR_JWT" or "OAUTH" (optional)
	Database     string
	Schema       string
	Warehouse    string
	Role         string
	TimeoutSecs  int
	PollInterval time.Duration
	HTTPClient   *http.Client
}

// SnowflakeExecutor implements orm.Executor over Snowflake's SQL REST API v2.
type SnowflakeExecutor struct {
	cfg    SnowflakeConfig
	client *http.Client
}

// NewSnowflake creates a pure-Go Snowflake SQL REST API v2 orm.Executor.
func NewSnowflake(cfg SnowflakeConfig) *SnowflakeExecutor {
	if cfg.TimeoutSecs <= 0 {
		cfg.TimeoutSecs = 60
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 250 * time.Millisecond
	}
	return &SnowflakeExecutor{cfg: cfg, client: defaultHTTPClient(cfg.HTTPClient)}
}

// OpenSnowflakeEngine creates a ready-to-use *orm.Engine targeting Snowflake.
func OpenSnowflakeEngine(cfg SnowflakeConfig, opts ...orm.EngineOption) *orm.Engine {
	return orm.New(NewSnowflake(cfg), orm.SnowflakeDialect{}, opts...)
}

type snowflakeResponse struct {
	Code               string `json:"code"`
	Message            string `json:"message"`
	StatementHandle    string `json:"statementHandle"`
	StatementStatusURL string `json:"statementStatusUrl"`
	ResultSetMetaData  struct {
		RowType []struct {
			Name string `json:"name"`
		} `json:"rowType"`
	} `json:"resultSetMetaData"`
	Data [][]any `json:"data"`
}

func (s *SnowflakeExecutor) run(ctx context.Context, query string, args []any) (*ResultSet, error) {
	payload := map[string]any{
		"statement": InterpolateSQL(query, args),
		"timeout":   s.cfg.TimeoutSecs,
	}
	if s.cfg.Database != "" {
		payload["database"] = s.cfg.Database
	}
	if s.cfg.Schema != "" {
		payload["schema"] = s.cfg.Schema
	}
	if s.cfg.Warehouse != "" {
		payload["warehouse"] = s.cfg.Warehouse
	}
	if s.cfg.Role != "" {
		payload["role"] = s.cfg.Role
	}

	rawReq, _ := json.Marshal(payload)
	endpoint := strings.TrimRight(s.cfg.Endpoint, "/") + "/api/v2/statements"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return nil, err
	}
	s.setHeaders(req)

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("snowflake: request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := readBodyLimited(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("snowflake: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var sf snowflakeResponse
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&sf); err != nil {
		return nil, fmt.Errorf("snowflake: decode response: %w", err)
	}

	// Poll when Snowflake returns 202 Accepted (async statement execution).
	for resp.StatusCode == http.StatusAccepted && sf.StatementStatusURL != "" {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(s.cfg.PollInterval):
		}
		pollURL := sf.StatementStatusURL
		if strings.HasPrefix(pollURL, "/") {
			pollURL = strings.TrimRight(s.cfg.Endpoint, "/") + pollURL
		}
		preq, err := http.NewRequestWithContext(ctx, http.MethodGet, pollURL, nil)
		if err != nil {
			return nil, err
		}
		s.setHeaders(preq)
		presp, err := s.client.Do(preq)
		if err != nil {
			return nil, err
		}
		pbody, rerr := readBodyLimited(presp.Body)
		_ = presp.Body.Close()
		if rerr != nil {
			return nil, rerr
		}
		if presp.StatusCode >= 400 {
			return nil, fmt.Errorf("snowflake: poll HTTP %d: %s", presp.StatusCode, strings.TrimSpace(string(pbody)))
		}
		resp.StatusCode = presp.StatusCode
		sf = snowflakeResponse{}
		pdec := json.NewDecoder(bytes.NewReader(pbody))
		pdec.UseNumber()
		if err := pdec.Decode(&sf); err != nil {
			return nil, err
		}
	}

	cols := make([]string, len(sf.ResultSetMetaData.RowType))
	for i, rt := range sf.ResultSetMetaData.RowType {
		cols[i] = rt.Name
	}
	return NewResultSet(cols, sf.Data), nil
}

func (s *SnowflakeExecutor) setHeaders(req *http.Request) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if s.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+s.cfg.Token)
	}
	if s.cfg.TokenType != "" {
		req.Header.Set("X-Snowflake-Authorization-Token-Type", s.cfg.TokenType)
	}
}

func (s *SnowflakeExecutor) Exec(ctx context.Context, query string, args ...any) (orm.ExecResult, error) {
	_, err := s.run(ctx, query, args)
	return orm.ExecResult{}, err
}

func (s *SnowflakeExecutor) Query(ctx context.Context, query string, args ...any) (orm.Rows, error) {
	return s.run(ctx, query, args)
}

func (s *SnowflakeExecutor) QueryRow(ctx context.Context, query string, args ...any) orm.Row {
	rs, err := s.run(ctx, query, args)
	return singleRow{rs: rs, err: err}
}

func (s *SnowflakeExecutor) Begin(context.Context) (orm.TxExecutor, error) {
	return nil, ErrTransactionsUnsupported
}

func (s *SnowflakeExecutor) Close() error { return nil }

/* ───────────────────────── 3. Databricks SQL / Delta Lake Executor ───────────────────────── */

// DatabricksConfig configures the pure-Go Databricks SQL Statement Execution API v2.0 executor.
type DatabricksConfig struct {
	Host         string // e.g. "https://adb-123456.azuredatabricks.net"
	Token        string // Personal Access Token or OAuth Bearer token
	WarehouseID  string // SQL Warehouse ID
	Catalog      string
	Schema       string
	WaitTimeout  string // e.g. "30s" (default "30s")
	PollInterval time.Duration
	HTTPClient   *http.Client
}

// DatabricksExecutor implements orm.Executor over Databricks SQL Statement Execution API v2.0.
type DatabricksExecutor struct {
	cfg    DatabricksConfig
	client *http.Client
}

// NewDatabricks creates a pure-Go Databricks SQL / Delta Lake orm.Executor.
func NewDatabricks(cfg DatabricksConfig) *DatabricksExecutor {
	if cfg.WaitTimeout == "" {
		cfg.WaitTimeout = "30s"
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 250 * time.Millisecond
	}
	return &DatabricksExecutor{cfg: cfg, client: defaultHTTPClient(cfg.HTTPClient)}
}

// OpenDatabricksEngine creates a ready-to-use *orm.Engine targeting Databricks / Delta Lake.
func OpenDatabricksEngine(cfg DatabricksConfig, opts ...orm.EngineOption) *orm.Engine {
	return orm.New(NewDatabricks(cfg), orm.DatabricksDialect{}, opts...)
}

type databricksStmtResp struct {
	StatementID string `json:"statement_id"`
	Status      struct {
		State string `json:"state"` // PENDING, RUNNING, SUCCEEDED, FAILED, CANCELED
		Error *struct {
			Message string `json:"message"`
		} `json:"error,omitempty"`
	} `json:"status"`
	Manifest struct {
		Schema struct {
			Columns []struct {
				Name string `json:"name"`
			} `json:"columns"`
		} `json:"schema"`
	} `json:"manifest"`
	Result struct {
		DataArray [][]any `json:"data_array"`
	} `json:"result"`
}

func (d *DatabricksExecutor) run(ctx context.Context, query string, args []any) (*ResultSet, error) {
	payload := map[string]any{
		"warehouse_id": d.cfg.WarehouseID,
		"statement":    InterpolateSQL(query, args),
		"wait_timeout": d.cfg.WaitTimeout,
		"disposition":  "INLINE",
		"format":       "JSON_ARRAY",
	}
	if d.cfg.Catalog != "" {
		payload["catalog"] = d.cfg.Catalog
	}
	if d.cfg.Schema != "" {
		payload["schema"] = d.cfg.Schema
	}

	raw, _ := json.Marshal(payload)
	base := strings.TrimRight(d.cfg.Host, "/") + "/api/2.0/sql/statements"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if d.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+d.cfg.Token)
	}

	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("databricks: request failed: %w", err)
	}
	body, rerr := readBodyLimited(resp.Body)
	_ = resp.Body.Close()
	if rerr != nil {
		return nil, rerr
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("databricks: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var st databricksStmtResp
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&st); err != nil {
		return nil, fmt.Errorf("databricks: decode response: %w", err)
	}

	for st.Status.State == "PENDING" || st.Status.State == "RUNNING" {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(d.cfg.PollInterval):
		}
		preq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/"+st.StatementID, nil)
		if err != nil {
			return nil, err
		}
		if d.cfg.Token != "" {
			preq.Header.Set("Authorization", "Bearer "+d.cfg.Token)
		}
		presp, err := d.client.Do(preq)
		if err != nil {
			return nil, err
		}
		pbody, perr := readBodyLimited(presp.Body)
		_ = presp.Body.Close()
		if perr != nil {
			return nil, perr
		}
		st = databricksStmtResp{}
		pdec := json.NewDecoder(bytes.NewReader(pbody))
		pdec.UseNumber()
		if err := pdec.Decode(&st); err != nil {
			return nil, err
		}
	}

	if st.Status.State == "FAILED" || st.Status.State == "CANCELED" {
		msg := st.Status.State
		if st.Status.Error != nil && st.Status.Error.Message != "" {
			msg = st.Status.Error.Message
		}
		return nil, fmt.Errorf("databricks: statement %s: %s", st.StatementID, msg)
	}

	cols := make([]string, len(st.Manifest.Schema.Columns))
	for i, c := range st.Manifest.Schema.Columns {
		cols[i] = c.Name
	}
	return NewResultSet(cols, st.Result.DataArray), nil
}

func (d *DatabricksExecutor) Exec(ctx context.Context, query string, args ...any) (orm.ExecResult, error) {
	_, err := d.run(ctx, query, args)
	return orm.ExecResult{}, err
}

func (d *DatabricksExecutor) Query(ctx context.Context, query string, args ...any) (orm.Rows, error) {
	return d.run(ctx, query, args)
}

func (d *DatabricksExecutor) QueryRow(ctx context.Context, query string, args ...any) orm.Row {
	rs, err := d.run(ctx, query, args)
	return singleRow{rs: rs, err: err}
}

func (d *DatabricksExecutor) Begin(context.Context) (orm.TxExecutor, error) {
	return nil, ErrTransactionsUnsupported
}

func (d *DatabricksExecutor) Close() error { return nil }

/* ───────────────────────── 4. Google BigQuery REST v2 Executor ───────────────────────── */

// BigQueryConfig configures the pure-Go Google BigQuery REST API v2 orm.Executor.
type BigQueryConfig struct {
	Endpoint    string // defaults to "https://bigquery.googleapis.com"
	ProjectID   string
	DatasetID   string
	Location    string // e.g. "US", "EU"
	AccessToken string // OAuth2 Bearer token (or use TokenSource)
	TokenSource func(ctx context.Context) (string, error)
	HTTPClient  *http.Client
}

// BigQueryExecutor implements orm.Executor over Google BigQuery's REST API v2.
type BigQueryExecutor struct {
	cfg    BigQueryConfig
	client *http.Client
}

// NewBigQuery creates a pure-Go Google BigQuery REST orm.Executor.
func NewBigQuery(cfg BigQueryConfig) *BigQueryExecutor {
	if cfg.Endpoint == "" {
		cfg.Endpoint = "https://bigquery.googleapis.com"
	}
	return &BigQueryExecutor{cfg: cfg, client: defaultHTTPClient(cfg.HTTPClient)}
}

// OpenBigQueryEngine creates a ready-to-use *orm.Engine targeting Google BigQuery.
func OpenBigQueryEngine(cfg BigQueryConfig, opts ...orm.EngineOption) *orm.Engine {
	return orm.New(NewBigQuery(cfg), orm.BigQueryDialect{}, opts...)
}

func (b *BigQueryExecutor) token(ctx context.Context) (string, error) {
	if b.cfg.TokenSource != nil {
		return b.cfg.TokenSource(ctx)
	}
	return b.cfg.AccessToken, nil
}

func (b *BigQueryExecutor) run(ctx context.Context, query string, args []any) (*ResultSet, error) {
	payload := map[string]any{
		"query":        InterpolateSQL(query, args),
		"useLegacySql": false,
	}
	if b.cfg.DatasetID != "" {
		payload["defaultDataset"] = map[string]string{
			"projectId": b.cfg.ProjectID,
			"datasetId": b.cfg.DatasetID,
		}
	}
	if b.cfg.Location != "" {
		payload["location"] = b.cfg.Location
	}

	raw, _ := json.Marshal(payload)
	u := fmt.Sprintf("%s/bigquery/v2/projects/%s/queries", strings.TrimRight(b.cfg.Endpoint, "/"), url.PathEscape(b.cfg.ProjectID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	tok, err := b.token(ctx)
	if err != nil {
		return nil, fmt.Errorf("bigquery: token: %w", err)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("bigquery: request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := readBodyLimited(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("bigquery: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var bq struct {
		Schema struct {
			Fields []struct {
				Name string `json:"name"`
			} `json:"fields"`
		} `json:"schema"`
		Rows []struct {
			F []struct {
				V any `json:"v"`
			} `json:"f"`
		} `json:"rows"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&bq); err != nil {
		return nil, fmt.Errorf("bigquery: decode response: %w", err)
	}
	cols := make([]string, len(bq.Schema.Fields))
	for i, f := range bq.Schema.Fields {
		cols[i] = f.Name
	}
	rows := make([][]any, len(bq.Rows))
	for i, r := range bq.Rows {
		vals := make([]any, len(r.F))
		for j, cell := range r.F {
			vals[j] = cell.V
		}
		rows[i] = vals
	}
	return NewResultSet(cols, rows), nil
}

func (b *BigQueryExecutor) Exec(ctx context.Context, query string, args ...any) (orm.ExecResult, error) {
	_, err := b.run(ctx, query, args)
	return orm.ExecResult{}, err
}

func (b *BigQueryExecutor) Query(ctx context.Context, query string, args ...any) (orm.Rows, error) {
	return b.run(ctx, query, args)
}

func (b *BigQueryExecutor) QueryRow(ctx context.Context, query string, args ...any) orm.Row {
	rs, err := b.run(ctx, query, args)
	return singleRow{rs: rs, err: err}
}

func (b *BigQueryExecutor) Begin(context.Context) (orm.TxExecutor, error) {
	return nil, ErrTransactionsUnsupported
}

func (b *BigQueryExecutor) Close() error { return nil }
