package generate

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/blueprint"
)

const sample = `
name: demo
rest: true
graphql: true
models:
  Writer:
    fields:
      email: string
      password_hash: {type: string, nullable: true}
      biography: {type: text, nullable: true}
      active: bool
      role: enum(reader,editor)
    policy:
      read: [public]
      fields: [id, email, biography, role]
  Post:
    fields:
      title: string
      posted_at: datetime
      metadata: json
      price: decimal(12,2)
      thumbnail: bytes
      table_name: {type: string, nullable: true}
      columns: float
    relations:
      writer: belongsTo(Writer)
      labels: manyToMany(Label)
    policy:
      read: [public]
      write: [admin]
      fields: [id, title, writer_id, posted_at, metadata, price, thumbnail, columns]
      writable: [title, writer_id, posted_at, metadata, price, thumbnail, columns]
  Label:
    fields:
      text: string
    policy:
      read: [public]
      fields: [id,text]
  PrivateKey:
    fields:
      secret: string
`

func sampleDoc(t *testing.T) blueprint.Document {
	t.Helper()
	doc, err := blueprint.Decode([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	return *doc
}

var all = Options{SDK: true, Admin: true, Events: true, Policies: true, Tests: true, Seed: true}

func render(t *testing.T, d blueprint.Document, opts Options) map[string]string {
	t.Helper()
	files, err := Render(d, "example.test/app", opts)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestRender(t *testing.T) {
	doc := sampleDoc(t)
	for _, db := range []string{"sqlite", "postgres", "mysql"} {
		doc.Database = db
		files := render(t, doc, all)
		if !maps.Equal(files, render(t, doc, all)) {
			t.Fatal("render is nondeterministic")
		}
		for name, expected := range map[string][]string{
			"internal/forestgen/models/models_gen.go": {"belongsTo,foreignKey:writer_id", "hasMany,foreignKey:writer_id", "manyToMany,foreignKey:post_id", "orm.Col[", "json:\"-\"", "*Writer", "[]Label", "Factory("},
			"internal/forestgen/seed_gen.go":          {"PrivateKey", "rowWriter.ID", "INSERT INTO", "tx.Rollback()"},
			"internal/foresthooks/auth.go":            {"subtle.ConstantTimeCompare", "FOREST_TENANT_ID"},
			"cmd/forestapp/main.go":                   {"foresthooks.Authorize", "foresthooks.RegisterEvents", "foresthooks.Authenticate"},
			"sdk/forest.d.ts":                         {"writer(id: ID)", "writer_id: number | string", "labels(id: ID", "\"reader\" | \"editor\""},
			"internal/forestgen/admin_gen.go":         {"Content-Security-Policy", "IsLoopback"},
		} {
			for _, want := range expected {
				if !strings.Contains(files[name], want) {
					t.Errorf("missing %q in %s", want, name)
				}
			}
		}
		for _, path := range []string{"sdk/forest.d.ts", "sdk/forest.js", "internal/forestgen/admin/forest.js", "internal/forestgen/admin/admin.js"} {
			for _, bad := range []string{"password_hash", "PrivateKey", "innerHTML", "localStorage", "sessionStorage", "https://"} {
				if strings.Contains(files[path], bad) {
					t.Errorf("unexpected %q in %s", bad, path)
				}
			}
		}
	}
	if _, err := Render(doc, "example.org/app\nimport", all); err == nil {
		t.Error("accepted invalid module path")
	}
	doc.REST = false
	doc.GraphQL = false
	if _, err := Render(doc, "example.org/app", all); err == nil {
		t.Error("accepted an admin without API")
	}
	if files := render(t, doc, Options{}); len(files) != 5 {
		t.Error(keys(files))
	}
}

func writeProject(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for path, data := range files {
		name := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func run(t *testing.T, dir, bin string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", bin, args, err, out)
	}
}

func TestGeneratedApplication(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles a disposable application")
	}
	files := render(t, sampleDoc(t), all)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	files["go.mod"] = "module example.test/app\n\ngo 1.26.0\nrequire github.com/nuulabhq/goforest v0.0.0\nreplace github.com/nuulabhq/goforest => \"" + filepath.ToSlash(root) + "\"\n"
	files["internal/forestgen/integration_test.go"] = integration
	dir := writeProject(t, files)
	run(t, dir, "go", "test", "-mod=mod", "./...")
}

const integration = `package forestgen

import (
 "context"
 "io"
 "net/http/httptest"
 "strings"
 "testing"

 "github.com/nuulabhq/goforest/blueprint/api"
 "github.com/nuulabhq/goforest/blueprint/dbconn"
 "github.com/nuulabhq/goforest/events"
 "example.test/app/internal/foresthooks"
)

func TestIntegration(t *testing.T){
 db,err:=dbconn.Open("sqlite",":memory:")
 if err!=nil{t.Fatal(err)}
 defer db.Close()
 for _,q:=range []string{
  "CREATE TABLE writers (id INTEGER PRIMARY KEY, email TEXT, active BOOLEAN, role TEXT, biography TEXT, password_hash TEXT)",
  "CREATE TABLE posts (id INTEGER PRIMARY KEY, title TEXT, writer_id INTEGER REFERENCES writers(id), metadata JSON, price NUMERIC, posted_at DATETIME, thumbnail BLOB, columns REAL, table_name TEXT)",
  "CREATE TABLE labels (id INTEGER PRIMARY KEY,text TEXT)",
  "CREATE TABLE label_post (post_id INTEGER REFERENCES posts(id),label_id INTEGER REFERENCES labels(id))",
 }{if _,err:=db.Exec(q);err!=nil{t.Fatal(err)}}
 if err:=Seed(t.Context(),db);err!=nil{t.Fatal(err)}
 if err:=Seed(t.Context(),db);err==nil{t.Error("accepted nonempty tables")}
 t.Setenv("FOREST_API_TOKEN","local-test-token")
 t.Setenv("FOREST_API_ROLES","admin")
 bus:=events.New()
 var event api.Event
 events.OnTyped(bus,"Post.update",func(ctx context.Context,e api.Event)error{event=e;return nil})
 app,err:=New(db,api.Options{Authenticate:foresthooks.Authenticate,Authorize:foresthooks.Authorize,AfterCommit:PublishEvents(bus)})
 if err!=nil{t.Fatal(err)}
 defer app.Close(t.Context())
 call:=func(method,path,credential string,body io.Reader,want int)string{
  t.Helper()
  req:=httptest.NewRequest(method,path,body)
  req.Header.Set("Content-Type","application/json")
  req.Header.Set("X-Role","admin")
  if credential!=""{req.Header.Set("Authorization","Bearer "+credential)}
  w:=httptest.NewRecorder()
  app.ServeHTTP(w,req)
  if w.Code!=want{t.Fatalf("%s %s got %d %s",method,path,w.Code,w.Body)}
  return w.Body.String()
 }
 if got:=call("GET","/api/posts/1/writer","",nil,200);!strings.Contains(got,"@example.test") || strings.Contains(got,"password_hash"){t.Fatal(got)}
 if got:=call("GET","/api/posts/1/labels","",nil,200);!strings.Contains(got,"text-1"){t.Fatal(got)}
 patch:=func()io.Reader{return strings.NewReader("{\"title\":\"updated\"}")}
 call("PATCH","/api/posts/1","",patch(),401)
 call("PATCH","/api/posts/1","invalid",patch(),401)
 if event.Model!=""{t.Fatal(event)}
 call("PATCH","/api/posts/1","local-test-token",patch(),200)
 if event.Model!="Post" || event.Principal.ID!="service" {t.Fatal(event)}
}
`
