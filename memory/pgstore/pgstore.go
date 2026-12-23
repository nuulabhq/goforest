// Package pgstore is a Postgres + pgvector memory.Store for production use.
//
// It needs Postgres 13+ with the pgvector extension (0.5+ for HNSW). On
// startup it creates the extension (when the role may), the tables and the
// indexes: an HNSW cosine index on the embedding (when Dimensions is set), a
// GIN index on a generated tsvector column for keyword search, and B-tree
// indexes on the scope columns. Migrations are versioned and guarded by an
// advisory lock, so several processes can start at once.
package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nuulabhq/goforest/memory"
)

// Config configures the store.
type Config struct {
	// URL is a Postgres connection string (e.g. DATABASE_URL). Ignored when
	// Pool is set.
	URL string
	// Pool is an existing pool to use. The store does not close it.
	Pool *pgxpool.Pool
	// Table is the memories table; events go to Table+"_events". Default
	// "forest_memories". Lowercase letters, digits and underscores only.
	Table string
	// Dimensions of the embeddings. When > 0 the column is vector(N) with an
	// HNSW index; when 0 it is an unindexed vector of any size (exact scan).
	// It is fixed when the table is created.
	Dimensions int
	// TextSearchConfig is the Postgres text search configuration for keyword
	// search, e.g. "english" (default) or "simple". Fixed at table creation.
	TextSearchConfig string
	// SkipMigrate skips schema creation (when migrations run elsewhere).
	SkipMigrate bool
}

// Store is a Postgres-backed memory.Store.
type Store struct {
	pool    *pgxpool.Pool
	ownPool bool
	t       string // memories table
	ev      string // events table
	tsCfg   string
}

var _ memory.Store = (*Store)(nil)

var identRe = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,40}$`)

// New connects and migrates the schema.
func New(ctx context.Context, cfg Config) (*Store, error) {
	if cfg.Table == "" {
		cfg.Table = "forest_memories"
	}
	if cfg.TextSearchConfig == "" {
		cfg.TextSearchConfig = "english"
	}
	if !identRe.MatchString(cfg.Table) {
		return nil, fmt.Errorf("pgstore: invalid table name %q", cfg.Table)
	}
	if !identRe.MatchString(cfg.TextSearchConfig) {
		return nil, fmt.Errorf("pgstore: invalid text search config %q", cfg.TextSearchConfig)
	}
	if cfg.Dimensions < 0 || cfg.Dimensions > 16000 {
		return nil, fmt.Errorf("pgstore: invalid dimensions %d", cfg.Dimensions)
	}
	s := &Store{pool: cfg.Pool, t: cfg.Table, ev: cfg.Table + "_events", tsCfg: cfg.TextSearchConfig}
	if s.pool == nil {
		if cfg.URL == "" {
			return nil, errors.New("pgstore: URL or Pool is required")
		}
		pool, err := pgxpool.New(ctx, cfg.URL)
		if err != nil {
			return nil, fmt.Errorf("pgstore: connect: %w", err)
		}
		s.pool, s.ownPool = pool, true
	}
	if !cfg.SkipMigrate {
		if err := s.migrate(ctx, cfg.Dimensions); err != nil {
			s.Close()
			return nil, err
		}
	}
	return s, nil
}

// Pool returns the connection pool.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// Close closes the pool when the store created it.
func (s *Store) Close() error {
	if s.ownPool {
		s.pool.Close()
	}
	return nil
}

// migrations are applied in order; each runs once per table.
func (s *Store) migrations(dims int) []string {
	vecType := "vector"
	if dims > 0 {
		vecType = fmt.Sprintf("vector(%d)", dims)
	}
	t, ev := s.t, s.ev
	m1 := fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS %[1]s (
	id            text PRIMARY KEY,
	text          text NOT NULL,
	user_id       text NOT NULL DEFAULT '',
	agent_id      text NOT NULL DEFAULT '',
	run_id        text NOT NULL DEFAULT '',
	namespace     text NOT NULL DEFAULT '',
	categories    text[] NOT NULL DEFAULT '{}',
	metadata      jsonb NOT NULL DEFAULT '{}',
	importance    double precision NOT NULL DEFAULT 0.5,
	hash          text NOT NULL DEFAULT '',
	embedding     %[3]s,
	created_at    timestamptz NOT NULL,
	updated_at    timestamptz NOT NULL,
	valid_from    timestamptz NOT NULL,
	valid_to      timestamptz,
	superseded_by text NOT NULL DEFAULT '',
	version_of    text NOT NULL DEFAULT '',
	version       integer NOT NULL DEFAULT 1,
	tsv           tsvector GENERATED ALWAYS AS (to_tsvector('%[4]s'::regconfig, text)) STORED
);
CREATE INDEX IF NOT EXISTS %[1]s_scope_idx ON %[1]s (user_id, agent_id, run_id, namespace);
CREATE INDEX IF NOT EXISTS %[1]s_agent_idx ON %[1]s (agent_id) WHERE agent_id <> '';
CREATE INDEX IF NOT EXISTS %[1]s_run_idx ON %[1]s (run_id) WHERE run_id <> '';
CREATE INDEX IF NOT EXISTS %[1]s_ns_idx ON %[1]s (namespace) WHERE namespace <> '';
CREATE INDEX IF NOT EXISTS %[1]s_hash_idx ON %[1]s (hash);
CREATE INDEX IF NOT EXISTS %[1]s_updated_idx ON %[1]s (updated_at DESC);
CREATE INDEX IF NOT EXISTS %[1]s_version_of_idx ON %[1]s (version_of) WHERE version_of <> '';
CREATE INDEX IF NOT EXISTS %[1]s_tsv_idx ON %[1]s USING gin (tsv);
CREATE INDEX IF NOT EXISTS %[1]s_metadata_idx ON %[1]s USING gin (metadata jsonb_path_ops);
CREATE TABLE IF NOT EXISTS %[2]s (
	id         text PRIMARY KEY,
	memory_id  text NOT NULL,
	type       text NOT NULL,
	old_text   text NOT NULL DEFAULT '',
	new_text   text NOT NULL DEFAULT '',
	related_id text NOT NULL DEFAULT '',
	reason     text NOT NULL DEFAULT '',
	created_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS %[2]s_memory_idx ON %[2]s (memory_id, created_at);
`, t, ev, vecType, s.tsCfg)
	if dims > 0 {
		m1 += fmt.Sprintf("CREATE INDEX IF NOT EXISTS %[1]s_embedding_idx ON %[1]s USING hnsw (embedding vector_cosine_ops);\n", t)
	}
	return []string{m1}
}

func (s *Store) migrate(ctx context.Context, dims int) error {
	// The extension may already exist and the role may lack CREATE rights;
	// only fail if the type is still missing afterwards.
	_, extErr := s.pool.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS vector`)
	var ok bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_type WHERE typname = 'vector')`).Scan(&ok); err != nil {
		return fmt.Errorf("pgstore: migrate: %w", err)
	}
	if !ok {
		return fmt.Errorf("pgstore: the pgvector extension is not installed (CREATE EXTENSION vector failed: %v)", extErr)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("pgstore: migrate: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "forest_memory:"+s.t); err != nil {
		return fmt.Errorf("pgstore: migrate lock: %w", err)
	}
	schema := s.t + "_schema"
	if _, err := tx.Exec(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (version integer NOT NULL)`, schema)); err != nil {
		return fmt.Errorf("pgstore: migrate: %w", err)
	}
	var version int
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT COALESCE(MAX(version), 0) FROM %s`, schema)).Scan(&version); err != nil {
		return fmt.Errorf("pgstore: migrate: %w", err)
	}
	migs := s.migrations(dims)
	for i := version; i < len(migs); i++ {
		if _, err := tx.Exec(ctx, migs[i]); err != nil {
			return fmt.Errorf("pgstore: migration %d: %w", i+1, err)
		}
	}
	if version < len(migs) {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %[1]s; INSERT INTO %[1]s (version) VALUES (%[2]d)`, schema, len(migs))); err != nil {
			return fmt.Errorf("pgstore: migrate: %w", err)
		}
	}
	return tx.Commit(ctx)
}

const cols = `id, text, user_id, agent_id, run_id, namespace, categories, metadata, importance, hash,
	embedding::text, created_at, updated_at, valid_from, valid_to, superseded_by, version_of, version`

func scanItem(row pgx.Row, extra ...any) (memory.Item, error) {
	var it memory.Item
	var meta []byte
	var emb *string
	dest := []any{&it.ID, &it.Text, &it.UserID, &it.AgentID, &it.RunID, &it.Namespace, &it.Categories, &meta,
		&it.Importance, &it.Hash, &emb, &it.CreatedAt, &it.UpdatedAt, &it.ValidFrom, &it.ValidTo,
		&it.SupersededBy, &it.VersionOf, &it.Version}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return it, err
	}
	if len(meta) > 0 && string(meta) != "{}" {
		if err := json.Unmarshal(meta, &it.Metadata); err != nil {
			return it, err
		}
	}
	if len(it.Categories) == 0 {
		it.Categories = nil
	}
	if emb != nil {
		v, err := parseVector(*emb)
		if err != nil {
			return it, err
		}
		it.Embedding = v
	}
	it.CreatedAt = it.CreatedAt.UTC()
	it.UpdatedAt = it.UpdatedAt.UTC()
	it.ValidFrom = it.ValidFrom.UTC()
	if it.ValidTo != nil {
		t := it.ValidTo.UTC()
		it.ValidTo = &t
	}
	return it, nil
}

func formatVector(v []float32) *string {
	if len(v) == 0 {
		return nil
	}
	var sb strings.Builder
	sb.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(strconv.FormatFloat(float64(x), 'g', -1, 32))
	}
	sb.WriteByte(']')
	s := sb.String()
	return &s
}

func parseVector(s string) ([]float32, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	if s == "" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	out := make([]float32, len(parts))
	for i, p := range parts {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 32)
		if err != nil {
			return nil, fmt.Errorf("pgstore: bad vector: %w", err)
		}
		out[i] = float32(f)
	}
	return out, nil
}

// where renders f as SQL conditions, appending to args.
func where(f memory.Filter, args *[]any) string {
	arg := func(v any) string {
		*args = append(*args, v)
		return "$" + strconv.Itoa(len(*args))
	}
	conds := []string{"TRUE"}
	for _, c := range [...]struct{ col, v string }{
		{"user_id", f.Scope.UserID}, {"agent_id", f.Scope.AgentID}, {"run_id", f.Scope.RunID}, {"namespace", f.Scope.Namespace},
	} {
		if c.v != "" {
			conds = append(conds, c.col+" = "+arg(c.v))
		}
	}
	if f.Hash != "" {
		conds = append(conds, "hash = "+arg(f.Hash))
	}
	switch {
	case f.AsOf != nil:
		p := arg(f.AsOf.UTC())
		conds = append(conds, "valid_from <= "+p+" AND (valid_to IS NULL OR valid_to > "+p+")")
	case !f.IncludeInvalid:
		conds = append(conds, "valid_to IS NULL")
	}
	if len(f.Categories) > 0 {
		conds = append(conds, "categories && "+arg(f.Categories)+"::text[]")
	}
	if len(f.Metadata) > 0 {
		b, _ := json.Marshal(f.Metadata)
		conds = append(conds, "metadata @> "+arg(string(b))+"::jsonb")
	}
	return strings.Join(conds, " AND ")
}

// Apply implements memory.Store.
func (s *Store) Apply(ctx context.Context, items []memory.Item, events []memory.Event) error {
	if len(items) == 0 && len(events) == 0 {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	b := &pgx.Batch{}
	for _, it := range items {
		meta := []byte("{}")
		if len(it.Metadata) > 0 {
			if meta, err = json.Marshal(it.Metadata); err != nil {
				return fmt.Errorf("pgstore: metadata: %w", err)
			}
		}
		cats := it.Categories
		if cats == nil {
			cats = []string{}
		}
		var validTo *time.Time
		if it.ValidTo != nil {
			t := it.ValidTo.UTC()
			validTo = &t
		}
		b.Queue(fmt.Sprintf(`INSERT INTO %s (id, text, user_id, agent_id, run_id, namespace, categories, metadata, importance, hash,
	embedding, created_at, updated_at, valid_from, valid_to, superseded_by, version_of, version)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9,$10,$11::vector,$12,$13,$14,$15,$16,$17,$18)
ON CONFLICT (id) DO UPDATE SET text=EXCLUDED.text, user_id=EXCLUDED.user_id, agent_id=EXCLUDED.agent_id,
	run_id=EXCLUDED.run_id, namespace=EXCLUDED.namespace, categories=EXCLUDED.categories, metadata=EXCLUDED.metadata,
	importance=EXCLUDED.importance, hash=EXCLUDED.hash, embedding=EXCLUDED.embedding, created_at=EXCLUDED.created_at,
	updated_at=EXCLUDED.updated_at, valid_from=EXCLUDED.valid_from, valid_to=EXCLUDED.valid_to,
	superseded_by=EXCLUDED.superseded_by, version_of=EXCLUDED.version_of, version=EXCLUDED.version`, s.t),
			it.ID, it.Text, it.UserID, it.AgentID, it.RunID, it.Namespace, cats, string(meta), it.Importance, it.Hash,
			formatVector(it.Embedding), it.CreatedAt.UTC(), it.UpdatedAt.UTC(), it.ValidFrom.UTC(), validTo,
			it.SupersededBy, it.VersionOf, it.Version)
	}
	for _, ev := range events {
		b.Queue(fmt.Sprintf(`INSERT INTO %s (id, memory_id, type, old_text, new_text, related_id, reason, created_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (id) DO NOTHING`, s.ev),
			ev.ID, ev.MemoryID, string(ev.Type), ev.OldText, ev.NewText, ev.RelatedID, ev.Reason, ev.CreatedAt.UTC())
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("pgstore: apply: %w", err)
	}
	return tx.Commit(ctx)
}

// Get implements memory.Store.
func (s *Store) Get(ctx context.Context, id string) (*memory.Item, error) {
	it, err := scanItem(s.pool.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM %s WHERE id = $1`, cols, s.t), id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, memory.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("pgstore: get: %w", err)
	}
	return &it, nil
}

// Delete implements memory.Store.
func (s *Store) Delete(ctx context.Context, id string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, fmt.Sprintf(`DELETE FROM %s WHERE id = $1 OR version_of = $1 RETURNING id`, s.t), id)
	if err != nil {
		return fmt.Errorf("pgstore: delete: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("pgstore: delete: %w", err)
	}
	found := false
	for _, x := range ids {
		if x == id {
			found = true
		}
	}
	if !found {
		return memory.ErrNotFound
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE memory_id = ANY($1)`, s.ev), ids); err != nil {
		return fmt.Errorf("pgstore: delete: %w", err)
	}
	return tx.Commit(ctx)
}

func (s *Store) queryItems(ctx context.Context, sql string, args []any, withScore bool) ([]memory.Scored, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []memory.Scored{}
	for rows.Next() {
		var sc memory.Scored
		var extra []any
		if withScore {
			extra = append(extra, &sc.Score)
		}
		if sc.Item, err = scanItem(rows, extra...); err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// List implements memory.Store.
func (s *Store) List(ctx context.Context, f memory.Filter) ([]memory.Item, error) {
	var args []any
	sql := fmt.Sprintf(`SELECT %s FROM %s WHERE %s ORDER BY updated_at DESC, id ASC`, cols, s.t, where(f, &args))
	if f.Limit > 0 {
		sql += " LIMIT " + strconv.Itoa(f.Limit)
	}
	if f.Offset > 0 {
		sql += " OFFSET " + strconv.Itoa(f.Offset)
	}
	sc, err := s.queryItems(ctx, sql, args, false)
	if err != nil {
		return nil, fmt.Errorf("pgstore: list: %w", err)
	}
	out := make([]memory.Item, len(sc))
	for i := range sc {
		out[i] = sc[i].Item
	}
	return out, nil
}

// SearchVector implements memory.Store (cosine distance, HNSW when indexed).
func (s *Store) SearchVector(ctx context.Context, vec []float32, f memory.Filter, k int) ([]memory.Scored, error) {
	if len(vec) == 0 || k <= 0 {
		return []memory.Scored{}, nil
	}
	args := []any{formatVector(vec)}
	w := where(f, &args)
	sql := fmt.Sprintf(`SELECT %s, 1 - (embedding <=> $1::vector) AS score FROM %s
WHERE embedding IS NOT NULL AND %s ORDER BY embedding <=> $1::vector, id LIMIT %d`, cols, s.t, w, k)
	out, err := s.queryItems(ctx, sql, args, true)
	if err != nil {
		return nil, fmt.Errorf("pgstore: vector search: %w", err)
	}
	return out, nil
}

// tsQuery builds an OR query of the content words of q, safe for to_tsquery.
func tsQuery(q string) string {
	seen := map[string]bool{}
	var terms []string
	for _, tok := range memory.Tokenize(q) {
		tok = strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return r
			}
			return -1
		}, tok)
		if tok != "" && !seen[tok] {
			seen[tok] = true
			terms = append(terms, tok)
		}
	}
	return strings.Join(terms, " | ")
}

// SearchKeyword implements memory.Store with Postgres full-text search
// (OR of the query terms, ranked by ts_rank_cd).
func (s *Store) SearchKeyword(ctx context.Context, query string, f memory.Filter, k int) ([]memory.Scored, error) {
	tq := tsQuery(query)
	if tq == "" || k <= 0 {
		return []memory.Scored{}, nil
	}
	args := []any{tq}
	w := where(f, &args)
	sql := fmt.Sprintf(`SELECT %s, ts_rank_cd(tsv, q, 32) AS score FROM %s, to_tsquery('%s'::regconfig, $1) q
WHERE tsv @@ q AND %s ORDER BY score DESC, id LIMIT %d`, cols, s.t, s.tsCfg, w, k)
	out, err := s.queryItems(ctx, sql, args, true)
	if err != nil {
		return nil, fmt.Errorf("pgstore: keyword search: %w", err)
	}
	return out, nil
}

// Events implements memory.Store.
func (s *Store) Events(ctx context.Context, memoryID string) ([]memory.Event, error) {
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`SELECT id, memory_id, type, old_text, new_text, related_id, reason, created_at
FROM %s WHERE memory_id = $1 ORDER BY created_at, id`, s.ev), memoryID)
	if err != nil {
		return nil, fmt.Errorf("pgstore: events: %w", err)
	}
	defer rows.Close()
	out := []memory.Event{}
	for rows.Next() {
		var ev memory.Event
		var typ string
		if err := rows.Scan(&ev.ID, &ev.MemoryID, &typ, &ev.OldText, &ev.NewText, &ev.RelatedID, &ev.Reason, &ev.CreatedAt); err != nil {
			return nil, fmt.Errorf("pgstore: events: %w", err)
		}
		ev.Type = memory.EventType(typ)
		ev.CreatedAt = ev.CreatedAt.UTC()
		out = append(out, ev)
	}
	return out, rows.Err()
}

// DeleteScope implements memory.Store.
func (s *Store) DeleteScope(ctx context.Context, scope memory.Scope) (int, error) {
	if scope.IsZero() {
		return 0, memory.Invalidf("DeleteScope requires a non-empty scope")
	}
	var args []any
	w := where(memory.Filter{Scope: scope, IncludeInvalid: true}, &args)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, fmt.Sprintf(`DELETE FROM %s WHERE %s RETURNING id`, s.t, w), args...)
	if err != nil {
		return 0, fmt.Errorf("pgstore: delete scope: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("pgstore: delete scope: %w", err)
	}
	if len(ids) > 0 {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE memory_id = ANY($1)`, s.ev), ids); err != nil {
			return 0, fmt.Errorf("pgstore: delete scope: %w", err)
		}
	}
	return len(ids), tx.Commit(ctx)
}
