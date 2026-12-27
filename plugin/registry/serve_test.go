package registry

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func serveRequest(h http.Handler, method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer must-not-persist")
	h.ServeHTTP(w, req)
	return w
}

func openRegistry(t *testing.T, dir string) *Handler {
	t.Helper()
	h, err := NewHandler(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	return h
}

type failedWriter struct{ *httptest.ResponseRecorder }

func (failedWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestRegistryServesPublishedFilesOnly(t *testing.T) {
	dir := t.TempDir()
	b := fixture(t, "v1.0.0")
	if _, err := Publish(dir, b); err != nil {
		t.Fatal(err)
	}
	h := openRegistry(t, dir)
	orphan := strings.Repeat("f", 64)
	put(t, dir, orphan+".json", []byte("secret"))
	put(t, dir, ".env", []byte("secret"))
	blob := "/" + b.SHA256 + ".json"
	for _, path := range []string{"/", "/.env", "/index.json?query=true", "/%69ndex.json", "//index.json", "/a/../index.json", blob + "/", "/" + orphan + ".json"} {
		if w := serveRequest(h, "GET", path); w.Code != 404 {
			t.Errorf("%q returned %d", path, w.Code)
		}
	}
	if err := RecordTests(dir, orphan); err == nil {
		t.Fatal("recorded results for unpublished digest")
	}
	if w := serveRequest(h, "POST", blob); w.Code != 405 {
		t.Errorf("accepted POST: %d", w.Code)
	}
	if w := serveRequest(h, "HEAD", blob); w.Code != 200 || w.Body.Len() != 0 {
		t.Errorf("invalid HEAD response: %v", w)
	}
	h.ServeHTTP(failedWriter{httptest.NewRecorder()}, httptest.NewRequest("GET", blob, nil))
	if _, err := os.Stat(filepath.Join(dir, statsFile)); !os.IsNotExist(err) {
		t.Fatal("counted a failed or HEAD request")
	}
	put(t, dir, indexFile, []byte(`{"schema_version":1,"entries":[]}`))
	if w := serveRequest(h, "GET", blob); w.Code != 404 {
		t.Fatal("served an unlisted release")
	}
}

func TestRegistryCountsAndReportsAreDigestBound(t *testing.T) {
	dir := t.TempDir()
	first, second := fixture(t, "v1.0.0"), fixture(t, "v1.1.0")
	for _, b := range []Bundle{first, second} {
		if _, err := Publish(dir, b); err != nil {
			t.Fatal(err)
		}
	}
	h := openRegistry(t, dir)
	w := serveRequest(h, "GET", "/index.json")
	put(t, dir, indexFile, []byte(strings.ReplaceAll(w.Body.String(), "community", "official")))
	if w := serveRequest(h, "GET", "/index.json"); w.Code != 200 || strings.Contains(w.Body.String(), "official") {
		t.Fatal("served untrusted publisher tiers")
	}
	if err := RecordTests(dir, second.SHA256); err != nil {
		t.Fatal(err)
	}
	const count = 24
	var wg sync.WaitGroup
	for range count {
		wg.Go(func() {
			w := serveRequest(h, "GET", "/"+first.SHA256+".json")
			if w.Code != 200 || digest(w.Body.Bytes()) != first.SHA256 {
				t.Error("incorrect release content")
			}
		})
	}
	wg.Wait()
	// A new instance must recover the totals from disk.
	w = serveRequest(openRegistry(t, dir), "GET", "/stats.json")
	var got stats
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil {
		t.Fatal(w.Code, w.Body)
	}
	a, b := got.Releases[first.SHA256], got.Releases[second.SHA256]
	if a.Downloads == nil || *a.Downloads != count || a.PublisherTests != nil ||
		b.Downloads == nil || *b.Downloads != 0 || b.PublisherTests == nil ||
		b.PublisherTests.Status != "passed" || b.PublisherTests.At.IsZero() {
		t.Fatalf("wrong counters or test report: %s", w.Body)
	}
	raw, err := os.ReadFile(filepath.Join(dir, statsFile))
	if err != nil || strings.Contains(string(raw), "must-not-persist") || strings.Contains(string(raw), "192.0.2.") {
		t.Fatal("unexpected persisted statistics", err)
	}
}

func TestRegistryRefusesSymlinksAndCorruption(t *testing.T) {
	dir := t.TempDir()
	b := fixture(t, "v1.0.0")
	if _, err := Publish(dir, b); err != nil {
		t.Fatal(err)
	}
	h := openRegistry(t, dir)
	name := b.SHA256 + ".json"
	put(t, dir, name, []byte("unrelated"))
	if w := serveRequest(h, "GET", "/"+name); w.Code != 404 {
		t.Fatal("served corrupt release")
	}
	if err := os.Rename(filepath.Join(dir, name), filepath.Join(dir, "hidden")); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "hidden", encode(b.Files))
	if err := os.Symlink("hidden", filepath.Join(dir, name)); err != nil {
		t.Skip(err)
	}
	if w := serveRequest(h, "GET", "/"+name); w.Code != 404 {
		t.Fatal("served symlinked release")
	}
	if err := os.Symlink("hidden", filepath.Join(dir, statsFile)); err != nil {
		t.Fatal(err)
	}
	if w := serveRequest(h, "GET", "/stats.json"); w.Code != 503 {
		t.Fatal("served symlinked statistics")
	}
}

func TestRegistryReportsUnavailableMetrics(t *testing.T) {
	dir := t.TempDir()
	b := fixture(t, "v1.0.0")
	if _, err := Publish(dir, b); err != nil {
		t.Fatal(err)
	}
	h := openRegistry(t, dir)
	put(t, dir, statsFile, []byte("broken"))
	if w := serveRequest(h, "GET", "/"+b.SHA256+".json"); w.Code != 200 {
		t.Fatal("expected valid release to remain available")
	}
	if err := os.Remove(filepath.Join(dir, statsFile)); err != nil {
		t.Fatal(err)
	}
	if w := serveRequest(h, "GET", "/stats.json"); w.Code != 503 {
		t.Fatal("reported zero after losing a download count")
	}
}
