package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

const webSHA = "0123456789abcdef0123456789abcdef01234567"

type webTransport func(*http.Request) (*http.Response, error)

func (f webTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func webResponse(status int, raw string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(raw)),
	}
}

func webFixture(status int, raw string) *http.Client {
	return &http.Client{Transport: webTransport(func(*http.Request) (*http.Response, error) {
		return webResponse(status, raw), nil
	})}
}

func TestWebRejectsInvalidInputsBeforeSending(t *testing.T) {
	t.Setenv("RAILWAY_TOKEN", " ")
	t.Setenv("RAILWAY_API_TOKEN", "")
	t.Setenv("RENDER_API_KEY", "")
	client := &http.Client{Transport: webTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid request reached the transport")
		return nil, nil
	})}
	railway := Target{Provider: "railway", Service: "svc", Environment: "env"}
	render := Target{Provider: "render", Service: "srv-abc"}
	for _, target := range []Target{railway, render} {
		if webCredentials(target.Provider) == nil {
			t.Fatal("missing credentials accepted")
		}
		if _, err := submitWeb(t.Context(), client, target, webSHA); err == nil {
			t.Fatal("submitted without credentials")
		}
	}
	t.Setenv("RAILWAY_TOKEN", "railway-secret")
	t.Setenv("RENDER_API_KEY", "render-secret")
	for _, target := range []Target{
		{Provider: "render", Service: "../tokens"},
		{Provider: "railway", Service: "svc"},
		{Provider: "unknown", Service: "svc"},
	} {
		if _, err := submitWeb(t.Context(), client, target, webSHA); err == nil {
			t.Errorf("accepted invalid target %+v", target)
		}
	}
	for _, target := range []Target{railway, render} {
		if _, err := submitWeb(t.Context(), client, target, "HEAD"); err == nil {
			t.Fatal("accepted a branch name")
		}
		for _, id := range []string{"", "..", "/a", "one?two", "abc%2fdef"} {
			if _, err := statusWeb(t.Context(), client, target, id); err == nil {
				t.Errorf("accepted invalid deployment ID %q", id)
			}
		}
	}
}

func TestWebRedirectDoesNotForwardCredentials(t *testing.T) {
	t.Setenv("RAILWAY_TOKEN", "secret")
	calls := 0
	client := &http.Client{Transport: webTransport(func(*http.Request) (*http.Response, error) {
		calls++
		resp := webResponse(http.StatusTemporaryRedirect, "")
		resp.Header.Set("Location", "https://other.example/secret")
		return resp, nil
	})}
	_, err := submitWeb(t.Context(), client, Target{Provider: "railway", Service: "svc", Environment: "env"}, webSHA)
	if err == nil || calls != 1 || client.CheckRedirect != nil {
		t.Fatalf("redirect policy failure, calls=%d err=%v", calls, err)
	}
}

func TestWebBoundedErrors(t *testing.T) {
	t.Setenv("RENDER_API_KEY", "secret")
	target := Target{Provider: "render", Service: "srv-abc"}
	for _, tc := range []struct {
		code int
		raw  string
	}{
		{400, `{"message":"secret"}`},
		{401, "secret"},
		{429, "secret"},
		{500, "secret"},
		{201, ""},
		{200, `{"id":"dep-xyz"}` + strings.Repeat(" ", 1<<20)},
		{201, `{"id":"dep-xyz"}secret`},
		{201, `{"id":"../secret"}`},
		{201, `{"id":"dep-xyz","status":"secret"}`},
		{201, `{"id":"dep-xyz","status":"live","commit":{"id":"secret"}}`},
	} {
		_, err := submitWeb(t.Context(), webFixture(tc.code, tc.raw), target, webSHA)
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("unexpected error for %d: %v", tc.code, err)
		}
	}
	client := &http.Client{Transport: webTransport(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("connection error %s", r.Header.Get("Authorization"))
	})}
	_, err := submitWeb(t.Context(), client, target, webSHA)
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("unexpected transport error %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := submitWeb(ctx, client, target, webSHA); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
}

func TestRailwayRequest(t *testing.T) {
	t.Setenv("RAILWAY_API_TOKEN", "api-key")
	t.Setenv("RAILWAY_TOKEN", "project-key")
	target := Target{Provider: "railway", Service: "svc", Environment: "env"}
	client := &http.Client{Transport: webTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != "POST" || req.URL.String() != "https://backboard.railway.com/graphql/v2" || req.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("bad Railway request %s %s", req.Method, req.URL)
		}
		var p struct {
			Query     string
			Variables map[string]string
		}
		if err := json.NewDecoder(req.Body).Decode(&p); err != nil {
			t.Fatal(err)
		}
		v := p.Variables
		if strings.HasPrefix(p.Query, "mutation ") {
			if req.Header.Get("Project-Access-Token") != "project-key" || req.Header.Get("Authorization") != "" {
				t.Fatal("project credentials missing or multiple credentials sent")
			}
			if !strings.Contains(p.Query, "serviceInstanceDeployV2(") || !strings.Contains(p.Query, "commitSha: $commitSha") ||
				v["serviceId"] != "svc" || v["environmentId"] != "env" || v["commitSha"] != webSHA {
				t.Fatalf("incorrect mutation %+v", p)
			}
			return webResponse(200, `{"data":{"serviceInstanceDeployV2":"dep"}}`), nil
		}
		if req.Header.Get("Authorization") != "Bearer api-key" || req.Header.Get("Project-Access-Token") != "" {
			t.Fatal("expected only the bearer token")
		}
		if !strings.Contains(p.Query, "deployment(id: $id)") || v["id"] != "dep" {
			t.Fatalf("wrong status query %+v", p)
		}
		return webResponse(200, `{"data":{"deployment":{"id":"dep","serviceId":"svc","environmentId":"env","status":"SUCCESS","meta":{"commitHash":"`+webSHA+`"}}}}`), nil
	})}
	pending, err := submitWeb(t.Context(), client, target, webSHA)
	if err != nil || pending.Provider != "railway" || pending.ID != "dep" || pending.State != "pending" || pending.Revision != webSHA {
		t.Fatalf("submit %+v %v", pending, err)
	}
	t.Setenv("RAILWAY_TOKEN", "")
	live, err := statusWeb(t.Context(), client, target, pending.ID)
	if err != nil || live.ID != "dep" || live.State != "live" || live.Revision != webSHA {
		t.Fatalf("status %+v %v", live, err)
	}
}

func TestRailwayRejectsPartialOrUnrelatedResponses(t *testing.T) {
	t.Setenv("RAILWAY_TOKEN", "secret")
	target := Target{Provider: "railway", Service: "svc", Environment: "env"}
	for _, raw := range []string{
		`{"errors":[{"message":"secret"}],"data":{"serviceInstanceDeployV2":"dep"}}`,
		`{"data":null}`,
		`{"data":{"serviceInstanceDeployV2":"../secret"}}`,
	} {
		if _, err := submitWeb(t.Context(), webFixture(200, raw), target, webSHA); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("unexpected GraphQL error %v", err)
		}
	}
	for _, d := range []string{
		`{"id":"dep","serviceId":"other","environmentId":"env","status":"SUCCESS"}`,
		`{"id":"dep","serviceId":"svc","environmentId":"other","status":"SUCCESS"}`,
		`{"id":"other","serviceId":"svc","environmentId":"env","status":"SUCCESS"}`,
		`{"id":"dep","serviceId":"svc","environmentId":"env","status":"secret"}`,
		`{"id":"dep","serviceId":"svc","environmentId":"env","status":"SUCCESS","meta":{"commitHash":"secret"}}`,
		`null`,
	} {
		client := webFixture(200, `{"data":{"deployment":`+d+`}}`)
		if _, err := statusWeb(t.Context(), client, target, "dep"); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("unexpected deployment validation error %v", err)
		}
	}
}

func TestRenderRequest(t *testing.T) {
	t.Setenv("RENDER_API_KEY", "render-secret")
	target := Target{Provider: "render", Service: "srv-abc"}
	const endpoint = "https://api.render.com/v1/services/srv-abc/deploys"
	client := &http.Client{Transport: webTransport(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "Bearer render-secret" {
			t.Fatal("bearer token missing")
		}
		if req.Method == "POST" {
			if req.URL.String() != endpoint || req.Header.Get("Content-Type") != "application/json" {
				t.Fatal("incorrect Render deploy request")
			}
			var p map[string]string
			if err := json.NewDecoder(req.Body).Decode(&p); err != nil || p["commitId"] != webSHA || len(p) != 1 {
				t.Fatalf("incorrect commit payload %v", p)
			}
			return webResponse(201, `{"id":"dep-xyz","status":"created"}`), nil
		}
		if req.Method != "GET" || req.URL.String() != endpoint+"/dep-xyz" || req.Body != nil {
			t.Fatalf("bad status request %s %s", req.Method, req.URL)
		}
		return webResponse(200, `{"id":"dep-xyz","status":"live","commit":{"id":"`+webSHA+`","message":"secret"}}`), nil
	})}
	result, err := submitWeb(t.Context(), client, target, webSHA)
	if err != nil || result.Provider != "render" || result.ID != "dep-xyz" || result.State != "pending" || result.Revision != webSHA {
		t.Fatalf("submit %+v %v", result, err)
	}
	live, err := statusWeb(t.Context(), client, target, result.ID)
	if err != nil || live.ID != "dep-xyz" || live.State != "live" || live.Revision != webSHA {
		t.Fatalf("status %+v %v", live, err)
	}
	queued, err := submitWeb(t.Context(), webFixture(202, ""), target, webSHA)
	if err != nil || queued.ID != "" || queued.State != "pending" || queued.Revision != webSHA {
		t.Fatalf("expected queue acknowledgment without ID, got %+v %v", queued, err)
	}
	mismatch := webFixture(201, `{"id":"dep-xyz","status":"live","commit":{"id":"`+strings.Repeat("a", 40)+`"}}`)
	if _, err := submitWeb(t.Context(), mismatch, target, webSHA); err == nil {
		t.Fatal("unexpected commit accepted")
	}
	if _, err := statusWeb(t.Context(), mismatch, target, "another-id"); err == nil {
		t.Fatal("unexpected deployment ID accepted")
	}
}

func TestWebDeploymentStates(t *testing.T) {
	t.Setenv("RAILWAY_TOKEN", "secret")
	t.Setenv("RENDER_API_KEY", "secret")
	for state, statuses := range map[string][]string{
		"pending": {"BUILDING", "DEPLOYING", "INITIALIZING", "QUEUED", "WAITING", "NEEDS_APPROVAL"},
		"live":    {"SUCCESS", "SLEEPING"},
		"failed":  {"CRASHED", "FAILED", "REMOVED", "REMOVING", "SKIPPED", "CANCELED", "CANCELLED", "SUCCESS_STOPPED"},
	} {
		for _, status := range statuses {
			target := Target{Provider: "railway", Service: "svc", Environment: "env"}
			body := fmt.Sprintf(`{"data":{"deployment":{"id":"dep","serviceId":"svc","environmentId":"env","status":%q,"deploymentStopped":%t}}}`,
				strings.TrimSuffix(status, "_STOPPED"), status == "SUCCESS_STOPPED")
			r, err := statusWeb(t.Context(), webFixture(200, body), target, "dep")
			if err != nil || r.State != state || r.ID != "dep" {
				t.Errorf("Railway %s became %+v: %v", status, r, err)
			}
		}
	}
	for state, statuses := range map[string][]string{
		"pending": {"created", "queued", "build_in_progress", "pre_deploy_in_progress", "update_in_progress"},
		"live":    {"live"},
		"failed":  {"build_failed", "pre_deploy_failed", "update_failed", "deactivated", "canceled"},
	} {
		for _, status := range statuses {
			body := fmt.Sprintf(`{"id":"dep","status":%q}`, status)
			r, err := statusWeb(t.Context(), webFixture(200, body), Target{Provider: "render", Service: "srv"}, "dep")
			if err != nil || r.State != state || r.ID != "dep" {
				t.Errorf("Render %s became %+v: %v", status, r, err)
			}
		}
	}
}
