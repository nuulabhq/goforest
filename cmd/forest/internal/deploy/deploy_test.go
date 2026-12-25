package deploy

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type deployStep struct {
	method string
	status int
	body   string
}

// Each step must be consumed exactly once. In particular a timeout or an
// ambiguous provider response must never cause a second submission.
func scriptedClient(t *testing.T, steps ...deployStep) Client {
	t.Helper()
	t.Cleanup(func() {
		if len(steps) != 0 {
			t.Errorf("missing %d provider requests", len(steps))
		}
	})
	transport := webTransport(func(req *http.Request) (*http.Response, error) {
		if len(steps) == 0 {
			t.Fatalf("unexpected extra %s request", req.Method)
		}
		step := steps[0]
		steps = steps[1:]
		if req.Method != step.method {
			t.Fatalf("expected %s, received %s", step.method, req.Method)
		}
		if step.status == 0 {
			return nil, errors.New("connection reset")
		}
		return webResponse(step.status, step.body), nil
	})
	return Client{HTTP: &http.Client{Transport: transport}, pollInterval: time.Second}
}

func TestClientOfflinePreviewAndPreflight(t *testing.T) {
	t.Setenv("RENDER_API_KEY", "")
	t.Setenv("RAILWAY_TOKEN", "")
	t.Setenv("RAILWAY_API_TOKEN", "")
	c := scriptedClient(t)
	for _, target := range []Target{
		{Provider: "render", Service: "srv"},
		{Provider: "railway", Service: "svc", Environment: "env"},
	} {
		p, err := Preview(target, strings.ToUpper(webSHA))
		if err != nil || p.Target != target || p.Revision != webSHA || p.Action == "" || p.Requires == "" {
			t.Fatalf("bad plan %+v, %v", p, err)
		}
		if _, err := c.Apply(t.Context(), target, webSHA, false); err == nil {
			t.Fatal("apply without credentials succeeded")
		}
		if _, err := c.Status(t.Context(), target, "dep", false); err == nil {
			t.Fatal("status without credentials succeeded")
		}
	}
	t.Setenv("RENDER_API_KEY", "test")
	render := Target{Provider: "render", Service: "srv"}
	for _, target := range []Target{
		{Provider: "render", Service: "srv", Environment: "other"},
		{Provider: "render", Service: "srv", Namespace: "other"},
		{Provider: "railway", Service: "svc"},
		{Provider: "railway", Service: "svc", Environment: "../example"},
		{Provider: "unknown", Service: "srv"},
	} {
		if _, err := Preview(target, webSHA); err == nil {
			t.Errorf("accepted invalid target %+v", target)
		}
	}
	if _, err := c.Apply(t.Context(), render, "main", false); err == nil {
		t.Fatal("mutable revision accepted")
	}
	if _, err := c.Status(t.Context(), render, "../", false); err == nil {
		t.Fatal("invalid deployment ID accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Apply(ctx, render, webSHA, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled context, got %v", err)
	}
}

func TestClientApplyAndPoll(t *testing.T) {
	t.Setenv("RAILWAY_TOKEN", "test")
	synctest.Test(t, func(t *testing.T) {
		target := Target{Provider: "railway", Service: "svc", Environment: "env"}
		c := scriptedClient(t,
			deployStep{"POST", 200, `{"data":{"serviceInstanceDeployV2":"dep"}}`},
			deployStep{"POST", 200, `{"data":{"deployment":{"id":"dep","serviceId":"svc","environmentId":"env","status":"BUILDING"}}}`},
			deployStep{"POST", 200, `{"data":{"deployment":{"id":"dep","serviceId":"svc","environmentId":"env","status":"SUCCESS"}}}`},
		)
		result, err := c.Apply(t.Context(), target, webSHA, true)
		if err != nil || result.ID != "dep" || result.State != "live" || result.Revision != webSHA {
			t.Fatalf("deploy result %+v, %v", result, err)
		}
	})
}

func TestClientTimeoutAndResumeByID(t *testing.T) {
	t.Setenv("RENDER_API_KEY", "test")
	synctest.Test(t, func(t *testing.T) {
		c := scriptedClient(t,
			deployStep{"POST", 201, `{"id":"dep","status":"queued"}`},
			deployStep{"GET", 200, `{"id":"dep","status":"build_in_progress"}`},
			deployStep{"GET", 200, `{"id":"dep","status":"update_in_progress","commit":{"id":"` + webSHA + `"}}`},
			deployStep{"GET", 200, `{"id":"dep","status":"live"}`},
		)
		target := Target{Provider: "render", Service: "srv"}
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		pending, err := c.Apply(ctx, target, webSHA, true)
		if !errors.Is(err, context.DeadlineExceeded) || pending.ID != "dep" || pending.Revision != webSHA || pending.State != "pending" {
			t.Fatalf("timeout lost deployment %+v, %v", pending, err)
		}
		live, err := c.Status(t.Context(), target, pending.ID, true)
		if err != nil || live.ID != pending.ID || live.State != "live" || live.Revision != webSHA {
			t.Fatalf("failed to resume %+v, %v", live, err)
		}
	})
}

func TestClientSubmitOnce(t *testing.T) {
	t.Setenv("RENDER_API_KEY", "test")
	target := Target{Provider: "render", Service: "srv"}
	for _, tc := range []struct {
		name          string
		step          deployStep
		wait, wantErr bool
		state, id     string
	}{
		{"pending", deployStep{"POST", 201, `{"id":"dep","status":"created"}`}, false, false, "pending", "dep"},
		{"already live", deployStep{"POST", 201, `{"id":"dep","status":"live"}`}, true, false, "live", "dep"},
		{"failed", deployStep{"POST", 201, `{"id":"dep","status":"canceled"}`}, true, true, "failed", "dep"},
		{"queued", deployStep{"POST", 202, ""}, false, false, "pending", ""},
		{"queued without ID", deployStep{"POST", 202, ""}, true, true, "pending", ""},
		{"rate limited", deployStep{"POST", 429, ""}, true, true, "", ""},
		{"gateway failure", deployStep{"POST", 502, ""}, true, true, "", ""},
		{"transport failure", deployStep{"POST", 0, ""}, true, true, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := scriptedClient(t, tc.step).Apply(t.Context(), target, webSHA, tc.wait)
			if (err != nil) != tc.wantErr || result.State != tc.state || result.ID != tc.id {
				t.Fatalf("unexpected apply result %+v, %v", result, err)
			}
		})
	}
}

func TestClientPollFailureRetainsID(t *testing.T) {
	t.Setenv("RENDER_API_KEY", "test")
	target := Target{Provider: "render", Service: "srv"}
	for _, tc := range []struct {
		name  string
		step  deployStep
		state string
	}{
		{"failed", deployStep{"GET", 200, `{"id":"dep","status":"update_failed"}`}, "failed"},
		{"wrong deployment", deployStep{"GET", 200, `{"id":"other","status":"live"}`}, "pending"},
		{"status unavailable", deployStep{"GET", 503, ""}, "pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := scriptedClient(t, deployStep{"POST", 201, `{"id":"dep","status":"queued"}`}, tc.step)
				r, err := c.Apply(t.Context(), target, webSHA, true)
				if err == nil || r.State != tc.state || r.ID != "dep" || r.Revision != webSHA {
					t.Fatalf("lost deployment after poll error %+v, %v", r, err)
				}
			})
		})
	}
}

func TestClientStatusRejectsRevisionDrift(t *testing.T) {
	t.Setenv("RENDER_API_KEY", "test")
	synctest.Test(t, func(t *testing.T) {
		c := scriptedClient(t,
			deployStep{"GET", 200, `{"id":"dep","status":"queued"}`},
			deployStep{"GET", 200, `{"id":"dep","status":"build_in_progress","commit":{"id":"` + webSHA + `"}}`},
			deployStep{"GET", 200, `{"id":"dep","status":"live","commit":{"id":"` + strings.Repeat("a", 40) + `"}}`},
		)
		r, err := c.Status(t.Context(), Target{Provider: "render", Service: "srv"}, "dep", true)
		if err == nil || r.ID != "dep" {
			t.Fatalf("revision drift %+v, %v", r, err)
		}
	})
}
