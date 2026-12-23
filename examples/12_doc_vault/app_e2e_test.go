package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/e2e"
	"github.com/nuulabhq/goforest/storage"
)

func TestRedwoodVaultE2E(t *testing.T) {
	// 1. Mock S3 server verifying AWS SigV4 signed PUT/GET requests
	var (
		s3Mu        sync.RWMutex
		s3Objects   = make(map[string][]byte)
		s3PutCount  atomic.Int32
		sigV4SawPut atomic.Bool
	)
	mockS3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHdr := r.Header.Get("Authorization")
		if !strings.HasPrefix(authHdr, "AWS4-HMAC-SHA256 ") ||
			r.Header.Get("X-Amz-Date") == "" ||
			r.Header.Get("X-Amz-Content-Sha256") == "" {
			http.Error(w, "missing AWS SigV4 headers", http.StatusForbidden)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/")
		switch r.Method {
		case http.MethodPut:
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			s3Mu.Lock()
			s3Objects[key] = body
			s3Mu.Unlock()
			s3PutCount.Add(1)
			sigV4SawPut.Store(true)
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			s3Mu.RLock()
			data, ok := s3Objects[key]
			s3Mu.RUnlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer mockS3.Close()

	localDir := t.TempDir()
	vault, err := NewRedwoodVaultApp(t.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:redwoodvault_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		LocalDir:  localDir,
		S3Config: &storage.S3Config{
			Endpoint:        mockS3.URL,
			Region:          "us-west-2",
			Bucket:          "redwood-archive",
			AccessKeyID:     "AKIAFORESTTEST",
			SecretAccessKey: "super-secret-s3-key-redwood",
			ForcePathStyle:  true,
		},
	})
	if err != nil {
		t.Fatalf("NewRedwoodVaultApp: %v", err)
	}
	defer vault.Close(t.Context())

	suite := e2e.Start(t, vault.App)

	uploadMultipart := func(endpoint, owner, filename, contentType, content string) (int, []byte) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		hdr := make(textproto.MIMEHeader)
		hdr.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, filename))
		hdr.Set("Content-Type", contentType)
		pw, err := mw.CreatePart(hdr)
		if err != nil {
			t.Fatalf("CreatePart: %v", err)
		}
		_, _ = pw.Write([]byte(content))
		_ = mw.Close()

		req, err := http.NewRequest(http.MethodPost, suite.BaseURL()+endpoint, &buf)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("X-Vault-Owner", owner)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("upload Do: %v", err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}

	// 2. Upload confidential document to LocalDisk via streaming multipart
	secretPlaintext := "TOP-SECRET-BOARD-MINUTES: Q4 merger target is Sequoia Systems."
	status, rawResp := uploadMultipart("/api/files?disk=local", "cfo@redwood.io", "q4-minutes.txt", "text/plain", secretPlaintext)
	if status != http.StatusCreated {
		t.Fatalf("expected 201 upload, got %d: %s", status, string(rawResp))
	}
	// SerializeInterceptor MUST strip encrypted_dek!
	if strings.Contains(string(rawResp), "encrypted_dek") {
		t.Fatalf("encrypted_dek leaked in upload response: %s", string(rawResp))
	}

	var uploaded VaultFile
	if err := json.Unmarshal(rawResp, &uploaded); err != nil {
		t.Fatalf("unmarshal uploaded file: %v", err)
	}

	// 3. Verify raw bytes on disk are AES-256-GCM ciphertext (NOT plaintext!)
	onDiskPath := filepath.Join(localDir, filepath.FromSlash(uploaded.StorageKey))
	cipherBytes, err := os.ReadFile(onDiskPath)
	if err != nil {
		t.Fatalf("read encrypted file on local disk: %v", err)
	}
	if len(cipherBytes) <= len(secretPlaintext) {
		t.Fatalf("expected ciphertext longer than plaintext (nonce+tag), got %d <= %d", len(cipherBytes), len(secretPlaintext))
	}
	if bytes.Contains(cipherBytes, []byte("TOP-SECRET-BOARD-MINUTES")) || bytes.Contains(cipherBytes, []byte("Sequoia")) {
		t.Fatalf("plaintext leaked on disk! ciphertext=%q", string(cipherBytes))
	}

	// 4. Create expiring share link & download decrypted plaintext
	shareResp := suite.Post(fmt.Sprintf("/api/files/%d/share", uploaded.ID)).JSON(map[string]any{
		"ttl_seconds": 300,
	}).Do().ExpectCreated()
	var shareOut struct {
		ShareURL string `json:"share_url"`
	}
	shareResp.DecodeJSON(&shareOut)
	if shareOut.ShareURL == "" {
		t.Fatalf("expected non-empty share_url")
	}

	dlResp := suite.Get(shareOut.ShareURL).Do().
		ExpectOK().
		ExpectHeaderContains("Content-Disposition", `filename="q4-minutes.txt"`)
	if string(dlResp.Body) != secretPlaintext {
		t.Fatalf("decrypted download mismatch: got %q, want %q", string(dlResp.Body), secretPlaintext)
	}

	// Verify download counter incremented & encrypted_dek still hidden on GET metadata
	metaResp := suite.Get(fmt.Sprintf("/api/files/%d", uploaded.ID)).Do().
		ExpectOK().
		ExpectJSONPath("$.downloads", 1)
	if strings.Contains(string(metaResp.Body), "encrypted_dek") {
		t.Fatalf("encrypted_dek leaked in GET metadata response: %s", string(metaResp.Body))
	}

	// 5. Verify tampered share link returns 403 Forbidden
	suite.Get(shareOut.ShareURL + "deadbeef").Do().ExpectStatus(http.StatusForbidden)

	// 6. Verify S3Disk SigV4 upload against mock S3 server + encrypted storage + decrypted download
	s3Plaintext := "S3-ARCHIVED-CONTRACT: Signed NDA with Pine Ventures."
	s3Status, s3Raw := uploadMultipart("/api/files?disk=s3", "legal@redwood.io", "pine-nda.txt", "text/plain", s3Plaintext)
	if s3Status != http.StatusCreated {
		t.Fatalf("expected 201 S3 upload, got %d: %s", s3Status, string(s3Raw))
	}
	if !sigV4SawPut.Load() || s3PutCount.Load() != 1 {
		t.Fatalf("expected mock S3 server to receive 1 SigV4 PUT, got count=%d", s3PutCount.Load())
	}

	var s3File VaultFile
	_ = json.Unmarshal(s3Raw, &s3File)

	s3Mu.RLock()
	storedS3Bytes := s3Objects["redwood-archive/"+s3File.StorageKey]
	s3Mu.RUnlock()
	if len(storedS3Bytes) == 0 {
		t.Fatalf("expected encrypted object stored in mock S3 bucket under %q", "redwood-archive/"+s3File.StorageKey)
	}
	if bytes.Contains(storedS3Bytes, []byte("S3-ARCHIVED-CONTRACT")) {
		t.Fatalf("plaintext leaked to S3 object store!")
	}

	var s3Share struct {
		ShareURL string `json:"share_url"`
	}
	suite.Post(fmt.Sprintf("/api/files/%d/share", s3File.ID)).JSON(map[string]any{
		"ttl_seconds": 300,
	}).Do().ExpectCreated().DecodeJSON(&s3Share)

	s3DL := suite.Get(s3Share.ShareURL).Do().ExpectOK()
	if string(s3DL.Body) != s3Plaintext {
		t.Fatalf("S3 decrypted download mismatch: got %q, want %q", string(s3DL.Body), s3Plaintext)
	}
}

func BenchmarkRedwoodVaultEncryptDecryptDownload(b *testing.B) {
	vault, err := NewRedwoodVaultApp(b.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:redwoodvault_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		LocalDir:  b.TempDir(),
	})
	if err != nil {
		b.Fatalf("NewRedwoodVaultApp: %v", err)
	}
	b.Cleanup(func() { _ = vault.Close(b.Context()) })

	// Upload one encrypted fixture
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	pw, _ := mw.CreateFormFile("file", "bench.txt")
	_, _ = pw.Write([]byte("Encrypted benchmark document payload for RedwoodVault."))
	_ = mw.Close()

	upRec := httptest.NewRecorder()
	upReq := httptest.NewRequest(http.MethodPost, "/api/files?disk=local", &buf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	vault.App.ServeHTTP(upRec, upReq)
	var rec VaultFile
	_ = json.Unmarshal(upRec.Body.Bytes(), &rec)

	shareRec := httptest.NewRecorder()
	shareReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/files/%d/share", rec.ID), strings.NewReader(`{"ttl_seconds":3600}`))
	shareReq.Header.Set("Content-Type", "application/json")
	vault.App.ServeHTTP(shareRec, shareReq)
	var shareOut struct {
		ShareURL string `json:"share_url"`
	}
	_ = json.Unmarshal(shareRec.Body.Bytes(), &shareOut)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dlRec := httptest.NewRecorder()
		vault.App.ServeHTTP(dlRec, httptest.NewRequest(http.MethodGet, shareOut.ShareURL, nil))
		if dlRec.Code != http.StatusOK {
			b.Fatalf("unexpected download status %d: %s", dlRec.Code, dlRec.Body.String())
		}
	}
}
