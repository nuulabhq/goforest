package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint"
)

type testPage struct {
	Items []struct {
		ID       int      `json:"id"`
		Name     string   `json:"name"`
		Books    []record `json:"books"`
		AuthorID int      `json:"author_id"`
		TagID    int      `json:"tag_id"`
	} `json:"items"`
	HasMore bool   `json:"has_more"`
	Next    string `json:"next_cursor"`
}

func pageData(t *testing.T, raw string) testPage {
	t.Helper()
	var p testPage
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatalf("bad page %s: %v", raw, err)
	}
	return p
}

func checkAdvancedQueries(t *testing.T, db *sql.DB, doc blueprint.Document) {
	t.Helper()
	app := harness(t, db, doc, editor, Options{})
	match := `{"id":{"gte":1,"lt":4,"in":[1,2,3]},"name":{"contains":"A","ne":"Adam"}}`
	path := "/api/authors?cursor=&sort=-name&include=books.author,books&limit=1&where=" + url.QueryEscape(match)
	first := pageData(t, call(t, app, "GET", path, "", 200))
	if len(first.Items) != 1 || first.Items[0].Name != "Ann" || len(first.Items[0].Books) != 1 || first.Items[0].Books[0]["author"].(record)["name"] != "Ann" || !first.HasMore || first.Next == "" {
		t.Fatalf("first page: %+v", first)
	}
	second := pageData(t, call(t, app, "GET", strings.Replace(path, "cursor=", "cursor="+first.Next, 1), "", 200))
	if len(second.Items) != 1 || second.Items[0].Name != "Ada" || len(second.Items[0].Books) != 2 || second.HasMore || second.Next != "" {
		t.Fatalf("second page: %+v", second)
	}
	got := call(t, app, "GET", "/api/authors/1?include=books.author,profile,tags", "", 200)
	if !strings.Contains(got, `"profile":{"bio":"Writer"}`) || !strings.Contains(got, `"tags":[{"id":1,"name":"public"}]`) || strings.Count(got, `"author":{"id":1,"name":"Ada"}`) != 2 {
		t.Fatal(got)
	}
	got = call(t, app, "GET", "/api/authors/1/books?cursor=&include=author&where="+url.QueryEscape(`{"id":{"gt":1,"lte":2},"published":false}`), "", 200)
	if !strings.Contains(got, `"title":"AI"`) || strings.Contains(got, `"title":"Go"`) || !strings.Contains(got, `"author":{"id":1`) {
		t.Fatal(got)
	}
	// The page envelope and regular list field use the same predicate parser.
	gq := `query($where:JSON,$next:String){a:pageAuthor(limit:1,where:$where,cursor:$next,sort:"-name"){rows:items{id books(where:{published:false}){title}} has_more next_cursor limit offset}}`
	var where record
	if err := json.Unmarshal([]byte(match), &where); err != nil {
		t.Fatal(err)
	}
	got = graph(t, app, gq, record{"where": where}, 200)
	if !strings.Contains(got, `"rows":[{"books":[{"title":"SQL"}],"id":3}]`) || !strings.Contains(got, first.Next) {
		t.Fatal(got)
	}
	got = graph(t, app, gq, record{"where": where, "next": first.Next}, 200)
	if !strings.Contains(got, `"id":1`) || !strings.Contains(got, `"next_cursor":null`) || !strings.Contains(got, `"has_more":false`) {
		t.Fatal(got)
	}
	got = graph(t, app, `{listBook(where:{author_id:{in:[1,3]}, title:{contains:"Go"}}){title}}`, nil, 200)
	if got != `{"data":{"listBook":[{"title":"Go"}]}}` {
		t.Fatal(got)
	}
	// INSERT before and DELETE at the position must not skip/repeat a row.
	if _, err := db.Exec("INSERT INTO authors(tenant_id,name) VALUES ('a','Ann'),('a','Bea')"); err != nil {
		t.Fatal(err)
	}
	p := pageData(t, call(t, app, "GET", "/api/authors?cursor=&sort=name&limit=2", "", 200))
	if len(p.Items) != 2 || p.Items[1].ID != 3 || p.Next == "" {
		t.Fatal(p)
	}
	if _, err := db.Exec("INSERT INTO authors(tenant_id,name) VALUES ('a','Aaa')"); err != nil {
		t.Fatal(err)
	}
	got = call(t, app, "GET", "/api/authors?sort=name&limit=2&cursor="+p.Next, "", 200)
	if !strings.Contains(got, `"id":5`) || !strings.Contains(got, `"id":6`) || strings.Contains(got, `"id":3`) {
		t.Fatal(got)
	}
	if _, err := db.Exec("DELETE FROM authors WHERE id=3"); err != nil {
		t.Fatal(err)
	}
	if got2 := call(t, app, "GET", "/api/authors?sort=name&limit=2&cursor="+p.Next, "", 200); got != got2 {
		t.Fatal(got, got2)
	}
	if _, err := db.Exec("INSERT INTO authors(tenant_id,name) VALUES ('a','100%_'),('a',NULL),('a',NULL)"); err != nil {
		t.Fatal(err)
	}
	a := doc.Models["Author"]
	name := a.Fields["name"]
	name.Nullable = true
	a.Fields["name"] = name
	doc.Models["Author"] = a
	app = harness(t, db, doc, editor, Options{})
	got = call(t, app, "GET", "/api/authors?where="+url.QueryEscape(`{"name":{"contains":"%_"}}`), "", 200)
	if !strings.Contains(got, `"name":"100%_"`) || strings.Count(got, `"name":`) != 1 {
		t.Fatal(got)
	}
	p = pageData(t, call(t, app, "GET", "/api/authors?cursor=&limit=1&sort=-name&where="+url.QueryEscape(`{"name":{"isNull":true}}`), "", 200))
	if len(p.Items) != 1 || p.Items[0].ID != 9 || p.Next == "" {
		t.Fatal(p)
	}
	got = call(t, app, "GET", "/api/authors?cursor="+p.Next+"&limit=1&sort=-name&where="+url.QueryEscape(`{"name":{"isNull":true}}`), "", 200)
	if got != `{"has_more":false,"items":[{"id":10,"name":null}],"limit":1,"next_cursor":null,"offset":0}` {
		t.Fatal(got)
	}
	// Composite key cursor, with a duplicate left-hand key across two pages.
	link := doc.Models["Link"]
	link.Policy = blueprint.Policy{Read: []string{"editor"}, Fields: []string{"author_id", "tag_id"}}
	doc.Models["Link"] = link
	if _, err := db.Exec("INSERT INTO links VALUES('a',1,3)"); err != nil {
		t.Fatal(err)
	}
	app = harness(t, db, doc, editor, Options{})
	var ids []string
	token := ""
	for range 4 {
		p := pageData(t, call(t, app, "GET", "/api/links?cursor="+token+"&limit=1", "", 200))
		if len(p.Items) != 1 {
			t.Fatal(p)
		}
		ids = append(ids, fmt.Sprintf("%d/%d", p.Items[0].AuthorID, p.Items[0].TagID))
		token = p.Next
		if token == "" {
			break
		}
	}
	if !reflect.DeepEqual(ids, []string{"1/1", "1/3", "3/2"}) {
		t.Fatal(ids)
	}
}

func TestAdvancedQueries(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres", "mysql"} {
		t.Run(dialect, func(t *testing.T) { db, doc := database(t, dialect); checkAdvancedQueries(t, db, doc) })
	}
}

func TestAdvancedQueryBoundaries(t *testing.T) {
	db, doc := database(t, "sqlite")
	app := harness(t, db, doc, editor, Options{})
	for _, bad := range []string{
		`{"password":"hidden"}`, `{"tenant_id":"b"}`, `{"name":{"like":"%"}}`, `{"name":{"contains":3}}`, `{"id":{"in":[]}}`, `{"id":{"in":[1,null]}}`, `{"id":{"isNull":"true"}}`, `{"id":{"gte":1,"gte":2}}`, `{"id":1,"id":2}`, `{"id":{"gt":1}} trailing`, `{"id":{}}`, `{"id":{"gte":"not-a-number"}}`,
	} {
		call(t, app, "GET", "/api/authors?where="+url.QueryEscape(bad), "", 400)
	}
	for _, bad := range []string{"books.missing", "links", "books..author", "books.author.books.author.books.author", "", "password"} {
		call(t, app, "GET", "/api/authors?include="+bad, "", 400)
	}
	call(t, app, "GET", "/api/authors?include=books&include=books", "", 400)
	call(t, app, "GET", "/api/authors?cursor=nope", "", 400)
	cursor := pageData(t, call(t, app, "GET", "/api/authors?cursor=&limit=1", "", 200)).Next
	if cursor == "" {
		t.Fatal("missing cursor")
	}
	for _, path := range []string{"/api/authors?sort=name&cursor=", "/api/authors?filter[name]=Ada&cursor=", "/api/authors?offset=1&cursor=", "/api/books?cursor="} {
		call(t, app, "GET", path+cursor, "", 400)
	}
	// A hidden primary key must never enter a cursor. The page can still use offsets.
	if _, err := db.Exec("INSERT INTO profiles(tenant_id,bio,author_id) VALUES ('a','Writer2',3)"); err != nil {
		t.Fatal(err)
	}
	p := pageData(t, call(t, app, "GET", "/api/profiles?cursor=&limit=1", "", 200))
	if !p.HasMore || p.Next != "" {
		t.Fatal(p)
	}
	graph(t, app, `{pageAuthor(where:{password:"x"}){items{name}}}`, nil, 400)
	graph(t, app, `{pageAuthor(limit:100){items{books(limit:100){id}}}}`, nil, 400)
	var denied = Principal{ID: "reader", Roles: []string{"reader"}, TenantID: "a"}
	reader := harness(t, db, doc, denied, Options{})
	call(t, reader, "GET", "/api/authors?include=books.author.profile", "", 403)
	graph(t, reader, `{pageAuthor{items{profile{bio}}}}`, nil, 403)
	restricted := harness(t, db, doc, editor, Options{Authorize: func(_ context.Context, _ Principal, _, model string) error {
		if model == "Book" {
			return forest.Forbidden("denied")
		}
		return nil
	}})
	call(t, restricted, "GET", "/api/authors?include=books", "", 403)
}

func TestRESTBatchedIncludes(t *testing.T) {
	db, doc := database(t, "sqlite")
	for i := range 30 {
		if _, err := db.Exec("INSERT INTO authors(tenant_id,name) VALUES ('a',?)", fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(db, doc, Options{})
	if err != nil {
		t.Fatal(err)
	}
	counter := &countedDB{DB: db}
	r := request{Server: s, ctx: t.Context(), sql: counter, principal: editor}
	ep := endpoint{model: "Author", action: "list"}
	if _, err := r.get(ep, "", "limit=32&include=books,books.author"); err != nil {
		t.Fatal(err)
	}
	if counter.calls != 3 {
		t.Fatalf("got %d queries for 32 parents, expected 3", counter.calls)
	}
	for _, arg := range []string{"include=books.author.books", "include=unknown", "where=%7B%22password%22%3A1%7D"} {
		if _, err := r.get(ep, "", arg); err == nil {
			t.Fatal(arg)
		}
	}
	if counter.calls != 3 {
		t.Fatal("denied include executed SQL")
	}
}
