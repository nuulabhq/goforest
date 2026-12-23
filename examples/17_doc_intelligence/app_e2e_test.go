package main

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/e2e"
	"github.com/nuulabhq/goforest/mcp"
)

func TestSequoiaRAGUploadSearchAndMCPToolsE2E(t *testing.T) {
	sr, err := NewSequoiaRAGApp(t.Context(), fmt.Sprintf("file:sr_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("NewSequoiaRAGApp: %v", err)
	}
	defer sr.Close(t.Context())

	suite := e2e.Start(t, sr.App)

	// 1. Upload multiple documents under distinct field names via ctx.AnyFiles
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("namespace", "engineering")

	addPart := func(field, filename, body string) {
		pw, err := mw.CreateFormFile(field, filename)
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		_, _ = pw.Write([]byte(body))
	}
	addPart("spec_doc", "kubernetes_runbook.md",
		"Kubernetes production cluster runbook: drain nodes before upgrading kubelet, verify pod disruption budgets and etcd snapshots.")
	addPart("policy_doc", "security_audit.txt",
		"Zero-trust security audit requires mutual TLS certificates, hardware security keys, and quarterly penetration testing.")
	_ = mw.Close()

	upReq, _ := http.NewRequest(http.MethodPost, suite.BaseURL()+"/api/v1/documents/upload", &buf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upResp, err := http.DefaultClient.Do(upReq)
	if err != nil {
		t.Fatalf("upload request failed: %v", err)
	}
	upBody, _ := io.ReadAll(upResp.Body)
	_ = upResp.Body.Close()
	if upResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 on multi-file upload, got %d: %s", upResp.StatusCode, string(upBody))
	}
	if !strings.Contains(string(upBody), "kubernetes_runbook.md") || !strings.Contains(string(upBody), "security_audit.txt") {
		t.Fatalf("upload response missing expected filenames: %s", string(upBody))
	}

	// Verify both documents were stored in SQLite with 8-dim orm.Vector
	suite.Get("/api/v1/documents?namespace=engineering").Do().
		ExpectOK().
		ExpectJSONPath("$.count", float64(2))

	// 2. Semantic search via REST endpoint
	suite.Post("/api/v1/search").JSON(map[string]any{
		"namespace": "engineering",
		"query":     "etcd snapshots kubelet cluster upgrade",
		"top_k":     3,
	}).Do().ExpectCreated().
		ExpectBodyContains("kubernetes_runbook.md")

	// 3. Connect real Streamable HTTP MCP client to /mcp
	mcpClient, err := mcp.Connect(t.Context(), mcp.ServerConfig{
		Name: "sequoiarag",
		URL:  suite.BaseURL() + "/mcp",
	})
	if err != nil {
		t.Fatalf("mcp.Connect: %v", err)
	}
	defer mcpClient.Close()

	tools, err := mcpClient.ListTools(t.Context(), false)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	toolNames := map[string]bool{}
	for _, tl := range tools {
		toolNames[tl.Name] = true
	}
	if !toolNames["ingest_document"] || !toolNames["semantic_search"] {
		t.Fatalf("expected both ingest_document and semantic_search MCP tools, got %+v", tools)
	}

	// 4. Call `ingest_document` MCP tool over Streamable HTTP
	ingRes, err := mcpClient.CallTool(t.Context(), "ingest_document", map[string]any{
		"namespace": "engineering",
		"filename":  "postgres_tuning.md",
		"content":   "PostgreSQL vacuum tuning guide: configure autovacuum_naptime, shared_buffers, and pgvector HNSW indexes for low-latency vector search.",
	})
	if err != nil || ingRes.IsError || !strings.Contains(string(ingRes.JSON()), "postgres_tuning.md") {
		t.Fatalf("MCP ingest_document failed: res=%+v err=%v", ingRes, err)
	}

	// 5. Call `semantic_search` MCP tool over Streamable HTTP and verify it finds the newly ingested doc!
	searchRes, err := mcpClient.CallTool(t.Context(), "semantic_search", map[string]any{
		"namespace": "engineering",
		"query":     "PostgreSQL autovacuum pgvector HNSW tuning",
		"top_k":     3,
	})
	if err != nil || searchRes.IsError || !strings.Contains(string(searchRes.JSON()), "postgres_tuning.md") {
		t.Fatalf("MCP semantic_search failed: res=%+v err=%v", searchRes, err)
	}

	// Verify total documents in SQLite is now 3
	suite.Get("/api/v1/documents?namespace=engineering").Do().
		ExpectOK().
		ExpectJSONPath("$.count", float64(3))
	suite.Get("/ready").Do().ExpectOK().ExpectJSONPath("$.status", "ready")
}

func BenchmarkSequoiaRAGSemanticSearch(b *testing.B) {
	sr, err := NewSequoiaRAGApp(b.Context(), fmt.Sprintf("file:sr_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()))
	if err != nil {
		b.Fatalf("NewSequoiaRAGApp: %v", err)
	}
	defer sr.Close(b.Context())

	// Upload one doc via multipart
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("namespace", "bench")
	pw, _ := mw.CreateFormFile("file", "architecture.md")
	_, _ = pw.Write([]byte("Forest framework provides pure-Go RAG vector search and Streamable HTTP MCP tools."))
	_ = mw.Close()
	upW := httptest.NewRecorder()
	upR := httptest.NewRequest(http.MethodPost, "/api/v1/documents/upload", &buf)
	upR.Header.Set("Content-Type", mw.FormDataContentType())
	sr.App.ServeHTTP(upW, upR)
	if upW.Code != http.StatusCreated {
		b.Fatalf("upload failed %d: %s", upW.Code, upW.Body.String())
	}

	searchBody := `{"namespace":"bench","query":"pure-Go RAG vector search MCP","top_k":3}`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/search", strings.NewReader(searchBody))
		r.Header.Set("Content-Type", "application/json")
		sr.App.ServeHTTP(w, r)
		if w.Code != http.StatusCreated {
			b.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
	}
}
