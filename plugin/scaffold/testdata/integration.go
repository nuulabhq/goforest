package plugin

import (
	"bytes"
	"io"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/api"
	"github.com/nuulabhq/goforest/blueprint/dbconn"
	"github.com/nuulabhq/goforest/webhook"
	"github.com/nuulabhq/goforest/workflow"
)

func TestHost(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := dbconn.Open("sqlite", ":memory:")
	check(err)
	defer db.Close()
	doc, err := blueprint.Decode(modelSchema)
	check(err)
	original := modelSchema
	modelSchema = bytes.Replace(modelSchema, []byte("reader"), []byte("public"), 1)
	if _, err := DatabaseModule(db, api.Options{}); err == nil {
		t.Fatal("mounted an unsynchronized blueprint")
	}
	modelSchema = original
	reader := api.Principal{}
	data, err := DatabaseModule(db, api.Options{Authenticate: func(*forest.Ctx) (api.Principal, error) { return reader, nil }})
	check(err)
	const secret = "test-only"
	hook, err := WebhookModule(secret, webhook.NewMemoryDedupeStore())
	check(err)
	app := forest.New([]*forest.Module{Module(), data, hook}, forest.WithGlobalPrefix("/api"))
	check(app.Init(ctx))
	defer app.Close(ctx)
	runner, err := Migrator(db)
	check(err)
	steps, err := runner.DryRun(ctx)
	check(err)
	if len(steps) == 0 {
		t.Fatal("no SQL")
	}
	var count int
	check(db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table'").Scan(&count))
	if count != 0 {
		t.Fatal("startup or dry-run changed database")
	}
	versions, err := runner.Up(ctx)
	check(err)
	if len(versions) != 1 {
		t.Fatal(versions)
	}
	versions, err = runner.Up(ctx)
	check(err)
	if len(versions) != 0 {
		t.Fatal("ran migration twice")
	}
	const greeting = `{"name":"Timber"}`
	call := func(method, path, body string, status int, signed bool) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/plugins/parks/directory/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if signed {
			now := time.Now().Unix()
			req.Header.Set("webhook-id", "sample")
			req.Header.Set("webhook-timestamp", strconv.FormatInt(now, 10))
			req.Header.Set("webhook-signature", webhook.SignStandard(secret, "sample", now, []byte(body)))
		}
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s returned %d, wanted %d. Body %s", method, path, w.Code, status, w.Body)
		}
		return w.Body.String()
	}
	if !strings.Contains(call("POST", "lookup", greeting, 200, false), "Hello, Timber!") {
		t.Fatal("wrong greeting")
	}
	call("POST", "lookup", `{"name":""}`, 400, false)
	call("POST", "webhook", greeting, 401, false)
	call("POST", "webhook", greeting, 201, true)
	call("POST", "webhook", greeting, 409, true)
	collections := "api/" + doc.Models["Collection"].Table
	items := "api/" + doc.Models["Item"].Table
	call("GET", collections, "", 401, false)
	reader = api.Principal{ID: "visitor", Roles: []string{"reader"}}
	call("GET", collections, "", 200, false)
	call("POST", collections, greeting, 403, false)
	reader = api.Principal{ID: "operator", Roles: []string{"editor"}}
	call("POST", collections, greeting, 201, false)
	call("POST", items, `{"name":"Acorn","collection_id":1}`, 201, false)
	if !strings.Contains(call("GET", collections+"/1/items", "", 200, false), "Acorn") {
		t.Fatal("REST relation missing")
	}
	if !strings.Contains(call("POST", "graphql", `{"query":"{listCollection { name items { name } }}"}`, 200, false), "Acorn") {
		t.Fatal("GraphQL relation missing")
	}
	versions, err = runner.Rollback(ctx, 1)
	check(err)
	if len(versions) != 1 {
		t.Fatal("rollback")
	}
}

func TestJobs(t *testing.T) {
	ctx := t.Context()
	var out bytes.Buffer
	if err := Command(ctx, []string{"Timber"}, &out); err != nil || out.String() != "Hello, Timber!\n" {
		t.Fatal(out.String(), err)
	}
	if err := Command(ctx, nil, io.Discard); err == nil {
		t.Fatal("missing command argument")
	}
	job, err := NewJob(Input{Name: "Timber"})
	if err != nil {
		t.Fatal(err)
	}
	if err := HandleJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	s := &workflow.State{}
	s.Set("name", "Timber")
	if err := Workflow().Steps[0].Execute(ctx, s); err != nil {
		t.Fatal(err)
	}
	if out, _ := s.GetResult("lookup"); out != (Output{Message: "Hello, Timber!"}) {
		t.Fatal(out)
	}
}
