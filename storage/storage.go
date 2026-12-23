// Package storage provides a unified, pluggable file storage abstraction
// (Laravel Storage / Flysystem equivalent) with Local, Memory, and pure-Go S3/R2/MinIO drivers.
package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest"
)

// ErrNotFound is returned when a requested object does not exist on a Disk.
var ErrNotFound = errors.New("storage: object not found")

// FileInfo describes metadata for a stored object.
type FileInfo struct {
	Path        string    `json:"path"`
	Size        int64     `json:"size"`
	ContentType string    `json:"content_type,omitempty"`
	ModTime     time.Time `json:"mod_time"`
	ETag        string    `json:"etag,omitempty"`
}

// Disk is the unified backend contract implemented by LocalDisk, MemoryDisk, and S3Disk.
type Disk interface {
	Put(ctx context.Context, key string, r io.Reader, contentType ...string) error
	PutBytes(ctx context.Context, key string, data []byte, contentType ...string) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	GetBytes(ctx context.Context, key string) ([]byte, error)
	Delete(ctx context.Context, key string) error
	Exists(ctx context.Context, key string) (bool, error)
	Stat(ctx context.Context, key string) (*FileInfo, error)
	List(ctx context.Context, prefix string) ([]FileInfo, error)
	SignedURL(ctx context.Context, key string, ttl time.Duration) (string, error)
}

func cleanKey(key string) (string, error) {
	key = strings.ReplaceAll(strings.TrimSpace(key), "\\", "/")
	key = strings.TrimLeft(key, "/")
	cleaned := path.Clean("/" + key)
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." || strings.Contains(cleaned, "..") {
		return "", fmt.Errorf("storage: invalid object key %q", key)
	}
	return cleaned, nil
}

/* ───────────────────────── MemoryDisk ───────────────────────── */

type memObject struct {
	data        []byte
	contentType string
	modTime     time.Time
}

// MemoryDisk is a concurrency-safe in-memory Disk ideal for unit/E2E tests and ephemeral storage.
type MemoryDisk struct {
	mu      sync.RWMutex
	objects map[string]memObject
	baseURL string
	secret  string
}

// NewMemoryDisk constructs an in-memory Disk (optional baseURL + secret enable SignedURL).
func NewMemoryDisk(baseURLAndSecret ...string) *MemoryDisk {
	d := &MemoryDisk{objects: make(map[string]memObject)}
	if len(baseURLAndSecret) > 0 {
		d.baseURL = strings.TrimRight(baseURLAndSecret[0], "/")
	}
	if len(baseURLAndSecret) > 1 {
		d.secret = baseURLAndSecret[1]
	}
	return d
}

func (m *MemoryDisk) Put(_ context.Context, key string, r io.Reader, contentType ...string) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return m.PutBytes(context.Background(), key, data, contentType...)
}

func (m *MemoryDisk) PutBytes(_ context.Context, key string, data []byte, contentType ...string) error {
	clean, err := cleanKey(key)
	if err != nil {
		return err
	}
	ct := ""
	if len(contentType) > 0 {
		ct = contentType[0]
	}
	if ct == "" {
		ct = http.DetectContentType(data)
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	m.mu.Lock()
	m.objects[clean] = memObject{data: cp, contentType: ct, modTime: time.Now().UTC()}
	m.mu.Unlock()
	return nil
}

func (m *MemoryDisk) Get(_ context.Context, key string) (io.ReadCloser, error) {
	b, err := m.GetBytes(context.Background(), key)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m *MemoryDisk) GetBytes(_ context.Context, key string) ([]byte, error) {
	clean, err := cleanKey(key)
	if err != nil {
		return nil, err
	}
	m.mu.RLock()
	obj, ok := m.objects[clean]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	cp := make([]byte, len(obj.data))
	copy(cp, obj.data)
	return cp, nil
}

func (m *MemoryDisk) Delete(_ context.Context, key string) error {
	clean, err := cleanKey(key)
	if err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.objects, clean)
	m.mu.Unlock()
	return nil
}

func (m *MemoryDisk) Exists(_ context.Context, key string) (bool, error) {
	clean, err := cleanKey(key)
	if err != nil {
		return false, err
	}
	m.mu.RLock()
	_, ok := m.objects[clean]
	m.mu.RUnlock()
	return ok, nil
}

func (m *MemoryDisk) Stat(_ context.Context, key string) (*FileInfo, error) {
	clean, err := cleanKey(key)
	if err != nil {
		return nil, err
	}
	m.mu.RLock()
	obj, ok := m.objects[clean]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	return &FileInfo{
		Path:        clean,
		Size:        int64(len(obj.data)),
		ContentType: obj.contentType,
		ModTime:     obj.modTime,
	}, nil
}

func (m *MemoryDisk) List(_ context.Context, prefix string) ([]FileInfo, error) {
	pfx := strings.TrimLeft(strings.ReplaceAll(prefix, "\\", "/"), "/")
	m.mu.RLock()
	var out []FileInfo
	for k, obj := range m.objects {
		if pfx == "" || strings.HasPrefix(k, pfx) {
			out = append(out, FileInfo{
				Path:        k,
				Size:        int64(len(obj.data)),
				ContentType: obj.contentType,
				ModTime:     obj.modTime,
			})
		}
	}
	m.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func (m *MemoryDisk) SignedURL(_ context.Context, key string, ttl time.Duration) (string, error) {
	clean, err := cleanKey(key)
	if err != nil {
		return "", err
	}
	base := m.baseURL
	if base == "" {
		base = "/storage"
	}
	secret := m.secret
	if secret == "" {
		return "", errors.New("storage: MemoryDisk SignedURL requires a signing secret")
	}
	return forest.TemporarySignedURL(base+"/"+clean, secret, ttl)
}

/* ───────────────────────── LocalDisk ───────────────────────── */

// LocalDisk stores files safely under a root directory (blocking path traversal).
type LocalDisk struct {
	root    string
	baseURL string
	secret  string
}

// NewLocalDisk creates a local filesystem Disk rooted at dir.
func NewLocalDisk(dir string, baseURLAndSecret ...string) (*LocalDisk, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, err
	}
	d := &LocalDisk{root: abs}
	if len(baseURLAndSecret) > 0 {
		d.baseURL = strings.TrimRight(baseURLAndSecret[0], "/")
	}
	if len(baseURLAndSecret) > 1 {
		d.secret = baseURLAndSecret[1]
	}
	return d, nil
}

func (l *LocalDisk) resolvePath(key string) (string, string, error) {
	clean, err := cleanKey(key)
	if err != nil {
		return "", "", err
	}
	full := filepath.Join(l.root, filepath.FromSlash(clean))
	rel, err := filepath.Rel(l.root, full)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", "", fmt.Errorf("storage: path escapes root: %q", key)
	}
	return clean, full, nil
}

func (l *LocalDisk) Put(_ context.Context, key string, r io.Reader, _ ...string) error {
	_, full, err := l.resolvePath(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	f, err := os.Create(full)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, r)
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func (l *LocalDisk) PutBytes(ctx context.Context, key string, data []byte, contentType ...string) error {
	return l.Put(ctx, key, bytes.NewReader(data), contentType...)
}

func (l *LocalDisk) Get(_ context.Context, key string) (io.ReadCloser, error) {
	_, full, err := l.resolvePath(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(full)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return f, nil
}

func (l *LocalDisk) GetBytes(_ context.Context, key string) ([]byte, error) {
	_, full, err := l.resolvePath(key)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(full)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return b, nil
}

func (l *LocalDisk) Delete(_ context.Context, key string) error {
	_, full, err := l.resolvePath(key)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (l *LocalDisk) Exists(_ context.Context, key string) (bool, error) {
	_, full, err := l.resolvePath(key)
	if err != nil {
		return false, err
	}
	st, err := os.Stat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return !st.IsDir(), nil
}

func (l *LocalDisk) Stat(_ context.Context, key string) (*FileInfo, error) {
	clean, full, err := l.resolvePath(key)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &FileInfo{Path: clean, Size: st.Size(), ModTime: st.ModTime().UTC()}, nil
}

func (l *LocalDisk) List(_ context.Context, prefix string) ([]FileInfo, error) {
	pfx := strings.TrimLeft(strings.ReplaceAll(prefix, "\\", "/"), "/")
	var out []FileInfo
	err := filepath.WalkDir(l.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(l.root, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if pfx != "" && !strings.HasPrefix(relSlash, pfx) {
			return nil
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, FileInfo{Path: relSlash, Size: st.Size(), ModTime: st.ModTime().UTC()})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, err
}

func (l *LocalDisk) SignedURL(_ context.Context, key string, ttl time.Duration) (string, error) {
	clean, err := cleanKey(key)
	if err != nil {
		return "", err
	}
	if l.secret == "" {
		return "", errors.New("storage: LocalDisk SignedURL requires a signing secret")
	}
	base := l.baseURL
	if base == "" {
		base = "/storage"
	}
	return forest.TemporarySignedURL(base+"/"+clean, l.secret, ttl)
}

/* ───────────────────────── Multi-Disk Manager & DI Module ───────────────────────── */

// Manager manages one or more named storage Disks (e.g. "local", "s3", "r2").
type Manager struct {
	mu          sync.RWMutex
	defaultDisk string
	disks       map[string]Disk
}

// NewManager creates a storage Manager with defaultDisk registered as "default".
func NewManager(defaultDisk Disk) *Manager {
	if defaultDisk == nil {
		defaultDisk = NewMemoryDisk()
	}
	return &Manager{
		defaultDisk: "default",
		disks:       map[string]Disk{"default": defaultDisk},
	}
}

// Register adds a named Disk to the Manager.
func (m *Manager) Register(name string, d Disk) *Manager {
	m.mu.Lock()
	m.disks[name] = d
	m.mu.Unlock()
	return m
}

// Default sets the default disk name.
func (m *Manager) Default(name string) *Manager {
	m.mu.Lock()
	m.defaultDisk = name
	m.mu.Unlock()
	return m
}

// Disk returns the named Disk (or the default disk when name is omitted).
func (m *Manager) Disk(name ...string) Disk {
	m.mu.RLock()
	defer m.mu.RUnlock()
	target := m.defaultDisk
	if len(name) > 0 && name[0] != "" {
		target = name[0]
	}
	return m.disks[target]
}

// Module creates a global Forest StorageModule providing *Manager and Disk into DI.
func Module(mgr *Manager) *forest.Module {
	if mgr == nil {
		mgr = NewManager(NewMemoryDisk())
	}
	return forest.NewModule("storage").
		Global().
		Providers(
			forest.Value(mgr),
			forest.Value[Disk](mgr.Disk()),
		)
}
