package generate

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint/api"
	"github.com/nuulabhq/goforest/blueprint/dbconn"
)

func TestTypeScriptSDK(t *testing.T) {
	tsc, err := exec.LookPath("tsc")
	if err != nil {
		tsc, err = filepath.Abs("../../docs/node_modules/.bin/tsc")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(tsc); err != nil {
			t.Skip("install the documentation dependencies for the TypeScript check")
		}
	}
	files := render(t, sampleDoc(t), Options{SDK: true})
	files["sdk/check.ts"] = `
import { createClient, type Models, type Inputs } from "./forest.js";
const app = createClient();
const input: Inputs["Post"] = {
  title: "example", writer_id: 5, posted_at: "2026-03-01T00:00:00Z",
  metadata: {}, price: "12.95", thumbnail: "YWJj", columns: 2,
};
async function example() {
  const post = await app.Post.create(input);
  const labels = await app.Post.relations.labels(post.id, { limit: 4, filter: { text: "report" } });
  const label: Models["Label"] = labels.items[0];
  const writer = await app.Post.relations.writer(post.id);
  // @ts-expect-error writer is read-only
  await app.Writer.update(1, { email: "alice@example.test" });
  // @ts-expect-error permission excludes password hashes
  writer?.password_hash;
  // @ts-expect-error security-sensitive models remain private
  app.PrivateKey;
  // @ts-expect-error primary key is never a writable field
  await app.Post.update(post.id, { id: 1 });
  return label;
}
`
	run(t, writeProject(t, files), tsc, "--strict", "--target", "ES2022", "--module", "NodeNext", "--noEmit", "sdk/check.ts")
}

func TestSDKTransports(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js required for JavaScript SDK checks")
	}
	for _, transport := range []string{"REST", "GraphQL"} {
		t.Run(transport, func(t *testing.T) {
			doc := sampleDoc(t)
			doc.REST = transport == "REST"
			doc.GraphQL = !doc.REST
			files := render(t, doc, Options{SDK: true})
			files["sdk/check.js"] = `
import assert from "node:assert/strict";
import { createClient } from "./forest.js";
if (typeof globalThis.fetch === "undefined") process.exit(0);
const client = createClient({baseURL:process.argv[2],token:()=>"local-test-token"});
const post = await client.Post.create({title:"example",writer_id:1,posted_at:"2026-03-01T00:00:00Z",metadata:{x:10},price:"1.25",thumbnail:"YWJj",columns:2});
assert.equal(post.title,"example");
assert.equal((await client.Post.list({limit:1,offset:0,sort:"-id",filter:{title:"example"}})).items[0].id,post.id);
assert.equal((await client.Post.relations.writer(post.id)).email,"user@example.test");
assert.equal((await client.Writer.relations.posts(1, {limit:1})).items[0].id,post.id);
assert.equal((await client.Post.update(post.id,{title:"changed"})).title,"changed");
assert.equal((await client.Post.get(post.id)).title,"changed");
await client.Post.delete(post.id);
assert.equal(await client.Post.get(post.id), null);
assert.equal(await client.Post.relations.writer(post.id), null);
assert.deepEqual((await client.Post.list()).items,[]);
`
			dir := writeProject(t, files)
			db, err := dbconn.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			for _, q := range []string{
				"CREATE TABLE writers (id INTEGER PRIMARY KEY, email TEXT, active BOOLEAN, role TEXT, biography TEXT, password_hash TEXT)",
				"INSERT INTO writers(id,email,active,role) VALUES (1,'user@example.test',1,'reader')",
				"CREATE TABLE posts (id INTEGER PRIMARY KEY, title TEXT, writer_id INTEGER REFERENCES writers(id), metadata JSON, price NUMERIC, posted_at DATETIME, thumbnail BLOB, columns REAL, table_name TEXT)",
			} {
				if _, err := db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			server, err := api.New(db, doc, api.Options{Authenticate: func(c *forest.Ctx) (api.Principal, error) {
				if c.BearerToken() != "local-test-token" {
					t.Error("missing bearer token")
				}
				return api.Principal{ID: "user", Roles: []string{"admin"}}, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			app := forest.New(nil)
			defer app.Close(t.Context())
			server.Register(app.Router())
			http := httptest.NewServer(app)
			defer http.Close()
			run(t, dir, node, "sdk/check.js", http.URL)
		})
	}
}
