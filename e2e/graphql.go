package e2e

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/graphql"
)

// GraphQLRequest builds a GraphQL E2E request against the Suite's GraphQL endpoint.
type GraphQLRequest struct {
	suite      *Suite
	path       string
	query      string
	opName     string
	vars       map[string]any
	extensions map[string]any
	headers    map[string]string
}

// GraphQL starts building a GraphQL E2E query or mutation request.
func (s *Suite) GraphQL(query string) *GraphQLRequest {
	return &GraphQLRequest{
		suite:   s,
		path:    s.gqlPath,
		query:   query,
		vars:    make(map[string]any),
		headers: make(map[string]string),
	}
}

func (g *GraphQLRequest) Endpoint(path string) *GraphQLRequest { g.path = path; return g }
func (g *GraphQLRequest) Operation(name string) *GraphQLRequest { g.opName = name; return g }

func (g *GraphQLRequest) Var(k string, v any) *GraphQLRequest {
	g.vars[k] = v
	return g
}

func (g *GraphQLRequest) Vars(m map[string]any) *GraphQLRequest {
	for k, v := range m {
		g.vars[k] = v
	}
	return g
}

func (g *GraphQLRequest) Extensions(ext map[string]any) *GraphQLRequest {
	g.extensions = ext
	return g
}

func (g *GraphQLRequest) Header(k, v string) *GraphQLRequest {
	g.headers[k] = v
	return g
}

// Do executes the GraphQL request over HTTP POST and returns a GraphQLResponse.
func (g *GraphQLRequest) Do() *GraphQLResponse {
	g.suite.t.Helper()
	payload := graphql.Request{
		Query:         g.query,
		OperationName: g.opName,
		Extensions:    g.extensions,
	}
	if len(g.vars) > 0 {
		payload.Variables = g.vars
	}
	req := g.suite.Post(g.path).JSON(payload)
	for k, v := range g.headers {
		req.Header(k, v)
	}
	httpResp := req.Do()
	var parsed graphql.Response
	if err := json.Unmarshal(httpResp.Body, &parsed); err != nil {
		g.suite.t.Fatalf("e2e: GraphQL response is not valid JSON (%s): %v", string(httpResp.Body), err)
	}
	return &GraphQLResponse{
		t:        g.suite.t,
		HTTP:     httpResp,
		Response: &parsed,
	}
}

// GraphQLResponse wraps a GraphQL execution result with chainable E2E assertions.
type GraphQLResponse struct {
	t        testing.TB
	HTTP     *Response
	Response *graphql.Response
}

func (r *GraphQLResponse) ExpectStatus(code int) *GraphQLResponse {
	r.t.Helper()
	r.HTTP.ExpectStatus(code)
	return r
}

func (r *GraphQLResponse) ExpectNoErrors() *GraphQLResponse {
	r.t.Helper()
	if len(r.Response.Errors) > 0 {
		r.t.Fatalf("e2e: expected no GraphQL errors, got %+v", r.Response.Errors)
	}
	return r
}

func (r *GraphQLResponse) ExpectErrorCode(code string) *GraphQLResponse {
	r.t.Helper()
	for _, e := range r.Response.Errors {
		if e.Extensions != nil && strings.EqualFold(stringVal(e.Extensions["code"]), code) {
			return r
		}
	}
	r.t.Fatalf("e2e: expected GraphQL error code %q, got errors: %+v", code, r.Response.Errors)
	return r
}

func (r *GraphQLResponse) ExpectErrorContains(substr string) *GraphQLResponse {
	r.t.Helper()
	for _, e := range r.Response.Errors {
		if strings.Contains(e.Message, substr) {
			return r
		}
	}
	r.t.Fatalf("e2e: expected GraphQL error containing %q, got errors: %+v", substr, r.Response.Errors)
	return r
}

// ExpectDataPath asserts a JSONPath relative to the GraphQL `data` object (e.g. "$.author.name").
func (r *GraphQLResponse) ExpectDataPath(path string, want any) *GraphQLResponse {
	r.t.Helper()
	got, ok := EvalJSONPath(r.Response.Data, path)
	if !ok {
		r.t.Fatalf("e2e: GraphQL data path %q not found in %#v", path, r.Response.Data)
	}
	if !jsonValuesEqual(got, want) {
		r.t.Fatalf("e2e: GraphQL data path %q = %#v, want %#v", path, got, want)
	}
	return r
}

func stringVal(v any) string {
	s, _ := v.(string)
	return s
}
