package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"bytes"
	"encoding/json"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/queue"
)

func TestStarterEndToEnd(t *testing.T) {
	app := buildApp()
	if err := app.Bootstrap(context.Background()); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	defer app.Close(context.Background())

	// 1. Issue a JWT token
	loginBody, _ := json.Marshal(LoginDTO{Username: "timber", Role: "admin"})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/token", bytes.NewReader(loginBody))
	req.Header.Set("Content-Type", "application/json")
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 from /api/auth/token, got %d: %s", rec.Code, rec.Body.String())
	}
	var tok TokenRes
	_ = json.Unmarshal(rec.Body.Bytes(), &tok)
	if tok.Token == "" {
		t.Fatalf("expected non-empty JWT")
	}

	// 2. Create a task (authorized)
	taskBody, _ := json.Marshal(CreateTaskDTO{Title: "Chop firewood", Priority: "high"})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/tasks", bytes.NewReader(taskBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok.Token)
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 creating task, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Trace-ID") == "" {
		t.Fatalf("expected X-Trace-ID header from trace.Interceptor")
	}
	var created Task
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if created.ID == "" || created.Title != "Chop firewood" {
		t.Fatalf("unexpected created task: %+v", created)
	}

	// 3. Verify background job was enqueued in DI queue.Queue
	q := forest.MustResolve[queue.Queue](app.Container())
	n, err := q.Len(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("expected 1 queued notification job, got n=%d err=%v", n, err)
	}

	// 4. Verify OpenAPI, Docs, Metrics, Traces, and Health endpoints all respond 200
	for _, path := range []string{"/health", "/ready", "/openapi.json", "/docs", "/metrics", "/api/traces"} {
		r := httptest.NewRecorder()
		app.ServeHTTP(r, httptest.NewRequest(http.MethodGet, path, nil))
		if r.Code != http.StatusOK {
			t.Fatalf("GET %s: expected 200, got %d (%s)", path, r.Code, r.Body.String())
		}
	}
}
