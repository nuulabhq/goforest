package e2e

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/version"
)

// NewMCPServer creates an agent-first Model Context Protocol (MCP) server
// exposing Forest E2E tools to coding agents (Claude Code, Cursor, Codex, etc.),
// inspired by e2e.com's `e2e mcp` workflow:
//
//   - e2e_inspect_api:     Discover live OpenAPI 3.1 routes & GraphQL SDL
//   - e2e_http_request:    Execute live HTTP calls with cookie-jar persistence
//   - e2e_graphql:         Execute live GraphQL queries & mutations
//   - e2e_list_recordings: Inspect deterministic replay cache entries
//   - e2e_export_go_test:  Export a recorded goal into pure Go E2E test code
func NewMCPServer(suite *Suite, cacheDir ...string) *mcp.Server {
	dir := ""
	if len(cacheDir) > 0 {
		dir = cacheDir[0]
	}
	replayCache := NewReplayCache(dir)
	srv := mcp.NewServer("forest-e2e", version.Release, &mcp.ServerOptions{
		Instructions: "Forest E2E testing server. Inspect the live API, execute HTTP/GraphQL steps, and export verified flows as Go E2E tests.",
	})

	type inspectIn struct{}
	type inspectOut struct {
		BaseURL    string `json:"base_url"`
		OpenAPI    string `json:"openapi,omitempty"`
		GraphQLSDL string `json:"graphql_sdl,omitempty"`
	}
	mcp.AddTool(srv, "e2e_inspect_api", "Discover OpenAPI 3.1 routes and GraphQL SDL on the running Forest server",
		func(_ context.Context, _ inspectIn) (inspectOut, error) {
			out := inspectOut{BaseURL: suite.BaseURL()}
			if resp, err := suite.Get("/openapi.json").DoErr(); err == nil && resp.Status == 200 {
				out.OpenAPI = string(resp.Body)
			}
			if resp, err := suite.Get(suite.gqlPath + "/sdl").DoErr(); err == nil && resp.Status == 200 {
				out.GraphQLSDL = string(resp.Body)
			}
			return out, nil
		}, mcp.ReadOnly())

	type httpIn struct {
		Method  string            `json:"method"`
		Path    string            `json:"path"`
		Headers map[string]string `json:"headers,omitempty"`
		Body    any               `json:"body,omitempty"`
	}
	type httpOut struct {
		Status     int    `json:"status"`
		Body       string `json:"body"`
		DurationMs int64  `json:"duration_ms"`
	}
	mcp.AddTool(srv, "e2e_http_request", "Send a live HTTP request against the E2E server",
		func(_ context.Context, in httpIn) (httpOut, error) {
			method := strings.ToUpper(strings.TrimSpace(in.Method))
			if method == "" {
				method = "GET"
			}
			req := suite.Request(method, in.Path)
			for k, v := range in.Headers {
				req.Header(k, v)
			}
			if in.Body != nil {
				raw, err := json.Marshal(in.Body)
				if err != nil {
					return httpOut{}, err
				}
				req.Body("application/json", raw)
			}
			resp, err := req.DoErr()
			if err != nil {
				return httpOut{}, err
			}
			return httpOut{
				Status:     resp.Status,
				Body:       string(resp.Body),
				DurationMs: resp.Duration.Milliseconds(),
			}, nil
		})

	type gqlIn struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables,omitempty"`
	}
	type gqlOut struct {
		Status int    `json:"status"`
		Body   string `json:"body"`
	}
	mcp.AddTool(srv, "e2e_graphql", "Execute a GraphQL query or mutation against the E2E server",
		func(_ context.Context, in gqlIn) (gqlOut, error) {
			req := suite.Post(suite.gqlPath).JSON(map[string]any{
				"query":     in.Query,
				"variables": in.Variables,
			})
			resp, err := req.DoErr()
			if err != nil {
				return gqlOut{}, err
			}
			return gqlOut{Status: resp.Status, Body: string(resp.Body)}, nil
		})

	type listRecIn struct{}
	type listRecOut struct {
		Recordings []*ReplayRecording `json:"recordings"`
	}
	mcp.AddTool(srv, "e2e_list_recordings", "List deterministic E2E replay cache recordings",
		func(_ context.Context, _ listRecIn) (listRecOut, error) {
			recs, err := replayCache.List()
			return listRecOut{Recordings: recs}, err
		}, mcp.ReadOnly())

	type exportIn struct {
		Goal         string `json:"goal"`
		TestFuncName string `json:"test_func_name,omitempty"`
	}
	type exportOut struct {
		Found bool   `json:"found"`
		Code  string `json:"code,omitempty"`
	}
	mcp.AddTool(srv, "e2e_export_go_test", "Export a cached E2E recording as deterministic Go test code",
		func(_ context.Context, in exportIn) (exportOut, error) {
			rec, ok, err := replayCache.Load(in.Goal)
			if err != nil || !ok {
				return exportOut{Found: false}, err
			}
			return exportOut{
				Found: true,
				Code:  ExportGoTest(in.TestFuncName, rec),
			}, nil
		}, mcp.ReadOnly())

	return srv
}
