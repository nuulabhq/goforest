package rag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

var validPGIdent = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// PGVectorStore stores and searches RAG chunks in PostgreSQL using pgvector.
type PGVectorStore struct {
	pool  *pgxpool.Pool
	table string
}

var _ VectorStore = (*PGVectorStore)(nil)

// NewPGVectorStore initializes a pgvector-backed VectorStore on table
// (default "forest_rag_chunks"). Call EnsureSchema once before use.
func NewPGVectorStore(pool *pgxpool.Pool, table string) (*PGVectorStore, error) {
	if pool == nil {
		return nil, errors.New("rag: pgxpool is required")
	}
	if table == "" {
		table = "forest_rag_chunks"
	}
	if !validPGIdent.MatchString(table) {
		return nil, fmt.Errorf("rag: invalid table identifier %q", table)
	}
	return &PGVectorStore{pool: pool, table: table}, nil
}

// EnsureSchema enables the vector extension and creates the chunk table.
func (s *PGVectorStore) EnsureSchema(ctx context.Context) error {
	ddl := fmt.Sprintf(`
CREATE EXTENSION IF NOT EXISTS vector;
CREATE TABLE IF NOT EXISTS %s (
	doc_id     TEXT NOT NULL,
	chunk_idx  INTEGER NOT NULL,
	start_pos  INTEGER NOT NULL,
	end_pos    INTEGER NOT NULL,
	content    TEXT NOT NULL,
	metadata   JSONB NOT NULL DEFAULT '{}'::jsonb,
	embedding  vector NOT NULL,
	PRIMARY KEY (doc_id, chunk_idx)
);
CREATE INDEX IF NOT EXISTS %s_meta_idx ON %s USING GIN (metadata);
`, s.table, s.table, s.table)
	_, err := s.pool.Exec(ctx, ddl)
	return err
}

func (s *PGVectorStore) Upsert(ctx context.Context, docID string, records []VectorRecord) error {
	if docID == "" {
		return errors.New("rag: document ID is required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE doc_id = $1`, s.table), docID); err != nil {
		return err
	}
	stmt := fmt.Sprintf(`INSERT INTO %s (doc_id, chunk_idx, start_pos, end_pos, content, metadata, embedding) VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7::vector)`, s.table)
	for i, r := range records {
		meta := r.Metadata
		if meta == nil {
			meta = map[string]string{}
		}
		metaJSON, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, stmt, docID, i, r.Start, r.End, r.Text, string(metaJSON), formatPGVector(r.Vector)); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *PGVectorStore) Delete(ctx context.Context, docID string) error {
	_, err := s.pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE doc_id = $1`, s.table), docID)
	return err
}

func (s *PGVectorStore) Search(ctx context.Context, queryVector []float32, filter map[string]string, k int) ([]Hit, error) {
	if len(queryVector) == 0 || k <= 0 {
		return nil, errors.New("rag: query vector and positive limit required")
	}
	vecLit := formatPGVector(queryVector)
	args := []any{vecLit}
	where := ""
	if len(filter) > 0 {
		fJSON, err := json.Marshal(filter)
		if err != nil {
			return nil, err
		}
		args = append(args, string(fJSON))
		where = fmt.Sprintf(" WHERE metadata @> $%d::jsonb", len(args))
	}
	args = append(args, k)
	q := fmt.Sprintf(`
SELECT doc_id, content, metadata, start_pos, end_pos, 1 - (embedding <=> $1::vector) AS score
FROM %s%s
ORDER BY embedding <=> $1::vector ASC, doc_id ASC, start_pos ASC
LIMIT $%d
`, s.table, where, len(args))

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var hits []Hit
	for rows.Next() {
		var h Hit
		var metaRaw []byte
		if err := rows.Scan(&h.ID, &h.Text, &metaRaw, &h.Start, &h.End, &h.Score); err != nil {
			return nil, err
		}
		if len(metaRaw) > 0 {
			_ = json.Unmarshal(metaRaw, &h.Metadata)
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

func formatPGVector(v []float32) string {
	var b strings.Builder
	b.Grow(len(v)*8 + 2)
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'f', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}
