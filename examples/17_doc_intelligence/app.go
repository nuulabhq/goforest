package main

import (
	"context"
	"database/sql"
	"fmt"
	"hash/fnv"
	"math"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/rag"
	"github.com/nuulabhq/goforest/trace"
)

/* ───────────────────────── Domain Entities ───────────────────────── */

type IndexedDoc struct {
	orm.Model
	Namespace string     `orm:"notNull,index" json:"namespace"`
	Filename  string     `orm:"notNull" json:"filename"`
	Content   string     `orm:"notNull" json:"content"`
	Embedding orm.Vector `orm:"vector:8" json:"embedding"`
}

func (IndexedDoc) TableName() string { return "indexed_docs" }

var (
	ColDocNamespace = orm.Column[string]("namespace")
)

/* ───────────────────────── Deterministic 8-Dim Vector Embedder ───────────────────────── */

func embedDocVector(text string) []float32 {
	vec := make([]float32, 8)
	for _, tok := range strings.Fields(strings.ToLower(text)) {
		tok = strings.Trim(tok, ".,!?;:\"'()[]{}#*-_`")
		if len(tok) < 2 {
			continue
		}
		h := fnv.New32a()
		_, _ = h.Write([]byte(tok))
		vec[int(h.Sum32()%8)] += 1.0
	}
	var sum float64
	for _, v := range vec {
		sum += float64(v * v)
	}
	if sum > 0 {
		norm := float32(math.Sqrt(sum))
		for i := range vec {
			vec[i] /= norm
		}
	}
	return vec
}

/* ───────────────────────── DTOs & MCP Tool Schemas ───────────────────────── */

type SearchReq struct {
	Namespace string `json:"namespace" validate:"required"`
	Query     string `json:"query" validate:"required,min=2"`
	TopK      int    `json:"top_k"`
}

type SearchHitDTO struct {
	DocID    string  `json:"doc_id"`
	Filename string  `json:"filename"`
	Snippet  string  `json:"snippet"`
	Score    float64 `json:"score"`
}

type MCPIngestIn struct {
	Namespace string `json:"namespace" jsonschema:"Document namespace (e.g. engineering, legal)"`
	Filename  string `json:"filename" jsonschema:"Filename of the document"`
	Content   string `json:"content" jsonschema:"Raw text content to chunk and embed"`
}

type MCPIngestOut struct {
	DocID     int64  `json:"doc_id"`
	Namespace string `json:"namespace"`
	Filename  string `json:"filename"`
	Chunks    int    `json:"chunks"`
}

type MCPSearchIn struct {
	Namespace string `json:"namespace" jsonschema:"Document namespace to filter by"`
	Query     string `json:"query" jsonschema:"Natural-language semantic search query"`
	TopK      int    `json:"top_k" jsonschema:"Maximum number of results to return"`
}

type MCPSearchOut struct {
	Count int            `json:"count"`
	Hits  []SearchHitDTO `json:"hits"`
}

/* ───────────────────────── SequoiaRAG Application ───────────────────────── */

type SequoiaRAGApp struct {
	App      *forest.App
	Engine   *orm.Engine
	SQLDB    *sql.DB
	Docs     *orm.Repository[IndexedDoc]
	VecStore *rag.MemoryStore
}

func NewSequoiaRAGApp(ctx context.Context, sqliteDSN string) (*SequoiaRAGApp, error) {
	if sqliteDSN == "" {
		sqliteDSN = fmt.Sprintf("file:sequoiarag_%d?mode=memory&cache=shared", time.Now().UnixNano())
	}

	sqlDB, err := sql.Open("sqlite", sqliteDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if _, err := sqlDB.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("enable foreign_keys: %w", err)
	}

	engine := orm.NewSQL(sqlDB, orm.SQLiteDialect{})
	if err := engine.AutoMigrate(ctx, IndexedDoc{}); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("auto-migrate: %w", err)
	}
	if rep, err := engine.VerifyModels(ctx, IndexedDoc{}); err != nil || rep.Err() != nil {
		_ = sqlDB.Close()
		if err != nil {
			return nil, err
		}
		return nil, rep.Err()
	}

	docRepo := orm.NewRepository[IndexedDoc](engine)
	vecStore := rag.NewMemoryStore()

	ingestDoc := func(iCtx context.Context, namespace, filename, content string) (IndexedDoc, int, error) {
		if namespace == "" {
			namespace = "default"
		}
		docVec := embedDocVector(filename + " " + content)
		doc := IndexedDoc{
			Namespace: namespace,
			Filename:  filename,
			Content:   content,
			Embedding: orm.Vector(docVec),
		}
		if err := docRepo.Create(iCtx, &doc); err != nil {
			return IndexedDoc{}, 0, err
		}

		docKey := fmt.Sprintf("doc_%d", doc.ID)
		chunks := rag.RecursiveChunk(rag.Document{
			ID:       docKey,
			Text:     content,
			Metadata: map[string]string{"namespace": namespace, "filename": filename, "doc_id": docKey},
		}, 160, 24)
		if len(chunks) == 0 {
			chunks = []rag.Hit{{
				Document: rag.Document{
					ID:       docKey,
					Text:     content,
					Metadata: map[string]string{"namespace": namespace, "filename": filename, "doc_id": docKey},
				},
			}}
		}

		records := make([]rag.VectorRecord, 0, len(chunks))
		for i, ch := range chunks {
			ch.ID = fmt.Sprintf("%s_chunk_%d", docKey, i)
			if ch.Metadata == nil {
				ch.Metadata = map[string]string{}
			}
			ch.Metadata["namespace"] = namespace
			ch.Metadata["filename"] = filename
			ch.Metadata["doc_id"] = docKey
			records = append(records, rag.VectorRecord{
				Hit:    ch,
				Vector: embedDocVector(filename + " " + ch.Text),
			})
		}
		if err := vecStore.Upsert(iCtx, docKey, records); err != nil {
			return IndexedDoc{}, 0, err
		}
		return doc, len(records), nil
	}

	searchDocs := func(sCtx context.Context, namespace, query string, topK int) ([]SearchHitDTO, error) {
		if topK <= 0 {
			topK = 5
		}
		var filter map[string]string
		if namespace != "" {
			filter = map[string]string{"namespace": namespace}
		}
		hits, err := vecStore.Search(sCtx, embedDocVector(query), filter, topK)
		if err != nil {
			return nil, err
		}
		out := make([]SearchHitDTO, 0, len(hits))
		for _, h := range hits {
			out = append(out, SearchHitDTO{
				DocID:    h.Metadata["doc_id"],
				Filename: h.Metadata["filename"],
				Snippet:  h.Text,
				Score:    h.Score,
			})
		}
		return out, nil
	}

	// Streamable HTTP MCP Server exposing TWO typed tools: ingest_document & semantic_search
	mcpSrv := mcp.NewServer("sequoiarag-mcp", "1.0.0", &mcp.ServerOptions{
		Instructions: "Ingest enterprise documents and run vector semantic search across namespaces.",
	})
	mcp.AddTool(mcpSrv, "ingest_document", "Chunk, embed, and store a document in SQLite and the vector index",
		func(tCtx context.Context, in MCPIngestIn) (MCPIngestOut, error) {
			doc, chunks, err := ingestDoc(tCtx, in.Namespace, in.Filename, in.Content)
			if err != nil {
				return MCPIngestOut{}, err
			}
			return MCPIngestOut{
				DocID:     doc.ID,
				Namespace: doc.Namespace,
				Filename:  doc.Filename,
				Chunks:    chunks,
			}, nil
		},
	)
	mcp.AddTool(mcpSrv, "semantic_search", "Search indexed documents via cosine vector similarity",
		func(tCtx context.Context, in MCPSearchIn) (MCPSearchOut, error) {
			hits, err := searchDocs(tCtx, in.Namespace, in.Query, in.TopK)
			if err != nil {
				return MCPSearchOut{}, err
			}
			return MCPSearchOut{Count: len(hits), Hits: hits}, nil
		},
	)

	apiCtrl := forest.ControllerFunc(func(r *forest.Router) {
		r.POST("/documents/upload", func(c *forest.Ctx) error {
			files, err := c.AnyFiles(forest.FileUploadConfig{
				MaxSize:  5 << 20,
				MaxCount: 10,
			})
			if err != nil {
				return err
			}
			if len(files) == 0 {
				return forest.BadRequest("no files uploaded")
			}
			ns := strings.TrimSpace(c.Request().FormValue("namespace"))
			if ns == "" {
				ns = "default"
			}

			ingested := make([]map[string]any, 0, len(files))
			for _, f := range files {
				raw, err := f.Bytes()
				if err != nil {
					return err
				}
				doc, chunks, err := ingestDoc(c.Context(), ns, f.Filename, string(raw))
				if err != nil {
					return err
				}
				ingested = append(ingested, map[string]any{
					"id":        doc.ID,
					"namespace": doc.Namespace,
					"filename":  doc.Filename,
					"chunks":    chunks,
					"vec_dims":  len(doc.Embedding),
				})
			}
			return c.Created(map[string]any{
				"namespace": ns,
				"count":     len(ingested),
				"documents": ingested,
			})
		}).Summary("Upload multiple documents via AnyFiles, chunk, and embed").Tags("Documents")

		r.GET("/documents", func(c *forest.Ctx) error {
			ns := c.Query("namespace")
			qb := docRepo.Query()
			if ns != "" {
				qb = qb.Filter(ColDocNamespace.Eq(ns))
			}
			docs, err := qb.OrderBy("id", orm.Asc).All(c.Context())
			if err != nil {
				return err
			}
			return c.OK(map[string]any{"count": len(docs), "documents": docs})
		}).Summary("List indexed documents in SQLite").Tags("Documents")

		r.POST("/search", forest.Handle(func(c *forest.Ctx, req SearchReq) (map[string]any, error) {
			hits, err := searchDocs(c.Context(), req.Namespace, req.Query, req.TopK)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"namespace": req.Namespace,
				"count":     len(hits),
				"hits":      hits,
			}, nil
		})).Summary("Run semantic vector search across indexed documents").Tags("Search")
	})

	traceStore := trace.NewMemoryStore(500)
	obs := observe.NewCollector(traceStore)
	trace.SetRecorder(obs)
	setGlobalFalse := false

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		mcp.Module(mcpSrv, "/mcp"),
		trace.Module(trace.ModuleOptions{Store: traceStore, MountAPI: true, SetGlobal: false}),
		observe.Module(observe.ModuleOptions{Collector: obs, SetGlobal: &setGlobalFalse}),
		forest.NewModule("sequoiarag").Controllers(apiCtrl),
	},
		forest.WithName("SequoiaRAG"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api/v1"),
		forest.WithOpenAPI(forest.OpenAPIConfig{Title: "SequoiaRAG Enterprise Document Intelligence & MCP API"}),
		forest.WithHealthChecks(observe.ORMHealthCheck("sqlite", engine)),
	)

	app.Use(forest.Recover(app.Logger()), forest.RequestID(), forest.Helmet())
	app.UseInterceptors(trace.Interceptor())

	if err := app.Init(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return &SequoiaRAGApp{
		App:      app,
		Engine:   engine,
		SQLDB:    sqlDB,
		Docs:     docRepo,
		VecStore: vecStore,
	}, nil
}

func (sr *SequoiaRAGApp) Close(ctx context.Context) error {
	_ = sr.App.Close(ctx)
	return sr.SQLDB.Close()
}
