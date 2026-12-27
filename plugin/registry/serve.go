package registry

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

const statsFile = "stats.json"

type publisherTests struct {
	Status string    `json:"status"`
	At     time.Time `json:"at"`
}

type releaseStats struct {
	// Missing on a static host that has never counted downloads.
	Downloads      *uint64         `json:"downloads,omitempty"`
	PublisherTests *publisherTests `json:"publisher_tests,omitempty"`
}

type stats struct {
	SchemaVersion int                     `json:"schema_version"`
	Releases      map[string]releaseStats `json:"releases"`
}

// Handler serves a registry over read-only HTTP. It writes aggregate counters
// locally. Publishers add releases through Publish, never over this transport.
type Handler struct {
	root       *os.Root
	mu         sync.Mutex
	incomplete bool
}

// NewHandler opens an existing local registry. Close it after HTTP shutdown.
func NewHandler(dir string) (*Handler, error) {
	if !localDir(dir) {
		return nil, errors.New("expected a local registry directory")
	}
	root, err := openDir(dir)
	if err != nil {
		return nil, err
	}
	h := &Handler{root: root}
	if _, err = h.index(); err == nil {
		_, err = h.stats()
	}
	if err != nil {
		root.Close()
		return nil, err
	}
	return h, nil
}

func (h *Handler) Close() error { return h.root.Close() }

func (h *Handler) index() (Index, error) {
	raw, err := readLocal(h.root, indexFile, maxIndex)
	if err != nil {
		return Index{}, err
	}
	return parseIndex(raw)
}

func (h *Handler) stats() (stats, error) {
	raw, err := readLocal(h.root, statsFile, maxIndex)
	if errors.Is(err, fs.ErrNotExist) {
		return stats{formatVersion, make(map[string]releaseStats)}, nil
	}
	if err != nil {
		return stats{}, err
	}
	var s stats
	if json.Unmarshal(raw, &s) != nil || s.SchemaVersion != formatVersion || s.Releases == nil {
		return stats{}, errors.New("invalid plugin registry stats")
	}
	for sha, release := range s.Releases {
		tests := release.PublisherTests
		if !validDigest.MatchString(sha) || tests != nil && (tests.Status != "passed" || tests.At.IsZero()) {
			return stats{}, errors.New("invalid release statistics")
		}
	}
	return s, nil
}

func (h *Handler) visibleStats(idx Index) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.incomplete {
		return nil, errors.New("plugin registry download counts incomplete")
	}
	s, err := h.stats()
	if err != nil {
		return nil, err
	}
	visible := make(map[string]releaseStats, len(idx.Entries))
	for _, e := range idx.Entries {
		v := s.Releases[e.SHA256]
		if v.Downloads == nil {
			v.Downloads = new(uint64)
		}
		visible[e.SHA256] = v
	}
	return json.Marshal(stats{formatVersion, visible})
}

// RecordTests records a publisher's report of successful tests for an exact
// published digest. It does not verify identity or change the release tier.
func RecordTests(dir, sha string) error {
	h, err := NewHandler(dir)
	if err != nil {
		return err
	}
	defer h.Close()
	idx, err := h.index()
	if err != nil || h.blob(idx, sha) == nil {
		return errors.New("cannot record tests for an unknown or invalid release")
	}
	return h.update(sha, &publisherTests{"passed", time.Now().UTC()})
}

// Serialize increments and publisher reports, including reports from another
// process. Readers only ever see complete JSON documents.
func (h *Handler) update(sha string, tests *publisherTests) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	const lock = ".stats.lock"
	deadline := time.Now().Add(time.Second)
	for {
		f, err := h.root.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			f.Close()
			defer h.root.Remove(lock)
			break
		}
		if !errors.Is(err, fs.ErrExist) || time.Now().After(deadline) {
			return errors.New("cannot lock plugin registry statistics")
		}
		time.Sleep(5 * time.Millisecond)
	}
	s, err := h.stats()
	if err != nil {
		return err
	}
	current := s.Releases[sha]
	if tests != nil {
		current.PublisherTests = tests
	} else {
		if current.Downloads == nil {
			current.Downloads = new(uint64)
		}
		if *current.Downloads == ^uint64(0) {
			return errors.New("download counter overflow")
		}
		(*current.Downloads)++
	}
	s.Releases[sha] = current
	data, err := json.Marshal(s)
	if err != nil || len(data) > maxIndex {
		return errors.New("invalid or oversized registry statistics")
	}
	tmp := ".stats-" + rand.Text()
	if err := writeNew(h.root, tmp, data); err != nil {
		return err
	}
	defer h.root.Remove(tmp)
	return h.root.Rename(tmp, statsFile)
}

func (h *Handler) blob(idx Index, sha string) []byte {
	for _, e := range idx.Entries {
		if e.SHA256 != sha {
			continue
		}
		raw, err := readLocal(h.root, sha+".json", maxBlob)
		var r release
		if err != nil || digest(raw) != sha || json.Unmarshal(raw, &r) != nil {
			return nil
		}
		b, err := Pack(r.Files)
		if err != nil || !reflect.DeepEqual(b.Entry("community"), e) || b.Scan().Enforce(false) != nil {
			return nil
		}
		return raw
	}
	return nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	path := r.URL.Path
	sha := strings.TrimSuffix(strings.TrimPrefix(path, "/"), ".json")
	download := validDigest.MatchString(sha) && path == "/"+sha+".json"
	if r.URL.RequestURI() != path || (!download && path != "/"+indexFile && path != "/"+statsFile) {
		http.NotFound(w, r)
		return
	}
	idx, err := h.index()
	if err != nil {
		http.Error(w, "registry unavailable", http.StatusServiceUnavailable)
		return
	}
	var data []byte
	switch path {
	case "/" + indexFile:
		// parseIndex discards unknown metadata and normalizes publisher tiers.
		data, err = json.Marshal(idx)
	case "/" + statsFile:
		data, err = h.visibleStats(idx)
	default:
		data = h.blob(idx, sha)
		if data == nil {
			http.NotFound(w, r)
			return
		}
	}
	if err != nil {
		http.Error(w, "registry statistics unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		return
	}
	if n, err := w.Write(data); download && err == nil && n == len(data) {
		if err := h.update(sha, nil); err != nil {
			h.mu.Lock()
			h.incomplete = true
			h.mu.Unlock()
			slog.Error("could not persist plugin registry download count", "error", err)
		}
	}
}
