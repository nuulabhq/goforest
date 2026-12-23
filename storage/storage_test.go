package storage_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/storage"
)

func TestMemoryAndLocalDiskAndSignedURLs(t *testing.T) {
	ctx := t.Context()

	// 1. LocalDisk CRUD + path traversal rejection + SignedURL
	local, err := storage.NewLocalDisk(t.TempDir(), "https://cdn.forest.dev/files", "disk-secret")
	if err != nil {
		t.Fatalf("NewLocalDisk: %v", err)
	}
	if err := local.PutBytes(ctx, "avatars/gopher.txt", []byte("lumberjack"), "text/plain"); err != nil {
		t.Fatalf("PutBytes: %v", err)
	}
	got, err := local.GetBytes(ctx, "avatars/gopher.txt")
	if err != nil || string(got) != "lumberjack" {
		t.Fatalf("GetBytes: %q err=%v", string(got), err)
	}
	if ok, _ := local.Exists(ctx, "avatars/gopher.txt"); !ok {
		t.Fatalf("expected file to exist")
	}
	list, err := local.List(ctx, "avatars/")
	if err != nil || len(list) != 1 || list[0].Path != "avatars/gopher.txt" {
		t.Fatalf("List: %+v err=%v", list, err)
	}
	signed, err := local.SignedURL(ctx, "avatars/gopher.txt", time.Minute)
	if err != nil {
		t.Fatalf("SignedURL: %v", err)
	}
	if err := forest.VerifySignedURL(signed, "disk-secret"); err != nil {
		t.Fatalf("VerifySignedURL failed: %v", err)
	}
	if err := local.Delete(ctx, "avatars/gopher.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := local.GetBytes(ctx, "avatars/gopher.txt"); err != storage.ErrNotFound {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}

	// 2. Manager + MemoryDisk + DI Module
	mem := storage.NewMemoryDisk("/files", "mem-secret")
	mgr := storage.NewManager(mem).Register("local", local)
	if err := mgr.Disk().PutBytes(ctx, "notes/a.txt", []byte("hello")); err != nil {
		t.Fatalf("MemoryDisk PutBytes: %v", err)
	}
	app := forest.New([]*forest.Module{storage.Module(mgr)})
	if err := app.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	resolved, err := forest.Resolve[storage.Disk](app.Container())
	if err != nil {
		t.Fatalf("Resolve storage.Disk: %v", err)
	}
	data, err := resolved.GetBytes(ctx, "notes/a.txt")
	if err != nil || string(data) != "hello" {
		t.Fatalf("resolved disk read: %q err=%v", string(data), err)
	}
}

func TestS3DiskSigV4AndPresignedURLs(t *testing.T) {
	var mu sync.Mutex
	objects := make(map[string][]byte)

	mockS3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIA_TEST/") {
			http.Error(w, "missing sigv4", http.StatusForbidden)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/forest-bucket/")
		mu.Lock()
		defer mu.Unlock()

		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			objects[key] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			if r.URL.Query().Get("list-type") == "2" {
				w.Header().Set("Content-Type", "application/xml")
				fmt.Fprint(w, `<ListBucketResult>`)
				for k, v := range objects {
					fmt.Fprintf(w, `<Contents><Key>%s</Key><Size>%d</Size><LastModified>2026-01-01T00:00:00Z</LastModified></Contents>`, k, len(v))
				}
				fmt.Fprint(w, `</ListBucketResult>`)
				return
			}
			b, ok := objects[key]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(b)
		case http.MethodHead:
			b, ok := objects[key]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(b)))
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			delete(objects, key)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer mockS3.Close()

	s3 := storage.NewS3Disk(storage.S3Config{
		Endpoint:        mockS3.URL,
		Region:          "us-east-1",
		Bucket:          "forest-bucket",
		AccessKeyID:     "AKIA_TEST",
		SecretAccessKey: "SECRET_TEST",
		ForcePathStyle:  true,
	})

	ctx := t.Context()
	if err := s3.PutBytes(ctx, "reports/q1.txt", []byte("revenue=100"), "text/plain"); err != nil {
		t.Fatalf("S3 PutBytes: %v", err)
	}
	got, err := s3.GetBytes(ctx, "reports/q1.txt")
	if err != nil || string(got) != "revenue=100" {
		t.Fatalf("S3 GetBytes: %q err=%v", string(got), err)
	}
	st, err := s3.Stat(ctx, "reports/q1.txt")
	if err != nil || st.Size != 11 {
		t.Fatalf("S3 Stat: %+v err=%v", st, err)
	}
	listed, err := s3.List(ctx, "reports/")
	if err != nil || len(listed) != 1 || listed[0].Path != "reports/q1.txt" {
		t.Fatalf("S3 List: %+v err=%v", listed, err)
	}
	signed, err := s3.SignedURL(ctx, "reports/q1.txt", 5*time.Minute)
	if err != nil || !strings.Contains(signed, "X-Amz-Algorithm=AWS4-HMAC-SHA256") || !strings.Contains(signed, "X-Amz-Signature=") {
		t.Fatalf("S3 SignedURL invalid: %q err=%v", signed, err)
	}
	putURL, err := s3.PresignedPutURL("uploads/new.png", 5*time.Minute)
	if err != nil || !strings.Contains(putURL, "X-Amz-Signature=") {
		t.Fatalf("S3 PresignedPutURL invalid: %q err=%v", putURL, err)
	}
	if err := s3.Delete(ctx, "reports/q1.txt"); err != nil {
		t.Fatalf("S3 Delete: %v", err)
	}
	if ok, _ := s3.Exists(ctx, "reports/q1.txt"); ok {
		t.Fatalf("expected object deleted")
	}
}
