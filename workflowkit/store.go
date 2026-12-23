package workflowkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/workflow"
)

var (
	// ErrNotFound is returned for unknown workflows, runs and remotes.
	ErrNotFound = errors.New("workflowkit: not found")
	// ErrConflict is returned when an update is based on a stale version.
	ErrConflict = errors.New("workflowkit: conflict")
	// ErrValidation is returned for invalid requests and definitions.
	ErrValidation = errors.New("workflowkit: invalid")
)

// WorkflowFilter narrows ListWorkflows. Empty fields match everything.
type WorkflowFilter struct {
	TenantID string
}

// RunFilter narrows ListRuns. Runs are returned newest first.
type RunFilter struct {
	TenantID   string
	WorkflowID string
	Status     string
	Limit      int       // default 50, max 500
	Before     time.Time // only runs started before this time (pagination)
}

// Store persists workflows, runs, remote endpoints and the engine state of
// runs. Implementations return copies and must be safe for concurrent use.
// Get methods return errors wrapping ErrNotFound.
type Store interface {
	PutWorkflow(ctx context.Context, d *Definition) error
	GetWorkflow(ctx context.Context, id string) (*Definition, error)
	ListWorkflows(ctx context.Context, f WorkflowFilter) ([]*Definition, error)
	DeleteWorkflow(ctx context.Context, id string) error

	PutRun(ctx context.Context, r *Run) error
	GetRun(ctx context.Context, id string) (*Run, error)
	ListRuns(ctx context.Context, f RunFilter) ([]*Run, error)
	DeleteRun(ctx context.Context, id string) error

	PutRemote(ctx context.Context, r *RemoteEndpoint) error
	ListRemotes(ctx context.Context) ([]*RemoteEndpoint, error)
	DeleteRemote(ctx context.Context, id string) error

	// Engine state of runs, for durable resume. LoadState returns an error
	// wrapping ErrNotFound for unknown ids.
	SaveState(ctx context.Context, id string, data []byte) error
	LoadState(ctx context.Context, id string) ([]byte, error)
	DeleteState(ctx context.Context, id string) error
}

// MemoryStore keeps everything in memory. FileStore builds on it.
type MemoryStore struct {
	mu        sync.RWMutex
	workflows map[string][]byte
	runs      map[string][]byte
	runMeta   map[string]runMeta // for listing without decoding
	remotes   map[string][]byte
	states    map[string][]byte
	persist   func(kind, id string, data []byte) error // nil data = delete
}

type runMeta struct {
	tenant, workflow, status string
	started                  time.Time
}

// NewMemoryStore returns an empty in-memory store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		workflows: map[string][]byte{}, runs: map[string][]byte{}, runMeta: map[string]runMeta{},
		remotes: map[string][]byte{}, states: map[string][]byte{},
	}
}

func (m *MemoryStore) write(kind string, coll map[string][]byte, id string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if m.persist != nil {
		if err := m.persist(kind, id, data); err != nil {
			return err
		}
	}
	coll[id] = data
	return nil
}

func (m *MemoryStore) remove(kind string, coll map[string][]byte, id string) error {
	if _, ok := coll[id]; !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if m.persist != nil {
		if err := m.persist(kind, id, nil); err != nil {
			return err
		}
	}
	delete(coll, id)
	return nil
}

func decodeCopy[T any](data []byte) (*T, error) {
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

// PutWorkflow implements Store.
func (m *MemoryStore) PutWorkflow(_ context.Context, d *Definition) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.write("workflows", m.workflows, d.ID, d)
}

// GetWorkflow implements Store.
func (m *MemoryStore) GetWorkflow(_ context.Context, id string) (*Definition, error) {
	m.mu.RLock()
	data, ok := m.workflows[id]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: workflow %s", ErrNotFound, id)
	}
	return decodeCopy[Definition](data)
}

// ListWorkflows implements Store, newest update first.
func (m *MemoryStore) ListWorkflows(_ context.Context, f WorkflowFilter) ([]*Definition, error) {
	m.mu.RLock()
	all := make([][]byte, 0, len(m.workflows))
	for _, d := range m.workflows {
		all = append(all, d)
	}
	m.mu.RUnlock()
	out := make([]*Definition, 0, len(all))
	for _, data := range all {
		d, err := decodeCopy[Definition](data)
		if err != nil {
			continue
		}
		if f.TenantID != "" && d.TenantID != f.TenantID {
			continue
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// DeleteWorkflow implements Store.
func (m *MemoryStore) DeleteWorkflow(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.remove("workflows", m.workflows, id)
}

// PutRun implements Store.
func (m *MemoryStore) PutRun(_ context.Context, r *Run) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.write("runs", m.runs, r.ID, r); err != nil {
		return err
	}
	m.runMeta[r.ID] = runMeta{tenant: r.TenantID, workflow: r.WorkflowID, status: r.Status, started: r.StartedAt}
	return nil
}

// GetRun implements Store.
func (m *MemoryStore) GetRun(_ context.Context, id string) (*Run, error) {
	m.mu.RLock()
	data, ok := m.runs[id]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: run %s", ErrNotFound, id)
	}
	return decodeCopy[Run](data)
}

// ListRuns implements Store.
func (m *MemoryStore) ListRuns(_ context.Context, f RunFilter) ([]*Run, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	type entry struct {
		id      string
		started time.Time
	}
	m.mu.RLock()
	var match []entry
	for id, meta := range m.runMeta {
		if f.TenantID != "" && meta.tenant != f.TenantID {
			continue
		}
		if f.WorkflowID != "" && meta.workflow != f.WorkflowID {
			continue
		}
		if f.Status != "" && meta.status != f.Status {
			continue
		}
		if !f.Before.IsZero() && !meta.started.Before(f.Before) {
			continue
		}
		match = append(match, entry{id, meta.started})
	}
	sort.Slice(match, func(i, j int) bool {
		if !match[i].started.Equal(match[j].started) {
			return match[i].started.After(match[j].started)
		}
		return match[i].id > match[j].id
	})
	if len(match) > limit {
		match = match[:limit]
	}
	datas := make([][]byte, len(match))
	for i, e := range match {
		datas[i] = m.runs[e.id]
	}
	m.mu.RUnlock()
	out := make([]*Run, 0, len(datas))
	for _, d := range datas {
		if r, err := decodeCopy[Run](d); err == nil {
			out = append(out, r)
		}
	}
	return out, nil
}

// DeleteRun implements Store.
func (m *MemoryStore) DeleteRun(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.runMeta, id)
	return m.remove("runs", m.runs, id)
}

// PutRemote implements Store.
func (m *MemoryStore) PutRemote(_ context.Context, r *RemoteEndpoint) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.write("remotes", m.remotes, r.ID, r)
}

// ListRemotes implements Store.
func (m *MemoryStore) ListRemotes(_ context.Context) ([]*RemoteEndpoint, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*RemoteEndpoint, 0, len(m.remotes))
	for _, d := range m.remotes {
		if r, err := decodeCopy[RemoteEndpoint](d); err == nil {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// DeleteRemote implements Store.
func (m *MemoryStore) DeleteRemote(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.remove("remotes", m.remotes, id)
}

// SaveState implements Store.
func (m *MemoryStore) SaveState(_ context.Context, id string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := append([]byte(nil), data...)
	if m.persist != nil {
		if err := m.persist("engine", id, cp); err != nil {
			return err
		}
	}
	m.states[id] = cp
	return nil
}

// LoadState implements Store.
func (m *MemoryStore) LoadState(_ context.Context, id string) ([]byte, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	d, ok := m.states[id]
	if !ok {
		return nil, fmt.Errorf("%w: state %s", ErrNotFound, id)
	}
	return append([]byte(nil), d...), nil
}

// DeleteState implements Store.
func (m *MemoryStore) DeleteState(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.states[id]; !ok {
		return nil
	}
	if m.persist != nil {
		if err := m.persist("engine", id, nil); err != nil {
			return err
		}
	}
	delete(m.states, id)
	return nil
}

// FileStore is a MemoryStore that writes every change to JSON files under a
// directory (workflows/, runs/, remotes/, engine/), atomically (temp file,
// fsync, rename). Files are loaded at open; macOS AppleDouble "._*" files and
// temp files are ignored. Use one FileStore per directory and process.
type FileStore struct {
	*MemoryStore
	dir string
}

var fileKinds = []string{"workflows", "runs", "remotes", "engine"}

// NewFileStore opens (creating if needed) a file store in dir.
func NewFileStore(dir string) (*FileStore, error) {
	fs := &FileStore{MemoryStore: NewMemoryStore(), dir: dir}
	for _, k := range fileKinds {
		if err := os.MkdirAll(filepath.Join(dir, k), 0o755); err != nil {
			return nil, err
		}
	}
	if err := fs.load(); err != nil {
		return nil, err
	}
	fs.persist = fs.writeFile
	return fs, nil
}

// Dir returns the store's directory.
func (f *FileStore) Dir() string { return f.dir }

func (f *FileStore) load() error {
	for _, kind := range fileKinds {
		dir := filepath.Join(f.dir, kind)
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || strings.HasPrefix(name, "._") || strings.HasPrefix(name, ".tmp-") || !strings.HasSuffix(name, ".json") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return err
			}
			id := strings.TrimSuffix(name, ".json")
			switch kind {
			case "workflows":
				f.workflows[id] = data
			case "runs":
				var r Run
				if json.Unmarshal(data, &r) != nil {
					continue
				}
				f.runs[id] = data
				f.runMeta[id] = runMeta{tenant: r.TenantID, workflow: r.WorkflowID, status: r.Status, started: r.StartedAt}
			case "remotes":
				f.remotes[id] = data
			case "engine":
				f.states[id] = data
			}
		}
	}
	return nil
}

func safeFileID(id string) bool {
	return id != "" && len(id) <= 200 && !strings.ContainsAny(id, `/\`) && !strings.HasPrefix(id, ".") && !strings.Contains(id, "..")
}

func (f *FileStore) writeFile(kind, id string, data []byte) error {
	if !safeFileID(id) {
		return fmt.Errorf("%w: unsafe id %q", ErrValidation, id)
	}
	path := filepath.Join(f.dir, kind, id+".json")
	if data == nil {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return writeFileAtomic(path, data)
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// stateStore adapts a Store to workflow.StateStore.
type stateStore struct{ s Store }

func (a stateStore) Save(ctx context.Context, id string, data []byte) error {
	return a.s.SaveState(ctx, id, data)
}

func (a stateStore) Load(ctx context.Context, id string) ([]byte, error) {
	d, err := a.s.LoadState(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("%w: %s", workflow.ErrStateNotFound, id)
	}
	return d, err
}

func (a stateStore) Delete(ctx context.Context, id string) error { return a.s.DeleteState(ctx, id) }
