package rag

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileLoaderAndSmartChunkers(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "nested")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "guide.md"), []byte("# Intro\nHello Forest.\n\n## Details\nMore info about RAG chunking here.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "page.html"), []byte("<html><head><style>body{}</style></head><body><h1>Title</h1><script>bad()</script><p>Clean body text.</p></body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "data.csv"), []byte("name,role\nAda,engineer\nGrace,admiral\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	loader := FileLoader{Root: dir}
	mdDocs, err := loader.LoadGlob("*.md")
	if err != nil || len(mdDocs) != 1 || mdDocs[0].ID != "guide.md" {
		t.Fatalf("LoadGlob(*.md): %+v err=%v", mdDocs, err)
	}
	allDocs, err := loader.LoadGlob("**/*")
	if err != nil || len(allDocs) != 3 {
		t.Fatalf("LoadGlob(**/*): count=%d err=%v", len(allDocs), err)
	}
	for _, d := range allDocs {
		switch d.ID {
		case "nested/page.html":
			if strings.Contains(d.Text, "bad()") || !strings.Contains(d.Text, "Clean body text.") {
				t.Fatalf("unexpected HTML extraction: %q", d.Text)
			}
		case "nested/data.csv":
			if !strings.Contains(d.Text, "name: Ada, role: engineer") {
				t.Fatalf("unexpected CSV extraction: %q", d.Text)
			}
		}
	}

	// MarkdownChunk annotates headings and preserves rune offsets.
	chunks := MarkdownChunk(mdDocs[0], 40, 5)
	if len(chunks) < 2 {
		t.Fatalf("expected >= 2 markdown chunks, got %d", len(chunks))
	}
	if chunks[0].Metadata["heading"] != "Intro" {
		t.Fatalf("first chunk heading = %q", chunks[0].Metadata["heading"])
	}
	runes := []rune(mdDocs[0].Text)
	for _, c := range chunks {
		if got := string(runes[c.Start:c.End]); got != c.Text {
			t.Fatalf("offset mismatch [%d:%d]: got %q want %q", c.Start, c.End, got, c.Text)
		}
	}
}

func TestQdrantStoreHTTP(t *testing.T) {
	var stored []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("api-key") != "secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/collections/docs":
			_, _ = w.Write([]byte(`{"result":true}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/points/delete"):
			stored = nil
			_, _ = w.Write([]byte(`{"result":{"status":"acknowledged"}}`))
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/points"):
			var body struct {
				Points []map[string]any `json:"points"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			stored = body.Points
			_, _ = w.Write([]byte(`{"result":{"status":"acknowledged"}}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/points/search"):
			var results []map[string]any
			for _, p := range stored {
				results = append(results, map[string]any{
					"score":   0.98,
					"payload": p["payload"],
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": results})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store, err := NewQdrantStore(QdrantConfig{
		BaseURL:    srv.URL,
		Collection: "docs",
		APIKey:     "secret",
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.EnsureCollection(ctx, 2); err != nil {
		t.Fatalf("EnsureCollection: %v", err)
	}
	err = store.Upsert(ctx, "doc-1", []VectorRecord{{
		Hit:    Hit{Document: Document{ID: "doc-1", Text: "hello qdrant", Metadata: map[string]string{"env": "prod"}}, Start: 0, End: 12},
		Vector: []float32{1, 0},
	}})
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	hits, err := store.Search(ctx, []float32{1, 0}, map[string]string{"env": "prod"}, 3)
	if err != nil || len(hits) != 1 || hits[0].Text != "hello qdrant" || hits[0].Metadata["env"] != "prod" {
		t.Fatalf("Search: hits=%+v err=%v", hits, err)
	}
}

func TestPGVectorValidationAndFormat(t *testing.T) {
	if _, err := NewPGVectorStore(nil, ""); err == nil {
		t.Fatal("expected error for nil pool")
	}
	if got := formatPGVector([]float32{0.5, -1, 0.25}); got != "[0.5,-1,0.25]" {
		t.Fatalf("formatPGVector = %q", got)
	}
}

func TestCohereVoyageRerankersAndRRF(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cohere/rerank":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"index": 1, "relevance_score": 0.99},
					{"index": 0, "relevance_score": 0.20},
				},
			})
		case "/voyage/rerank":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"index": 1, "relevance_score": 0.95},
					{"index": 0, "relevance_score": 0.10},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	input := []Hit{
		{Document: Document{ID: "a", Text: "first"}, Start: 0, End: 5},
		{Document: Document{ID: "b", Text: "second"}, Start: 0, End: 6},
	}
	cohere := CohereReranker("k", "", srv.URL+"/cohere", srv.Client())
	got, err := cohere(context.Background(), "query", input)
	if err != nil || len(got) != 2 || got[0].ID != "b" || got[0].Score != 0.99 {
		t.Fatalf("cohere rerank: %+v err=%v", got, err)
	}

	voyage := VoyageReranker("k", "", srv.URL+"/voyage", srv.Client())
	got, err = voyage(context.Background(), "query", input)
	if err != nil || len(got) != 2 || got[0].ID != "b" || got[0].Score != 0.95 {
		t.Fatalf("voyage rerank: %+v err=%v", got, err)
	}

	fused := ReciprocalRankFusion(60,
		[]Hit{{Document: Document{ID: "a", Text: "first"}}, {Document: Document{ID: "b", Text: "second"}}},
		[]Hit{{Document: Document{ID: "b", Text: "second"}}, {Document: Document{ID: "c", Text: "third"}}},
	)
	if len(fused) != 3 || fused[0].ID != "b" {
		t.Fatalf("RRF = %+v", fused)
	}
}
