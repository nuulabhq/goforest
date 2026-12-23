package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/e2e"
)

func TestMossCMSE2E(t *testing.T) {
	// Copy views to a temp dir so we can also verify hot-reload (reload: true).
	viewsDir := t.TempDir()
	for _, name := range []string{"layout.html", "index.html", "post.html"} {
		src, err := os.ReadFile(filepath.Join("views", name))
		if err != nil {
			t.Fatalf("read view %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(viewsDir, name), src, 0o644); err != nil {
			t.Fatalf("write temp view %s: %v", name, err)
		}
	}

	cms, err := NewMossCMSApp(t.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:mosscms_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		ViewsDir:  viewsDir,
	})
	if err != nil {
		t.Fatalf("NewMossCMSApp: %v", err)
	}
	defer cms.Close(t.Context())

	suite := e2e.Start(t, cms.App)

	// 1. Create Author and Tags
	var author Author
	suite.Post("/api/authors").JSON(map[string]any{
		"name":  "Elena Vance",
		"email": "elena@mosscms.dev",
		"bio":   "Systems writer and Go enthusiast",
	}).Do().ExpectCreated().DecodeJSON(&author)

	var tagGo, tagForest Tag
	suite.Post("/api/tags").JSON(map[string]any{
		"name": "Go",
		"slug": "go",
	}).Do().ExpectCreated().DecodeJSON(&tagGo)

	suite.Post("/api/tags").JSON(map[string]any{
		"name": "Forest",
		"slug": "forest",
	}).Do().ExpectCreated().DecodeJSON(&tagForest)

	// 2. Create first published post with ManyToMany tags
	var post1 Post
	suite.Post("/api/posts").JSON(map[string]any{
		"author_id": author.ID,
		"title":     "Building Fast SSR Blogs in Go",
		"slug":      "fast-ssr-blogs-go",
		"body":      "Forest combines MVC HTML views with a headless JSON & GraphQL API.",
		"published": true,
		"tag_ids":   []int64{tagGo.ID, tagForest.ID},
	}).Do().ExpectCreated().DecodeJSON(&post1)

	if post1.Author == nil || post1.Author.Name != "Elena Vance" {
		t.Fatalf("expected belongsTo Author preloaded, got %+v", post1.Author)
	}
	if len(post1.Tags) != 2 {
		t.Fatalf("expected 2 ManyToMany tags preloaded, got %+v", post1.Tags)
	}

	// 3. Render SSR HTML page via RenderLayout & verify title, layout chrome, author, tags
	suite.Get("/blog/fast-ssr-blogs-go").Do().
		ExpectOK().
		ExpectHeaderContains("Content-Type", "text/html").
		ExpectTitle("Building Fast SSR Blogs in Go | MossCMS").
		ExpectBodyContains(`class="moss-header"`).
		ExpectBodyContains(`class="moss-footer"`).
		ExpectBodyContains("By Elena Vance").
		ExpectBodyContains("#Go").
		ExpectBodyContains("#Forest")

	// Verify views hot-reload picks up updated layout immediately
	updatedLayout, _ := os.ReadFile(filepath.Join(viewsDir, "layout.html"))
	_ = os.WriteFile(filepath.Join(viewsDir, "layout.html"),
		[]byte(strings.ReplaceAll(string(updatedLayout), "Powered by Forest MVC", "Powered by Forest MVC v2")), 0o644)
	suite.Get("/blog/fast-ssr-blogs-go").Do().
		ExpectOK().
		ExpectBodyContains("Powered by Forest MVC v2")

	// 4. Verify CacheInterceptorWithOptions MISS -> HIT -> Tag Invalidation -> fresh MISS
	suite.Get("/api/posts").Do().
		ExpectOK().
		ExpectHeader("X-Cache", "MISS").
		ExpectJSONPath("$.count", 1)

	suite.Get("/api/posts").Do().
		ExpectOK().
		ExpectHeader("X-Cache", "HIT").
		ExpectJSONPath("$.count", 1)

	// Create a draft post (should NOT invalidate or appear in published list yet)
	var draftPost Post
	suite.Post("/api/posts").JSON(map[string]any{
		"author_id": author.ID,
		"title":     "Zero-Allocation Streaming RSS",
		"slug":      "streaming-rss",
		"body":      "Stream XML chunks directly to HTTP clients.",
		"published": false,
		"tag_ids":   []int64{tagGo.ID},
	}).Do().ExpectCreated().DecodeJSON(&draftPost)

	suite.Get("/api/posts").Do().
		ExpectOK().
		ExpectHeader("X-Cache", "HIT").
		ExpectJSONPath("$.count", 1)

	// Publish the draft -> triggers InvalidateTag("posts")!
	suite.Post(fmt.Sprintf("/api/posts/%d/publish", draftPost.ID)).Do().
		ExpectOK().
		ExpectJSONPath("$.published", true)

	suite.Get("/api/posts").Do().
		ExpectOK().
		ExpectHeader("X-Cache", "MISS").
		ExpectJSONPath("$.count", 2).
		ExpectBodyContains("Zero-Allocation Streaming RSS")

	// 5. Verify RSS XML stream via ctx.StreamChunks
	suite.Get("/rss.xml").Do().
		ExpectOK().
		ExpectHeaderContains("Content-Type", "application/rss+xml").
		ExpectBodyContains(`<rss version="2.0">`).
		ExpectBodyContains("Building Fast SSR Blogs in Go").
		ExpectBodyContains("Zero-Allocation Streaming RSS").
		ExpectBodyContains("https://mosscms.local/blog/streaming-rss")

	// 6. Verify GraphQL /graphql query for publishedPosts
	gql := suite.GraphQL(`query { publishedPosts { id title slug authorName tags } }`).
		Do().
		ExpectNoErrors()
	body := string(gql.HTTP.Body)
	if !strings.Contains(body, "Building Fast SSR Blogs in Go") ||
		!strings.Contains(body, "Zero-Allocation Streaming RSS") ||
		!strings.Contains(body, "Elena Vance") ||
		!strings.Contains(body, "Forest") {
		t.Fatalf("unexpected GraphQL publishedPosts response: %s", body)
	}
}

func BenchmarkMossCMSCachedPostsAPI(b *testing.B) {
	cms, err := NewMossCMSApp(b.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:mosscms_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		b.Fatalf("NewMossCMSApp: %v", err)
	}
	b.Cleanup(func() { _ = cms.Close(b.Context()) })

	author := &Author{Name: "Bench Author", Email: "bench@mosscms.dev"}
	_ = cms.Authors.Create(b.Context(), author)
	post := &Post{AuthorID: author.ID, Title: "Bench Post", Slug: "bench-post", Body: "Hello world", Published: true}
	_ = cms.Posts.Create(b.Context(), post)

	// Warm cache
	warm := httptest.NewRecorder()
	cms.App.ServeHTTP(warm, httptest.NewRequest(http.MethodGet, "/api/posts", nil))

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		cms.App.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/posts", nil))
		if rec.Code != http.StatusOK {
			b.Fatalf("unexpected status %d", rec.Code)
		}
	}
}
