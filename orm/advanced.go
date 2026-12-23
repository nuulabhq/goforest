package orm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/cache"
)

// ErrOptimisticLock is returned by Repository.Update when a model with an
// `orm:"version"` column was modified concurrently by another transaction.
var ErrOptimisticLock = errors.New("orm: optimistic lock conflict (record was modified concurrently)")

/* ───────────────────────── Read/Write Replica Splitting ───────────────────────── */

// WithReadReplicas configures one or more read-replica Executors on the Engine
// (NestJS TypeORM replication: { master, slaves } equivalent).
// Non-transactional SELECT / COUNT queries round-robin across replicas while all
// writes and active Transactions always route to the primary Executor.
func WithReadReplicas(replicas ...Executor) EngineOption {
	return func(e *Engine) {
		for _, r := range replicas {
			if r != nil {
				e.replicas = append(e.replicas, r)
			}
		}
	}
}

// WithCacheStore attaches a default cache.Store to the ORM Engine for `.Cache(ttl)` queries.
func WithCacheStore(store cache.Store) EngineOption {
	return func(e *Engine) { e.cacheStore = store }
}

func (e *Engine) readExecutor(ctx context.Context) Executor {
	// Inside a transaction, always read from the active primary transaction for consistency
	if tx, ok := ctx.Value(ormTxKey{}).(TxExecutor); ok && tx != nil {
		return tx
	}
	if len(e.replicas) == 0 {
		return e.exec
	}
	idx := e.replicaSeq.Add(1) - 1
	return e.replicas[int(idx)%len(e.replicas)]
}

/* ───────────────────────── Health Check & Seeders ───────────────────────── */

// Ping verifies database connectivity (for Kubernetes /ready probes and health checks).
func (e *Engine) Ping(ctx context.Context) error {
	var one int
	return e.queryRowSQL(ctx, "health", "ping", "SELECT 1").Scan(&one)
}

// Seeder populates initial or test data into a database (Laravel/NestJS Seeder pattern).
type Seeder interface {
	Name() string
	Run(ctx context.Context, engine *Engine) error
}

// SeederFunc adapts a named function to Seeder.
type SeederFunc struct {
	Label string
	Fn    func(ctx context.Context, engine *Engine) error
}

func (s SeederFunc) Name() string                                    { return s.Label }
func (s SeederFunc) Run(ctx context.Context, engine *Engine) error   { return s.Fn(ctx, engine) }

// Seed executes one or more Seeders in order inside a transaction.
func (e *Engine) Seed(ctx context.Context, seeders ...Seeder) error {
	return e.Transaction(ctx, func(txCtx context.Context) error {
		for _, s := range seeders {
			if err := s.Run(txCtx, e); err != nil {
				return fmt.Errorf("orm: seeder %q failed: %w", s.Name(), err)
			}
		}
		return nil
	})
}

/* ───────────────────────── Multi-Database Named Connections ───────────────────────── */

// ConnectionRegistry manages multiple named ORM Engines (e.g. "primary", "analytics",
// "billing") for NestJS multi-connection architectures.
type ConnectionRegistry struct {
	mu      sync.RWMutex
	engines map[string]*Engine
}

// NewConnectionRegistry creates an empty named ORM connection registry.
func NewConnectionRegistry() *ConnectionRegistry {
	return &ConnectionRegistry{engines: make(map[string]*Engine)}
}

// Register stores a named Engine.
func (r *ConnectionRegistry) Register(name string, eng *Engine) {
	r.mu.Lock()
	r.engines[name] = eng
	r.mu.Unlock()
}

// Get retrieves a named Engine.
func (r *ConnectionRegistry) Get(name string) (*Engine, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	eng, ok := r.engines[name]
	return eng, ok
}

// Close closes every registered Engine.
func (r *ConnectionRegistry) Close() error {
	r.mu.RLock()
	list := make([]*Engine, 0, len(r.engines))
	for _, e := range r.engines {
		list = append(list, e)
	}
	r.mu.RUnlock()
	var firstErr error
	for _, e := range list {
		if err := e.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ConnectionsModule registers multiple named ORM Engines in Forest DI (and also
// binds "default" or "primary" as the default *orm.Engine if present).
func ConnectionsModule(engines map[string]*Engine) *forest.Module {
	reg := NewConnectionRegistry()
	for name, e := range engines {
		reg.Register(name, e)
	}
	providers := []forest.ProviderDef{forest.Value(reg)}
	if def, ok := engines["default"]; ok {
		providers = append(providers, forest.Value(def))
	} else if prim, ok := engines["primary"]; ok {
		providers = append(providers, forest.Value(prim))
	}
	return forest.NewModule("orm_connections").
		Global().
		Providers(providers...).
		OnDestroy(func(_ context.Context, _ *forest.Container) error {
			return reg.Close()
		})
}

// ForFeatureNamed injects a *Repository[T] bound to a specific named database
// connection from ConnectionRegistry (NestJS TypeOrmModule.forFeature([Event], 'analytics')).
func ForFeatureNamed[T any](connectionName string) forest.ProviderDef {
	return forest.Factory(func(c *forest.Container) (*Repository[T], error) {
		reg, err := forest.Resolve[*ConnectionRegistry](c)
		if err != nil {
			return nil, err
		}
		eng, ok := reg.Get(connectionName)
		if !ok {
			return nil, fmt.Errorf("orm: connection %q not found in ConnectionRegistry", connectionName)
		}
		return NewRepository[T](eng), nil
	})
}

/* ───────────────────────── Query Cache Helpers ───────────────────────── */

func ormCacheKey(table, sqlStr string, args []any, customKey string) string {
	if customKey != "" {
		return "orm:" + table + ":" + customKey
	}
	h := sha256.New()
	h.Write([]byte(table))
	h.Write([]byte{0})
	h.Write([]byte(sqlStr))
	h.Write([]byte{0})
	b, _ := json.Marshal(args)
	h.Write(b)
	return "orm:" + table + ":" + hex.EncodeToString(h.Sum(nil)[:16])
}

// ensure atomic import used by replicaSeq on Engine
var _ atomic.Uint64
