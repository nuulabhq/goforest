package memory

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FileStore is an InMemoryStore persisted to a single JSON file
// (<dir>/memories.json). Every write rewrites the file atomically (temp file +
// rename), so a crash never leaves a half-written file. It suits single-process
// deployments with up to tens of thousands of memories; use pgstore beyond that
// or when several processes share the memory.
type FileStore struct {
	*InMemoryStore
	path string
}

// FileStoreName is the file FileStore keeps inside its directory.
const FileStoreName = "memories.json"

const fileTempPrefix = ".memories-"

// NewFileStore opens (or creates) the store in dir. Stale temp files from an
// interrupted write are removed; AppleDouble "._*" files (exFAT, network
// shares) are ignored.
func NewFileStore(dir string) (*FileStore, error) {
	if dir == "" {
		return nil, Invalidf("file store directory is required")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("memory: file store: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("memory: file store: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "._") || e.IsDir() {
			continue
		}
		if strings.HasPrefix(name, fileTempPrefix) && strings.HasSuffix(name, ".tmp") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}

	fs := &FileStore{InMemoryStore: NewInMemoryStore(), path: filepath.Join(dir, FileStoreName)}
	data, err := os.ReadFile(fs.path)
	switch {
	case os.IsNotExist(err):
	case err != nil:
		return nil, fmt.Errorf("memory: file store: %w", err)
	default:
		var f fileData
		if err := json.Unmarshal(data, &f); err != nil {
			// Never treat a damaged file as empty: the next write would erase it.
			return nil, fmt.Errorf("memory: file store %s is corrupt: %w", fs.path, err)
		}
		for _, it := range f.Items {
			item := it.Item
			item.Embedding = it.Embedding
			fs.st.Items[item.ID] = item
		}
		for _, ev := range f.Events {
			fs.st.Events[ev.MemoryID] = append(fs.st.Events[ev.MemoryID], ev)
		}
	}
	fs.persist = fs.write
	return fs, nil
}

// Path returns the JSON file path.
func (f *FileStore) Path() string { return f.path }

type fileItem struct {
	Item
	Embedding []float32 `json:"embedding,omitempty"`
}

type fileData struct {
	Version int        `json:"version"`
	Items   []fileItem `json:"items"`
	Events  []Event    `json:"events"`
}

func (f *FileStore) write(s *state) error {
	out := fileData{Version: 1, Items: make([]fileItem, 0, len(s.Items)), Events: []Event{}}
	ids := make([]Item, 0, len(s.Items))
	for _, it := range s.Items {
		ids = append(ids, it)
	}
	SortByUpdated(ids)
	for _, it := range ids {
		out.Items = append(out.Items, fileItem{Item: it, Embedding: it.Embedding})
		out.Events = append(out.Events, s.Events[it.ID]...)
	}
	data, err := json.Marshal(out)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.path), fileTempPrefix+"*.tmp")
	if err != nil {
		return fmt.Errorf("memory: file store: %w", err)
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return fmt.Errorf("memory: file store: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(name)
		return fmt.Errorf("memory: file store: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return fmt.Errorf("memory: file store: %w", err)
	}
	if err := os.Rename(name, f.path); err != nil {
		os.Remove(name)
		return fmt.Errorf("memory: file store: %w", err)
	}
	return nil
}
