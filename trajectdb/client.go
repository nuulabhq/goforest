// Package trajectdb connects Forest traces and evaluation scores to TrajectDB.
// It uses OTLP/HTTP for writes and project-filtered, fixed queries for reads.
// The project constraint complements the server's own role and row policies.
package trajectdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"time"

	"github.com/nuulabhq/goforest/internal/telemetryurl"
	"github.com/nuulabhq/goforest/trace"
)

// Config contains server-side settings. Keep APIKey out of user-facing output.
type Config struct {
	URL         string
	ProjectID   string
	APIKey      string `json:"-"`
	ServiceName string
	Timeout     time.Duration
	HTTPClient  *http.Client
}

// Client is safe for concurrent use. Creating a client starts no workers.
type Client struct {
	base, project, key, service string
	http                        *http.Client
}

var (
	identifier = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	traceID    = regexp.MustCompile(`^[0-9a-f]{32}$`)
	spanID     = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// New validates configuration locally. Only loopback URLs may use plaintext HTTP.
func New(cfg Config) (*Client, error) {
	base, err := telemetryurl.Base(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("trajectdb: %w", err)
	}
	if !identifier.MatchString(cfg.ProjectID) {
		return nil, errors.New("trajectdb: supply a project ID using letters, digits, underscores, dots or hyphens")
	}
	if !telemetryurl.Token(cfg.APIKey) {
		return nil, errors.New("trajectdb: API key required, without spaces or control characters")
	}
	if cfg.ServiceName == "" {
		cfg.ServiceName = "forest"
	}
	if !identifier.MatchString(cfg.ServiceName) {
		return nil, errors.New("trajectdb: invalid service name")
	}
	client := http.Client{}
	if cfg.HTTPClient != nil {
		client = *cfg.HTTPClient
	}
	if cfg.Timeout > 0 {
		client.Timeout = cfg.Timeout
	}
	if client.Timeout <= 0 {
		client.Timeout = 10 * time.Second
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: base, project: cfg.ProjectID, key: cfg.APIKey, service: cfg.ServiceName, http: &client}, nil
}

// FromEnv reads TRAJECTDB_URL, TRAJECTDB_PROJECT_ID, TRAJECTDB_API_KEY and
// optionally OTEL_SERVICE_NAME. The URL defaults to the local TrajectDB port.
func FromEnv() (*Client, error) { return fromEnv(os.Getenv("TRAJECTDB_API_KEY")) }

// ReaderFromEnv prefers TRAJECTDB_READ_KEY for CLI and MCP access. Set only
// the read key in processes that should have no write access.
func ReaderFromEnv() (*Client, error) {
	if key := os.Getenv("TRAJECTDB_READ_KEY"); key != "" {
		return fromEnv(key)
	}
	return FromEnv()
}
func fromEnv(key string) (*Client, error) {
	url := os.Getenv("TRAJECTDB_URL")
	if url == "" {
		url = "http://127.0.0.1:4318"
	}
	return New(Config{URL: url, APIKey: key, ProjectID: os.Getenv("TRAJECTDB_PROJECT_ID"), ServiceName: os.Getenv("OTEL_SERVICE_NAME")})
}

// Exporter returns an asynchronous, metadata-only recorder. Call Shutdown to
// drain it, or Flush before querying a just-completed trace. No global state
// is modified.
func (c *Client) Exporter() (*trace.OTLPExporter, error) {
	return trace.NewOTLPExporter(trace.OTLPConfig{
		Endpoint: c.base, Headers: map[string]string{"X-API-Key": c.key},
		ServiceName: c.service, ResourceAttrs: map[string]string{"project_id": c.project, "service_name": c.service},
		Client: c.http, Timeout: c.http.Timeout, AIMetadata: true,
	})
}

// Ready checks the node's readiness, independently of the query grants.
func (c *Client) Ready(ctx context.Context) error {
	var result struct {
		Status string `json:"status"`
	}
	if err := c.request(ctx, "/readyz", nil, &result); err != nil {
		return err
	}
	if result.Status != "ready" {
		return errors.New("trajectdb: server is not ready")
	}
	return nil
}

func (c *Client) request(ctx context.Context, path string, body, out any) error {
	method := http.MethodGet
	var content io.Reader
	if body != nil {
		method = http.MethodPost
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		content = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, content)
	if err != nil {
		return errors.New("trajectdb: invalid request")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if path != "/readyz" {
		req.Header.Set("X-API-Key", c.key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("trajectdb %s: %w", path, context.DeadlineExceeded)
		}
		return fmt.Errorf("trajectdb %s: request failed, check connection settings", path)
	}
	defer resp.Body.Close()
	// A backend message can contain a prompt, SQL text, DSN or key.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("trajectdb %s: HTTP %d %s", path, resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	const maxBytes = 2 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil || len(data) > maxBytes || json.Unmarshal(data, out) != nil {
		return fmt.Errorf("trajectdb %s: invalid or oversized JSON response", path)
	}
	return nil
}
