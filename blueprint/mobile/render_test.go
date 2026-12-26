package mobile

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/api"
	"github.com/nuulabhq/goforest/blueprint/dbconn"
	"github.com/nuulabhq/goforest/blueprint/services"
	"github.com/nuulabhq/goforest/idempotency"
)

const example = `
rest: true
graphql: true
models:
  Customer:
    fields: {name: string, age: {type: int, nullable: true}, email: string, password: {type: text, nullable: true}}
    policy:
      read: [reader, admin]
      fields: [id,name,email,age]
      write: [admin]
      writable: [name,email,age]
  Order:
    fields:
      status: enum(pending,paid,shipped)
      total: decimal(12,2)
      delivery: {type: json, nullable: true}
      weight: {type: float, nullable: true}
    relations: {customer: belongsTo(Customer)}
    policy: {read: [admin], fields: [id, customer_id, status, total, delivery, weight], write: [admin], writable: [status, customer_id, total, delivery, weight]}
  Audit:
    fields: {secret_code: string, internal_note: string}
    relations: {customer: belongsTo(Customer)}
`

func document(t testing.TB, graphql bool) blueprint.Document {
	t.Helper()
	doc, err := blueprint.Decode([]byte(example))
	if err != nil {
		t.Fatal(err)
	}
	doc.REST = !graphql
	return *doc
}
func render(t testing.TB, doc blueprint.Document, target string) map[string]string {
	t.Helper()
	files, err := Render(doc, target)
	if err != nil {
		t.Fatal(err)
	}
	return files
}
func TestRender(t *testing.T) {
	for _, target := range []string{"swift", "dart", "kotlin"} {
		for _, graphql := range []bool{true, false} {
			doc := document(t, graphql)
			files := render(t, doc, target)
			if len(files) < 2 || !maps.Equal(files, render(t, doc, target)) {
				t.Fatal("non-deterministic or missing package", target)
			}
			var all string
			for name, source := range files {
				if !strings.HasPrefix(name, "sdk/"+target+"/") || !filepath.IsLocal(name) {
					t.Fatal(name)
				}
				all += source
			}
			for _, s := range []string{"CustomerRecord", "OrderPatch", "relatedCustomer", "relatedOrders", "enqueueCreate", "registerPush", "resumeUpload", "reviewRequired", "resumePending", "discardHeld", "subscription"} {
				if !strings.Contains(all, s) {
					t.Fatal("missing operation", target, s)
				}
			}
			for _, s := range []string{"AuditRecord", "secret_code", "internal_note", "relatedAudits", "admin", "reader"} {
				if strings.Contains(all, s) {
					t.Fatal("unexpected private information", target, s)
				}
			}
			if strings.Contains(all, "pageCustomer(") != graphql {
				t.Fatal("incorrect transport", target)
			}
		}
	}
	d := document(t, true)
	if _, err := Render(d, "../invalid"); err == nil {
		t.Fatal("invalid target")
	}
	d.GraphQL = false
	if _, err := Render(d, "swift"); err == nil {
		t.Fatal("invalid transport")
	}
}

func BenchmarkRender(b *testing.B) {
	for _, t := range []string{"swift", "dart", "kotlin"} {
		b.Run(t, func(b *testing.B) {
			d := document(b, true)
			var size int
			for _, s := range render(b, d, t) {
				size += len(s)
			}
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				render(b, d, t)
			}
		})
	}
}

// Set FOREST_TEST_MOBILE=1 to compile all three packages against a real
// in-process Forest API. The native tools must be installed locally.
func TestMobileLive(t *testing.T) {
	if os.Getenv("FOREST_TEST_MOBILE") != "1" {
		t.Skip("set FOREST_TEST_MOBILE=1 to run the native SDK suite")
	}
	for _, target := range []string{"swift", "kotlin", "dart"} {
		for _, mode := range []string{"REST", "GraphQL"} {
			t.Run(target+"/"+mode, func(t *testing.T) {
				d := document(t, mode == "GraphQL")
				url := host(t, d)
				project := t.TempDir()
				for path, content := range render(t, d, target) {
					write(t, project, path, content)
				}
				dir := filepath.Join(project, "sdk", target)
				command := func(exe string, args ...string) {
					t.Helper()
					cmd := exec.CommandContext(t.Context(), exe, args...)
					cmd.Dir = dir
					cmd.Env = append(os.Environ(), "FOREST_TEST_APP="+url, "CI=true", "DART_SUPPRESS_ANALYTICS=true")
					out, err := cmd.CombinedOutput()
					if err != nil {
						t.Fatalf("%s %v: %v\n%s", exe, args, err, out)
					}
					for line := range strings.SplitSeq(string(out), "\n") {
						if strings.Contains(line, "uncached reads:") {
							t.Log(strings.TrimSpace(line))
						}
					}
				}
				sample := func(filename, path string) {
					b, err := os.ReadFile(filepath.Join("testdata", filename))
					if err != nil {
						t.Fatal(err)
					}
					write(t, dir, path, string(b))
				}
				switch target {
				case "swift":
					sample("Probe.swift", "Probe.swift")
					files, err := filepath.Glob(filepath.Join(dir, "Sources/ForestClient/*.swift"))
					if err != nil {
						t.Fatal(err)
					}
					command("swiftc", append(files, "Probe.swift", "-parse-as-library", "-o", "probe")...)
					command(filepath.Join(dir, "probe"))
				case "dart":
					sample("probe.dart", "tool/probe.dart")
					command("dart", "pub", "get")
					command("dart", "analyze")
					command("dart", "run", "tool/probe.dart")
				case "kotlin":
					sample("Probe.kt", "src/jvmTest/kotlin/forest/Probe.kt")
					command("gradle", "jvmTest", "--console=plain", "--max-workers=2", "--info")
				}
			})
		}
	}
}
func write(t *testing.T, dir, path, content string) {
	t.Helper()
	filename := filepath.Join(dir, path)
	if err := os.MkdirAll(filepath.Dir(filename), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// Test-only mailbox for one disposable app. No mail leaves the process.
type mailbox chan string

func (m mailbox) SignUp(_ context.Context, email, _, token string) (services.User, error) {
	m <- token
	return services.User{ID: "alice", Email: email}, nil
}
func (m mailbox) VerifyEmail(context.Context, services.User) error { return nil }
func (m mailbox) ForgotPassword(ctx context.Context, email, token string) (services.User, error) {
	return m.SignUp(ctx, email, "", token)
}
func (m mailbox) ResetPassword(context.Context, services.User, string) error { return nil }
func host(t *testing.T, d blueprint.Document) string {
	t.Helper()
	db, err := dbconn.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, statement := range []string{
		"CREATE TABLE customers(id INTEGER PRIMARY KEY, name VARCHAR(128),email VARCHAR(128),age INTEGER)",
		"CREATE TABLE orders(id INTEGER PRIMARY KEY, status TEXT, total DECIMAL(12,2), delivery TEXT, weight REAL, customer_id INTEGER REFERENCES customers(id))",
	} {
		if _, err = db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	mail := make(mailbox, 2)
	var limited, interrupted, expireNext atomic.Bool
	var refreshFailure atomic.Int32
	svc, err := services.New(services.Options{Document: d, Accounts: mail,
		Password: func(ctx context.Context, email, password string) (services.User, error) {
			u := services.User{ID: "alice", Email: email, Roles: []string{"admin"}, TenantID: "shop"}
			switch email {
			case "bob@example.com":
				u.ID = "bob"
			case "other-shop@example.com":
				u.TenantID = "other-shop"
			}
			return u, nil
		},
		Resolve: func(_ context.Context, u services.User, _ string) (services.User, error) {
			u.Roles = []string{"admin"}
			if limited.Load() {
				u.Roles = []string{"reader"}
			}
			return u, nil
		},
		AuthorizeChannel: func(_ context.Context, _ api.Principal, _, _ string) error { return nil },
		Push:             func(_ context.Context, _ services.User, _, _, _ string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	server, err := api.New(db, d, api.Options{Authenticate: svc.Authenticate, AfterCommit: svc.AfterCommit, IdempotencyStore: idempotency.NewMemoryStore()})
	if err != nil {
		t.Fatal(err)
	}
	app := forest.New(nil)
	server.Register(app.Router())
	svc.Register(app.Router())
	if err := app.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close(context.Background()) })
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fixture/mail":
			select {
			case token := <-mail:
				_, _ = w.Write([]byte(token))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
			return
		case "/fixture/demote", "/fixture/restore":
			limited.Store(r.URL.Path == "/fixture/demote")
			return
		case "/fixture/reject":
			refreshFailure.Store(http.StatusUnauthorized)
			return
		case "/fixture/outage":
			refreshFailure.Store(http.StatusServiceUnavailable)
			return
		case "/fixture/expire":
			expireNext.Store(true)
			return
		case "/auth/refresh":
			if code := refreshFailure.Swap(0); code != 0 {
				w.WriteHeader(int(code))
				return
			}
			// Force the offline replay path to rotate credentials before
			// sending a mutation, without sleeping or expiring a real token.
			if expireNext.Swap(false) {
				reply := httptest.NewRecorder()
				app.ServeHTTP(reply, r)
				var session services.Session
				if reply.Code/100 != 2 || json.Unmarshal(reply.Body.Bytes(), &session) != nil {
					t.Errorf("could not issue test refresh, status %d", reply.Code)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				session.ExpiresAt = 0
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(reply.Code)
				_ = json.NewEncoder(w).Encode(session)
				return
			}
		}
		if r.Header.Get("Idempotency-Key") == "held-action" && limited.Load() {
			t.Error("client replayed work after a role change")
		}
		// Simulate a gateway losing the first acknowledgement after the
		// server has already committed the mutation and stored its receipt.
		if r.Header.Get("Idempotency-Key") == "lost-response" && !interrupted.Swap(true) {
			reply := httptest.NewRecorder()
			app.ServeHTTP(reply, r)
			if reply.Code/100 != 2 {
				t.Errorf("mutation before interrupted response returned %d", reply.Code)
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		app.ServeHTTP(w, r)
	}))
	t.Cleanup(listener.Close)
	return listener.URL
}

func TestSchemaNamesAvoidLanguageAndSDKMembers(t *testing.T) {
	d, err := blueprint.Decode([]byte(`rest: true
models:
  Device:
    fields: {class: string, class2: string, owner: string, wire: string, to_json: string}
    policy: {read: [admin], fields: [id,class,class2,owner,wire,to_json]}
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"swift", "kotlin", "dart"} {
		var packageText strings.Builder
		for _, src := range render(t, *d, target) {
			packageText.WriteString(src)
		}
		for _, want := range []string{"devices2", "class2", "class22", "wire2", "toJson2", "to_json", "owner"} {
			if !strings.Contains(packageText.String(), want) {
				t.Errorf("%s missing %s", target, want)
			}
		}
	}
}
