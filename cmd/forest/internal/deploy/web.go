package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

func submitWeb(ctx context.Context, client *http.Client, t Target, revision string) (Result, error) {
	if err := t.Validate(); err != nil {
		return Result{}, err
	}
	if !commitSHA.MatchString(revision) {
		return Result{}, errors.New("deployment needs a full commit SHA")
	}
	switch t.Provider {
	case "railway":
		return submitRailway(ctx, client, t, revision)
	case "render":
		return submitRender(ctx, client, t, revision)
	default:
		return Result{}, errors.New("unsupported deployment provider")
	}
}

func statusWeb(ctx context.Context, client *http.Client, t Target, id string) (Result, error) {
	if err := t.Validate(); err != nil {
		return Result{}, err
	}
	if !webID.MatchString(id) {
		return Result{}, errors.New("invalid deployment ID")
	}
	switch t.Provider {
	case "railway":
		return statusRailway(ctx, client, t, id)
	case "render":
		return statusRender(ctx, client, t, id)
	default:
		return Result{}, errors.New("unsupported deployment provider")
	}
}

func webCredentials(provider string) error {
	_, _, err := webAuth(provider)
	return err
}

func webAuth(provider string) (string, string, error) {
	switch provider {
	case "railway":
		// Prefer the environment-scoped token if both are available.
		if token := strings.TrimSpace(os.Getenv("RAILWAY_TOKEN")); token != "" {
			return "Project-Access-Token", token, nil
		}
		if token := strings.TrimSpace(os.Getenv("RAILWAY_API_TOKEN")); token != "" {
			return "Authorization", "Bearer " + token, nil
		}
		return "", "", errors.New("set RAILWAY_TOKEN or RAILWAY_API_TOKEN")
	case "render":
		if token := strings.TrimSpace(os.Getenv("RENDER_API_KEY")); token != "" {
			return "Authorization", "Bearer " + token, nil
		}
		return "", "", errors.New("set RENDER_API_KEY")
	default:
		return "", "", errors.New("unsupported deployment provider")
	}
}

// Call only fixed provider URLs. Keep credentials, raw errors, and arbitrary
// provider output (such as commit messages) out of the CLI and MCP responses.
func webRequest(ctx context.Context, client *http.Client, provider, method, endpoint string, payload any) ([]byte, error) {
	key, token, err := webAuth(provider)
	if err != nil {
		return nil, err
	}
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("%s: cannot encode request", provider)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid request", provider)
	}
	req.Header.Set(key, token)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if client == nil {
		client = http.DefaultClient
	}
	c := *client
	if c.Timeout == 0 {
		c.Timeout = 30 * time.Second
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("%s: %w", provider, context.DeadlineExceeded)
		}
		return nil, fmt.Errorf("%s: request failed, check connectivity and deployment history before retrying", provider)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s: HTTP %d %s", provider, resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	const limit = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit {
		return nil, fmt.Errorf("%s: incomplete or oversized API response", provider)
	}
	// Render can acknowledge a queued deployment with no response body.
	if provider == "render" && method == http.MethodPost && resp.StatusCode == http.StatusAccepted && len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("%s: invalid API response", provider)
	}
	return raw, nil
}
