// Package nosql provides a unified, type-safe NoSQL / Document / Search /
// Time-Series abstraction (`nosql.Store`, `nosql.Collection[T]`, `nosql.Module`)
// with 100% pure-Go, zero-CGo adapters for:
//
//   - In-Memory Document Store (zero setup for tests & local dev)
//   - Redis JSON Document Store (via go-redis)
//   - AWS DynamoDB (pure-Go AWS SigV4 JSON API)
//   - Elasticsearch & OpenSearch (pure-Go REST _doc / _search)
//   - Google Cloud Firestore (pure-Go REST v1 API)
//   - Apache CouchDB / IBM Cloudant (pure-Go REST + Mango _find)
//   - MongoDB Atlas Data API / HTTP Bridge
//   - InfluxDB v2/v3 Time-Series (Line Protocol write + SQL/Flux query)
package nosql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/redis/go-redis/v9"

	"github.com/nuulabhq/goforest"
)

// ErrNotFound is returned when a document does not exist.
var ErrNotFound = errors.New("nosql: document not found")

// Document is a generic JSON-serializable map representation of a stored document.
type Document map[string]any

// Query specifies filter equality predicates, sorting, and pagination.
type Query struct {
	Filter   map[string]any
	SortBy   string
	SortDesc bool
	Limit    int
	Offset   int
}

// Store is the pluggable NoSQL document backend contract.
type Store interface {
	Put(ctx context.Context, collection, id string, doc Document) error
	Get(ctx context.Context, collection, id string) (Document, error)
	Delete(ctx context.Context, collection, id string) error
	Find(ctx context.Context, collection string, q Query) ([]Document, error)
	Count(ctx context.Context, collection string, filter map[string]any) (int64, error)
	Close() error
}

// Collection provides a strongly-typed generic wrapper over any nosql.Store.
type Collection[T any] struct {
	store Store
	name  string
}

// NewCollection creates a typed Collection[T] bound to store and collection name.
func NewCollection[T any](store Store, name string) *Collection[T] {
	return &Collection[T]{store: store, name: name}
}

// Put inserts or replaces a typed document under id.
func (c *Collection[T]) Put(ctx context.Context, id string, item T) error {
	doc, err := toDocument(item)
	if err != nil {
		return err
	}
	if _, has := doc["id"]; !has && id != "" {
		doc["id"] = id
	}
	return c.store.Put(ctx, c.name, id, doc)
}

// Get fetches and decodes a typed document by id.
func (c *Collection[T]) Get(ctx context.Context, id string) (T, error) {
	var zero T
	doc, err := c.store.Get(ctx, c.name, id)
	if err != nil {
		return zero, err
	}
	return fromDocument[T](doc)
}

// Delete removes the document with the given id.
func (c *Collection[T]) Delete(ctx context.Context, id string) error {
	return c.store.Delete(ctx, c.name, id)
}

// Find executes a filtered, sorted, paginated query and decodes matching documents into []T.
func (c *Collection[T]) Find(ctx context.Context, q Query) ([]T, error) {
	docs, err := c.store.Find(ctx, c.name, q)
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(docs))
	for _, d := range docs {
		item, err := fromDocument[T](d)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// Count returns the number of documents matching filter.
func (c *Collection[T]) Count(ctx context.Context, filter map[string]any) (int64, error) {
	return c.store.Count(ctx, c.name, filter)
}

func toDocument(v any) (Document, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var doc Document
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	return doc, nil
}

func fromDocument[T any](doc Document) (T, error) {
	var out T
	b, err := json.Marshal(doc)
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(b, &out)
	return out, err
}

/* ───────────────────────── Forest DI Integration ───────────────────────── */

// Module creates a global Forest NoSQLModule providing nosql.Store in DI
// and closing it gracefully on OnModuleDestroy.
func Module(store Store) *forest.Module {
	if store == nil {
		store = NewMemoryStore()
	}
	return forest.NewModule("nosql").
		Global().
		Providers(forest.Value[Store](store)).
		OnDestroy(func(_ context.Context, _ *forest.Container) error {
			return store.Close()
		})
}

// ForCollection returns a forest.ProviderDef injecting *nosql.Collection[T]
// into feature modules (mirroring orm.ForFeature[T]).
func ForCollection[T any](collectionName string) forest.ProviderDef {
	return forest.Factory(func(c *forest.Container) (*Collection[T], error) {
		st, err := forest.Resolve[Store](c)
		if err != nil {
			return nil, err
		}
		return NewCollection[T](st, collectionName), nil
	})
}

/* ───────────────────────── 1. In-Memory Document Store ───────────────────────── */

// MemoryStore is a thread-safe in-memory NoSQL document store for tests and local dev.
type MemoryStore struct {
	mu   sync.RWMutex
	cols map[string]map[string][]byte
}

// NewMemoryStore creates an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{cols: make(map[string]map[string][]byte)}
}

func (m *MemoryStore) Put(_ context.Context, collection, id string, doc Document) error {
	if collection == "" || id == "" {
		return errors.New("nosql: collection and id are required")
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	col, ok := m.cols[collection]
	if !ok {
		col = make(map[string][]byte)
		m.cols[collection] = col
	}
	col[id] = b
	return nil
}

func (m *MemoryStore) Get(_ context.Context, collection, id string) (Document, error) {
	m.mu.RLock()
	col := m.cols[collection]
	raw, ok := col[id]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	var doc Document
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return doc, nil
}

func (m *MemoryStore) Delete(_ context.Context, collection, id string) error {
	m.mu.Lock()
	if col, ok := m.cols[collection]; ok {
		delete(col, id)
	}
	m.mu.Unlock()
	return nil
}

func (m *MemoryStore) Find(_ context.Context, collection string, q Query) ([]Document, error) {
	m.mu.RLock()
	col := m.cols[collection]
	raws := make([][]byte, 0, len(col))
	for _, b := range col {
		raws = append(raws, b)
	}
	m.mu.RUnlock()

	var matched []Document
	for _, raw := range raws {
		var doc Document
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
		if matchesFilter(doc, q.Filter) {
			matched = append(matched, doc)
		}
	}
	sortDocs(matched, q.SortBy, q.SortDesc)
	return slicePage(matched, q.Offset, q.Limit), nil
}

func (m *MemoryStore) Count(ctx context.Context, collection string, filter map[string]any) (int64, error) {
	docs, err := m.Find(ctx, collection, Query{Filter: filter})
	if err != nil {
		return 0, err
	}
	return int64(len(docs)), nil
}

func (m *MemoryStore) Close() error { return nil }

/* ───────────────────────── 2. Redis JSON Document Store ───────────────────────── */

// RedisStore stores JSON documents in Redis hashes keyed by collection name.
type RedisStore struct {
	client *redis.Client
	prefix string
}

// NewRedisStore creates a Redis-backed NoSQL document Store.
func NewRedisStore(client *redis.Client, keyPrefix ...string) *RedisStore {
	p := "forest:doc:"
	if len(keyPrefix) > 0 && keyPrefix[0] != "" {
		p = keyPrefix[0]
	}
	return &RedisStore{client: client, prefix: p}
}

func (r *RedisStore) Put(ctx context.Context, collection, id string, doc Document) error {
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return r.client.HSet(ctx, r.prefix+collection, id, b).Err()
}

func (r *RedisStore) Get(ctx context.Context, collection, id string) (Document, error) {
	raw, err := r.client.HGet(ctx, r.prefix+collection, id).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var doc Document
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return doc, nil
}

func (r *RedisStore) Delete(ctx context.Context, collection, id string) error {
	return r.client.HDel(ctx, r.prefix+collection, id).Err()
}

func (r *RedisStore) Find(ctx context.Context, collection string, q Query) ([]Document, error) {
	all, err := r.client.HGetAll(ctx, r.prefix+collection).Result()
	if err != nil {
		return nil, err
	}
	var matched []Document
	for _, raw := range all {
		var doc Document
		if json.Unmarshal([]byte(raw), &doc) != nil {
			continue
		}
		if matchesFilter(doc, q.Filter) {
			matched = append(matched, doc)
		}
	}
	sortDocs(matched, q.SortBy, q.SortDesc)
	return slicePage(matched, q.Offset, q.Limit), nil
}

func (r *RedisStore) Count(ctx context.Context, collection string, filter map[string]any) (int64, error) {
	if len(filter) == 0 {
		return r.client.HLen(ctx, r.prefix+collection).Result()
	}
	docs, err := r.Find(ctx, collection, Query{Filter: filter})
	if err != nil {
		return 0, err
	}
	return int64(len(docs)), nil
}

func (r *RedisStore) Close() error { return nil }

/* ───────────────────────── Shared Filter / Sort Helpers ───────────────────────── */

func matchesFilter(doc Document, filter map[string]any) bool {
	for k, want := range filter {
		got, ok := doc[k]
		if !ok {
			return false
		}
		if fmt.Sprintf("%v", got) != fmt.Sprintf("%v", want) {
			return false
		}
	}
	return true
}

func sortDocs(docs []Document, field string, desc bool) {
	if field == "" {
		return
	}
	sort.SliceStable(docs, func(i, j int) bool {
		a := fmt.Sprintf("%v", docs[i][field])
		b := fmt.Sprintf("%v", docs[j][field])
		if desc {
			return a > b
		}
		return a < b
	})
}

func slicePage(docs []Document, offset, limit int) []Document {
	if offset > 0 {
		if offset >= len(docs) {
			return nil
		}
		docs = docs[offset:]
	}
	if limit > 0 && limit < len(docs) {
		docs = docs[:limit]
	}
	return docs
}
