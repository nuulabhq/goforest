// Package postgres stores versioned Forest state alongside pgqueue.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nuulabhq/goforest/workflow"
)

type Store struct {
	Pool *pgxpool.Pool
	Kind string
}

func (s Store) Bucket(kind string) Store { return Store{s.Pool, kind} }
func (s Store) Version(ctx context.Context) (int, error) {
	var v int
	err := s.Pool.QueryRow(ctx, "SELECT (to_regclass('public.forest_state_v1') IS NOT NULL)::int").Scan(&v)
	return v, err
}
func (s Store) Migrate(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('forest.state.migration'))"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS public.forest_state_v1 (
 kind text NOT NULL,id text NOT NULL, data bytea NOT NULL,updated timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(kind,id))`)
		return err
	})
}

// Rollback refuses to discard any application data.
func (s Store) Rollback(ctx context.Context) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "LOCK TABLE public.forest_state_v1 IN ACCESS EXCLUSIVE MODE"); err != nil {
		return err
	}
	var used bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM public.forest_state_v1)").Scan(&used); err != nil {
		return err
	}
	if used {
		return errors.New("refusing to drop non-empty state table")
	}
	if _, err = tx.Exec(ctx, "DROP TABLE public.forest_state_v1"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func (s Store) Save(ctx context.Context, id string, data []byte) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO public.forest_state_v1(kind,id,data) VALUES($1,$2,$3) ON CONFLICT(kind,id) DO UPDATE SET data=excluded.data,updated=now()`, s.Kind, id, data)
	return err
}
func (s Store) Load(ctx context.Context, id string) ([]byte, error) {
	var data []byte
	err := s.Pool.QueryRow(ctx, `SELECT data FROM public.forest_state_v1 WHERE kind=$1 AND id=$2`, s.Kind, id).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		err = fmt.Errorf("%w: %s", workflow.ErrStateNotFound, id)
	}
	return data, err
}
func (s Store) Delete(ctx context.Context, id string) error {
	_, err := s.Pool.Exec(ctx, "DELETE FROM public.forest_state_v1 WHERE kind=$1 AND id=$2", s.Kind, id)
	return err
}
func (s Store) Each(ctx context.Context, limit int, fn func(string, []byte) error) error {
	rows, err := s.Pool.Query(ctx, `SELECT id,data FROM (SELECT id,data,updated FROM public.forest_state_v1 WHERE kind=$1 ORDER BY updated DESC LIMIT NULLIF($2::bigint,0)) t ORDER BY updated`, s.Kind, limit)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var data []byte
		if err := rows.Scan(&id, &data); err != nil {
			return err
		}
		if err := fn(id, data); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Update serializes read-modify-write across processes even when the row doesn't exist yet.
func (s Store) Update(id string, fn func([]byte) ([]byte, error)) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.UpdateContext(ctx, id, fn)
}

// UpdateContext binds the read-modify-write operation to the caller's deadline.
func (s Store) UpdateContext(ctx context.Context, id string, fn func([]byte) ([]byte, error)) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", s.Kind+":"+id); err != nil {
		return err
	}
	var data []byte
	err = tx.QueryRow(ctx, "SELECT data FROM public.forest_state_v1 WHERE kind=$1 AND id=$2", s.Kind, id).Scan(&data)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	next, err := fn(data)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO public.forest_state_v1(kind,id,data) VALUES($1,$2,$3) ON CONFLICT(kind,id) DO UPDATE SET data=excluded.data,updated=now()", s.Kind, id, next); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
