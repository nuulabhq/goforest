package main

import (
	"context"
	"database/sql"
	"encoding/xml"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/graphql"
	"github.com/nuulabhq/goforest/orm"
)

/* ───────────────────────── Domain Entities ───────────────────────── */

type Author struct {
	orm.Model
	Name  string `orm:"notNull" json:"name"`
	Email string `orm:"unique,notNull,index" json:"email"`
	Bio   string `orm:"notNull,default:''" json:"bio"`
}

func (Author) TableName() string { return "authors" }

type Tag struct {
	orm.Model
	Name string `orm:"unique,notNull" json:"name"`
	Slug string `orm:"unique,notNull,index" json:"slug"`
}

func (Tag) TableName() string { return "tags" }

type Post struct {
	orm.Model
	AuthorID  int64   `orm:"notNull,index,fk:authors(id),onDelete:CASCADE" json:"author_id"`
	Title     string  `orm:"notNull" json:"title"`
	Slug      string  `orm:"unique,notNull,index" json:"slug"`
	Body      string  `orm:"notNull" json:"body"`
	Published bool    `orm:"notNull,default:false,index" json:"published"`
	Author    *Author `orm:"belongsTo,foreignKey:author_id" json:"author,omitempty"`
	Tags      []Tag   `orm:"manyToMany:Tag,joinTable:post_tags,foreignKey:post_id,joinKey:tag_id" json:"tags,omitempty"`
}

func (Post) TableName() string { return "posts" }

type PostTag struct {
	orm.Model
	PostID int64 `orm:"notNull,index,fk:posts(id),onDelete:CASCADE" json:"post_id"`
	TagID  int64 `orm:"notNull,index,fk:tags(id),onDelete:CASCADE" json:"tag_id"`
}

func (PostTag) TableName() string { return "post_tags" }

/* ───────────────────────── App Config & Bootstrap ───────────────────────── */

type AppConfig struct {
	SQLiteDSN string
	ViewsDir  string
}

type MossCMSApp struct {
	App        *forest.App
	Engine     *orm.Engine
	SQLDB      *sql.DB
	CacheStore *cache.MemoryStore
	Authors    *orm.Repository[Author]
	Tags       *orm.Repository[Tag]
	Posts      *orm.Repository[Post]
	PostTags   *orm.Repository[PostTag]
}

func NewMossCMSApp(ctx context.Context, cfg AppConfig) (*MossCMSApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = "file:mosscms?mode=memory&cache=shared"
	}
	if cfg.ViewsDir == "" {
		cfg.ViewsDir = defaultViewsDir()
	}

	sqlDB, err := sql.Open("sqlite", cfg.SQLiteDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if _, err := sqlDB.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("enable foreign_keys: %w", err)
	}

	engine := orm.NewSQL(sqlDB, orm.SQLiteDialect{})
	models := []any{Author{}, Tag{}, Post{}, PostTag{}}
	if err := engine.AutoMigrate(ctx, models...); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("auto-migrate: %w", err)
	}
	report, err := engine.VerifyModels(ctx, models...)
	if err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("verify models: %w", err)
	}
	if err := report.Err(); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	ve, err := forest.NewViewsDir(cfg.ViewsDir, template.FuncMap{
		"upper": strings.ToUpper,
	}, true, "*.html")
	if err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("load views dir %q: %w", cfg.ViewsDir, err)
	}

	cacheStore := cache.NewMemory(cache.MemoryConfig{
		MaxEntries: 1024,
		DefaultTTL: 5 * time.Minute,
	})

	authorRepo := orm.NewRepository[Author](engine)
	tagRepo := orm.NewRepository[Tag](engine)
	postRepo := orm.NewRepository[Post](engine)
	postTagRepo := orm.NewRepository[PostTag](engine)

	apiMod := forest.NewModule("cms_api").Controllers(&CMSAPIController{
		engine:     engine,
		authors:    authorRepo,
		tags:       tagRepo,
		posts:      postRepo,
		postTags:   postTagRepo,
		cacheStore: cacheStore,
	})

	ssrMod := forest.NewModule("cms_ssr").SkipGlobalPrefix().Controllers(&SSRBlogController{
		posts: postRepo,
	})

	gqlMod := graphql.Module(graphql.ModuleOptions{
		Path:               "/graphql",
		UseHTTPStatusCodes: true,
		Resolvers: []any{
			&MossGraphQLResolver{posts: postRepo},
		},
	})

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		cache.Module(cacheStore),
		apiMod,
		ssrMod,
		gqlMod,
	},
		forest.WithName("MossCMS"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithViews(ve),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "MossCMS Headless & SSR Blog API",
			Version:     "1.0.0",
			Description: "Headless + SSR MVC Blog & CMS built on Forest",
		}),
	)

	app.Use(
		forest.Recover(app.Logger()),
		forest.RequestID(),
	)

	if err := app.Init(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return &MossCMSApp{
		App:        app,
		Engine:     engine,
		SQLDB:      sqlDB,
		CacheStore: cacheStore,
		Authors:    authorRepo,
		Tags:       tagRepo,
		Posts:      postRepo,
		PostTags:   postTagRepo,
	}, nil
}

func (m *MossCMSApp) Close(ctx context.Context) error {
	_ = m.App.Close(ctx)
	return m.SQLDB.Close()
}

func defaultViewsDir() string {
	candidates := []string{
		"views",
		filepath.Join("examples", "11_cms_blog", "views"),
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			return c
		}
	}
	return "views"
}

/* ───────────────────────── Headless JSON API Controller ───────────────────────── */

type CreateAuthorReq struct {
	Name  string `json:"name" validate:"required,min=2"`
	Email string `json:"email" validate:"required,email"`
	Bio   string `json:"bio"`
}

type CreateTagReq struct {
	Name string `json:"name" validate:"required,min=1"`
	Slug string `json:"slug" validate:"required,min=1"`
}

type CreatePostReq struct {
	AuthorID  int64   `json:"author_id" validate:"required,gt=0"`
	Title     string  `json:"title" validate:"required,min=3"`
	Slug      string  `json:"slug" validate:"required,min=2"`
	Body      string  `json:"body" validate:"required,min=3"`
	Published bool    `json:"published"`
	TagIDs    []int64 `json:"tag_ids"`
}

type CMSAPIController struct {
	engine     *orm.Engine
	authors    *orm.Repository[Author]
	tags       *orm.Repository[Tag]
	posts      *orm.Repository[Post]
	postTags   *orm.Repository[PostTag]
	cacheStore *cache.MemoryStore
}

func (cc *CMSAPIController) Prefix() string { return "" }

func (cc *CMSAPIController) Routes(r *forest.Router) {
	r.POST("/authors", forest.Handle(func(c *forest.Ctx, req CreateAuthorReq) (*Author, error) {
		author := &Author{
			Name:  req.Name,
			Email: strings.ToLower(strings.TrimSpace(req.Email)),
			Bio:   req.Bio,
		}
		if err := cc.authors.Create(c.Context(), author); err != nil {
			return nil, forest.Conflict("author already exists: %v", err)
		}
		return author, nil
	})).Summary("Create blog author").Tags("Authors")

	r.POST("/tags", forest.Handle(func(c *forest.Ctx, req CreateTagReq) (*Tag, error) {
		tag := &Tag{
			Name: strings.TrimSpace(req.Name),
			Slug: strings.ToLower(strings.TrimSpace(req.Slug)),
		}
		if err := cc.tags.Create(c.Context(), tag); err != nil {
			return nil, forest.Conflict("tag already exists: %v", err)
		}
		return tag, nil
	})).Summary("Create content tag").Tags("Tags")

	r.POST("/posts", forest.Handle(func(c *forest.Ctx, req CreatePostReq) (*Post, error) {
		var post Post
		err := cc.engine.Transaction(c.Context(), func(txCtx context.Context) error {
			post = Post{
				AuthorID:  req.AuthorID,
				Title:     req.Title,
				Slug:      strings.ToLower(strings.TrimSpace(req.Slug)),
				Body:      req.Body,
				Published: req.Published,
			}
			if err := cc.posts.Create(txCtx, &post); err != nil {
				return forest.Conflict("post slug already exists: %v", err)
			}
			for _, tid := range req.TagIDs {
				pt := PostTag{PostID: post.ID, TagID: tid}
				if err := cc.postTags.Create(txCtx, &pt); err != nil {
					return forest.BadRequest("invalid tag_id %d: %v", tid, err)
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if post.Published {
			_ = cc.cacheStore.InvalidateTag(c.Context(), "posts")
		}
		hydrated, err := cc.posts.Query().
			Preload("Author", "Tags").
			WhereEq("id", post.ID).
			First(c.Context())
		if err != nil {
			return &post, nil
		}
		return hydrated, nil
	})).Summary("Create blog post").Tags("Posts")

	r.POST("/posts/:id/publish", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		post, err := cc.posts.FindByID(c.Context(), int64(id))
		if err != nil {
			return forest.NotFound("post not found")
		}
		post.Published = true
		if err := cc.posts.Update(c.Context(), post); err != nil {
			return err
		}
		if err := cc.cacheStore.InvalidateTag(c.Context(), "posts"); err != nil {
			return err
		}
		hydrated, err := cc.posts.Query().
			Preload("Author", "Tags").
			WhereEq("id", post.ID).
			First(c.Context())
		if err != nil {
			return c.OK(post)
		}
		return c.OK(hydrated)
	}).Summary("Publish draft post and invalidate posts cache tag").Tags("Posts")

	r.GET("/posts", func(c *forest.Ctx) error {
		posts, err := cc.posts.Query().
			WhereEq("published", true).
			Preload("Author", "Tags").
			OrderBy("id", orm.Asc).
			Limit(50).
			All(c.Context())
		if err != nil {
			return err
		}
		return c.OK(map[string]any{
			"count": len(posts),
			"posts": posts,
		})
	}).Interceptors(cache.InterceptorWithOptions(cache.InterceptorOptions{
		Store: cc.cacheStore,
		TTL:   5 * time.Minute,
		Tags:  []string{"posts"},
	})).Summary("List published posts (tag-cached)").Tags("Posts")
}

/* ───────────────────────── SSR MVC Views + Streaming RSS Feed ───────────────────────── */

type SSRBlogController struct {
	posts *orm.Repository[Post]
}

func (sc *SSRBlogController) Prefix() string { return "" }

func (sc *SSRBlogController) Routes(r *forest.Router) {
	r.GET("/", func(c *forest.Ctx) error {
		posts, err := sc.posts.Query().
			WhereEq("published", true).
			Preload("Author", "Tags").
			OrderBy("id", orm.Desc).
			Limit(20).
			All(c.Context())
		if err != nil {
			return err
		}
		return c.RenderLayout(200, "layout.html", "index.html", map[string]any{
			"Title": "Home",
			"Posts": posts,
		})
	}).Summary("SSR Blog Home").Tags("SSR")

	r.GET("/blog/:slug", func(c *forest.Ctx) error {
		slug := c.Param("slug")
		post, err := sc.posts.Query().
			WhereEq("slug", slug).
			WhereEq("published", true).
			Preload("Author", "Tags").
			First(c.Context())
		if err != nil {
			return forest.NotFound("post not found")
		}
		return c.RenderLayout(200, "layout.html", "post.html", map[string]any{
			"Title": post.Title,
			"Post":  post,
		})
	}).Summary("SSR Blog Post Page").Tags("SSR")

	r.GET("/rss.xml", func(c *forest.Ctx) error {
		posts, err := sc.posts.Query().
			WhereEq("published", true).
			Preload("Author").
			OrderBy("id", orm.Desc).
			Limit(50).
			All(c.Context())
		if err != nil {
			return err
		}
		return c.StreamChunks("application/rss+xml; charset=utf-8", func(write func([]byte) error) error {
			if err := write([]byte(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" +
				`<rss version="2.0"><channel><title>MossCMS Feed</title><link>https://mosscms.local</link><description>MossCMS Published Posts</description>` + "\n")); err != nil {
				return err
			}
			for _, p := range posts {
				item := rssItem{
					Title:       p.Title,
					Link:        "https://mosscms.local/blog/" + p.Slug,
					Description: p.Body,
					GUID:        p.Slug,
				}
				if p.Author != nil {
					item.Author = p.Author.Name
				}
				raw, err := xml.Marshal(item)
				if err != nil {
					return err
				}
				if err := write(append(raw, '\n')); err != nil {
					return err
				}
			}
			return write([]byte("</channel></rss>\n"))
		})
	}).Summary("Stream RSS 2.0 XML feed").Tags("SSR")
}

type rssItem struct {
	XMLName     xml.Name `xml:"item"`
	Title       string   `xml:"title"`
	Link        string   `xml:"link"`
	Description string   `xml:"description"`
	Author      string   `xml:"author,omitempty"`
	GUID        string   `xml:"guid"`
}

/* ───────────────────────── GraphQL Resolver ───────────────────────── */

type GQLPost struct {
	ID         int64    `json:"id"`
	Title      string   `json:"title"`
	Slug       string   `json:"slug"`
	Body       string   `json:"body"`
	AuthorName string   `json:"authorName"`
	Tags       []string `json:"tags"`
}

type MossGraphQLResolver struct {
	posts *orm.Repository[Post]
}

func (res *MossGraphQLResolver) Register(s *graphql.Schema) {
	graphql.Query(s, "publishedPosts", func(c *forest.Ctx, _ graphql.NoArgs) ([]GQLPost, error) {
		posts, err := res.posts.Query().
			WhereEq("published", true).
			Preload("Author", "Tags").
			OrderBy("id", orm.Asc).
			Limit(50).
			All(c.Context())
		if err != nil {
			return nil, err
		}
		out := make([]GQLPost, len(posts))
		for i, p := range posts {
			authorName := ""
			if p.Author != nil {
				authorName = p.Author.Name
			}
			tagNames := make([]string, len(p.Tags))
			for j, tg := range p.Tags {
				tagNames[j] = tg.Name
			}
			out[i] = GQLPost{
				ID:         p.ID,
				Title:      p.Title,
				Slug:       p.Slug,
				Body:       p.Body,
				AuthorName: authorName,
				Tags:       tagNames,
			}
		}
		return out, nil
	}, graphql.WithDescription("Fetch all published blog posts with author and tags"))
}
