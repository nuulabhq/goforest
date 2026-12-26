package api

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/idempotency"
)

func keyed(app *forest.App, method, path, key, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	app.ServeHTTP(w, req)
	return w
}

func TestKeyedWritesReauthorizeAndScopeReceipts(t *testing.T) {
	db, doc := database(t, "sqlite")
	const body = `{"name":"Artemis"}`
	const key = "offline-create-1"
	const route = "/api/authors"
	deliveries := 0
	deny := false
	opts := Options{
		IdempotencyStore: idempotency.NewMemoryStore(),
		Authorize: func(_ context.Context, _ Principal, action, model string) error {
			if deny && (action == "create" || model == "Book") {
				return errors.New("forbidden")
			}
			return nil
		},
		AfterCommit: func(context.Context, Event) { deliveries++ },
	}
	app := harness(t, db, doc, editor, opts)
	// Changing permissions must also change authorization on a replay.
	first := keyed(app, "POST", route, key, body)
	second := keyed(app, "POST", route, key, body)
	if first.Code != 201 || first.Body.String() != second.Body.String() || second.Code != 201 || second.Header().Get("Idempotent-Replayed") != "true" || deliveries != 1 {
		t.Fatal(first, second, deliveries)
	}
	changed := keyed(app, "POST", route, key, `{"name":"another"}`)
	if changed.Code != 422 || deliveries != 1 {
		t.Fatal(changed, deliveries)
	}
	if got := keyed(app, "PATCH", route+"/1", key, body); got.Code != 422 {
		t.Fatal(got)
	}
	deny = true
	if got := keyed(app, "POST", route, key, body); got.Code != 403 || got.Header().Get("Idempotent-Replayed") != "" {
		t.Fatal(got)
	}
	deny = false
	for _, caller := range []Principal{{ID: "other", TenantID: "a", Roles: []string{"editor"}}, {ID: editor.ID, TenantID: "b", Roles: []string{"editor"}}} {
		other := harness(t, db, doc, caller, opts)
		got := keyed(other, "POST", route, key, body)
		if got.Code != 201 || got.Header().Get("Idempotent-Replayed") != "" || got.Body.String() == first.Body.String() {
			t.Fatal(got)
		}
	}
	if deliveries != 3 {
		t.Fatal(deliveries)
	}
	// Bad input rolls the statement back and releases the claim.
	if got := keyed(app, "PATCH", route+"/1", "retry-1", `{"unknown":10}`); got.Code != 400 {
		t.Fatal(got)
	}
	if got := keyed(app, "PATCH", route+"/1", "retry-1", body); got.Code != 200 {
		t.Fatal(got)
	}
	if got := keyed(app, "DELETE", route+"/5", "delete-1", ""); got.Code != 204 {
		t.Fatal(got)
	}
	if got := keyed(app, "DELETE", route+"/5", "delete-1", ""); got.Code != 204 || got.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatal(got)
	}
	if deliveries != 5 {
		t.Fatal(deliveries)
	}

	const gql = `{"query":"mutation { createAuthor(input:{name:\"Barbara\"}){id name books {title}} }"}`
	g1 := keyed(app, "POST", "/graphql", "mutation-1", gql)
	g2 := keyed(app, "POST", "/graphql", "mutation-1", gql)
	if g1.Code != 200 || g1.Body.String() != g2.Body.String() || g2.Header().Get("Idempotent-Replayed") != "true" || deliveries != 6 {
		t.Fatal(g1, g2, deliveries)
	}
	deny = true
	if got := keyed(app, "POST", "/graphql", "mutation-1", gql); got.Code != 403 || got.Header().Get("Idempotent-Replayed") != "" {
		t.Fatal(got)
	}
	// Keys on ordinary GraphQL queries never turn reads into receipts.
	if got := keyed(app, "POST", "/graphql", "mutation-1", `{"query":"{listAuthor{name}}"}`); got.Code != 200 || got.Header().Get("Idempotent-Replayed") != "" {
		t.Fatal(got)
	}
}

func TestKeyedConcurrentRequests(t *testing.T) {
	db, doc := database(t, "sqlite")
	const body = `{"name":"Artemis"}`
	var deliveries atomic.Int32
	arrived, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	opts := Options{IdempotencyStore: idempotency.NewMemoryStore(), AfterCommit: func(context.Context, Event) {
		if deliveries.Add(1) == 1 {
			close(arrived)
			<-release
		}
	}}
	app := harness(t, db, doc, editor, opts)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- keyed(app, "POST", "/api/authors", "dup", body) }()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("first mutation never committed")
	}
	got := keyed(app, "POST", "/api/authors", "dup", body)
	if got.Code != 409 || got.Header().Get("Retry-After") != "1" {
		t.Fatal(got)
	}
	unblock()
	if first := <-done; first.Code != 201 || deliveries.Load() != 1 {
		t.Fatal(first, deliveries.Load())
	}
}

func TestIdempotencyStoreAndKeyFailures(t *testing.T) {
	db, doc := database(t, "sqlite")
	const body = `{"name":"Artemis"}`
	unconfigured := harness(t, db, doc, editor, Options{})
	if got := keyed(unconfigured, "POST", "/api/authors", "submit", body); got.Code != 503 {
		t.Fatal(got)
	}
	configured := harness(t, db, doc, editor, Options{IdempotencyStore: idempotency.NewMemoryStore()})
	for _, key := range []string{"", "  ", "a,b", strings.Repeat("a", 257)} {
		if got := keyed(configured, "POST", "/api/authors", key, body); got.Code != 400 {
			t.Fatal(got)
		}
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM authors").Scan(&count); err != nil || count != 4 {
		t.Fatal(err, count)
	}
}

func TestPersistentMutationReceipts(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres", "mysql"} {
		t.Run(dialect, func(t *testing.T) {
			db, doc := database(t, dialect)
			binary := "BLOB"
			if dialect == "postgres" {
				binary = "BYTEA"
			}
			if _, err := db.Exec("CREATE TEMPORARY TABLE forest_idempotency_keys (idempotency_key varchar(64) PRIMARY KEY,fingerprint varchar(64) NOT NULL,status varchar(32) NOT NULL,status_code integer NOT NULL DEFAULT 0,headers_json varchar(64) NOT NULL DEFAULT '{}',body " + binary + ",encrypted boolean NOT NULL DEFAULT false,created_at timestamp NOT NULL,expires_at timestamp NOT NULL)"); err != nil {
				t.Fatal(err)
			}
			build := func() *forest.App {
				return harness(t, db, doc, editor, Options{IdempotencyStore: idempotency.NewSQLStore(db, dialect == "postgres")})
			}
			const body = `{"name":"Katherine"}`
			first := keyed(build(), "POST", "/api/authors", "unique", body)
			second := keyed(build(), "POST", "/api/authors", "unique", body)
			if first.Code != 201 || second.Code != 201 || second.Header().Get("Idempotent-Replayed") != "true" || second.Body.String() != first.Body.String() {
				t.Fatal(first, second)
			}
		})
	}
}
