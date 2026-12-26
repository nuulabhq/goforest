package api

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// BenchmarkSDKQueries runs the two SDK wire formats against the same schema,
// rows, role and page size. The cursor starts on the first page. Setup and seeding
// happen outside the measured loop. Requests use an in-process HTTP handler.
func BenchmarkSDKQueries(b *testing.B) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		b.Run(dialect, func(b *testing.B) {
			db, doc := database(b, dialect)
			// Temporary data is scoped to this one connection only.
			for range 40 {
				if _, err := db.Exec("INSERT INTO authors(tenant_id,name) VALUES ('a','Amy')"); err != nil {
					b.Fatal(err)
				}
			}
			app := harness(b, db, doc, editor, Options{})
			for _, scenario := range []struct{ name, method, path, body string }{
				{"REST", "GET", "/api/authors?limit=20&sort=name&cursor=&include=books.author&where=%7B%22name%22%3A%7B%22contains%22%3A%22A%22%7D%7D", ""},
				{"GraphQL", "POST", "/graphql", `{"query":"query($where:JSON){pageAuthor(limit:20, sort:\"name\", where:$where){items{id name books{id title author_id published author{id name}}} limit offset has_more next_cursor}}","variables":{"where":{"name":{"contains":"A"}}}}`},
			} {
				b.Run(scenario.name, func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						w := httptest.NewRecorder()
						req := httptest.NewRequest(scenario.method, scenario.path, strings.NewReader(scenario.body))
						req.Header.Set("Content-Type", "application/json")
						app.ServeHTTP(w, req)
						if w.Code != 200 || !strings.Contains(w.Body.String(), `"has_more":true`) {
							b.Fatalf("%d: %s", w.Code, w.Body)
						}
					}
				})
			}
		})
	}
}
