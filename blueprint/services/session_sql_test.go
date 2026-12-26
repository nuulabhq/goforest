package services

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/blueprint/dbconn"
)

func TestSQLSessionStoreConfiguration(t *testing.T) {
	db, err := dbconn.Open("sqlite", filepath.Join(t.TempDir(), "missing.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := NewSQLSessionStore(nil, "sqlite", "test"); err == nil {
		t.Fatal("nil database accepted")
	}
	if _, err := NewSQLSessionStore(db, "unknown", "test"); err == nil {
		t.Fatal("unknown dialect accepted")
	}
	if _, err := NewSQLSessionStore(db, "sqlite", ""); err == nil {
		t.Fatal("empty namespace accepted")
	}
	s, err := NewSQLSessionStore(db, "sqlite", "test")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Ping(t.Context()); err == nil {
		t.Fatal("unmigrated database reported ready")
	}
	if err = s.AutoMigrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Cleanup(t.Context(), 0); err == nil {
		t.Fatal("unbounded cleanup")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = s.Get(canceled, "example"); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation was not propagated")
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Get(t.Context(), "example"); err == nil {
		t.Fatal("outage appeared to be a missing session")
	}
	if ok, err := s.CompareAndSwap(t.Context(), "example", nil, []byte("private"), time.Minute); ok || err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("outage did not fail closed")
	}
}

func sqlSessionReplicas(t *testing.T, dialect string) (*SQLSessionStore, *SQLSessionStore) {
	t.Helper()
	ctx := t.Context()
	dsn := filepath.Join(t.TempDir(), "sessions.db")
	if dialect != "sqlite" {
		key := "FOREST_TEST_" + strings.ToUpper(dialect) + "_URL"
		if dsn = os.Getenv(key); dsn == "" {
			t.Skip("set " + key + " to a disposable database")
		}
	}
	open := func(ns string) *SQLSessionStore {
		db, err := dbconn.Open(dialect, dsn)
		if err != nil {
			t.Fatal("cannot open session test database")
		}
		t.Cleanup(func() { db.Close() })
		// Each simulated process has an independent connection with its
		// search path pinned to the disposable test schema below.
		db.SetMaxOpenConns(1)
		s, err := NewSQLSessionStore(db, dialect, ns)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	a, b := open("Shop"), open("Shop")
	if dialect != "sqlite" {
		schema := "forest_sessions_" + strconv.FormatInt(time.Now().UnixNano(), 10)
		if _, err := a.db.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
			t.Fatal("cannot create test schema")
		}
		use, drop := "USE "+schema, "DROP SCHEMA "+schema
		if dialect == "postgres" {
			use, drop = "SET search_path TO "+schema, drop+" CASCADE"
		}
		t.Cleanup(func() {
			if _, err := a.db.Exec(drop); err != nil {
				t.Error("cannot drop test schema")
			}
		})
		for _, s := range []*SQLSessionStore{a, b} {
			if _, err := s.db.ExecContext(ctx, use); err != nil {
				t.Fatal("cannot select test schema")
			}
		}
	}
	return a, b
}

func TestSQLSessionStore(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres", "mysql"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			a, b := sqlSessionReplicas(t, dialect)
			other, err := NewSQLSessionStore(a.db, dialect, "shop")
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range []*SQLSessionStore{a, b} {
				if err := s.AutoMigrate(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if err := other.Ping(ctx); err != nil {
				t.Fatal(err)
			}
			swap := func(s *SQLSessionStore, key string, old, next []byte, ttl time.Duration, want bool) {
				t.Helper()
				ok, err := s.CompareAndSwap(ctx, key, old, next, ttl)
				if err != nil || ok != want {
					t.Fatalf("CAS %q: got %t, want %t, error %v", key, ok, want, err)
				}
			}
			check := func(s *SQLSessionStore, key string, want []byte) {
				t.Helper()
				got, err := s.Get(ctx, key)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("Get %q: unexpected value or error %v", key, err)
				}
			}
			value := []byte{0, 255, 'A', 0, ' '}
			updated := []byte{0, 255, 'a', 0, ' '}
			check(a, "T", nil)
			swap(a, "T", nil, value, time.Minute, true)
			check(b, "T", value)
			check(b, "t", nil)
			check(b, "T ", nil)
			check(other, "T", nil)
			swap(b, "T", nil, updated, time.Minute, false)
			swap(b, "T", updated, nil, 0, false)
			swap(b, "T", value[:4], updated, time.Minute, false)
			swap(b, "T", value, value, time.Minute, true)
			swap(b, "T", value, updated, time.Minute, true)
			check(a, "T", updated)
			swap(a, "T", updated, nil, 0, true)
			swap(a, "T", updated, nil, 0, false)
			check(b, "T", nil)

			// Start with two independent connection pools and race both first
			// issue and replacement of an existing token, then one-use removal.
			for _, pair := range [][2][]byte{{nil, value}, {value, updated}, {updated, nil}} {
				var wg sync.WaitGroup
				var wins atomic.Int32
				start := make(chan struct{})
				for i := range 12 {
					wg.Go(func() {
						s := []*SQLSessionStore{a, b}[i%2]
						<-start
						ok, err := s.CompareAndSwap(ctx, "race", pair[0], pair[1], time.Minute)
						if err != nil {
							t.Error(err)
						}
						if ok {
							wins.Add(1)
						}
					})
				}
				close(start)
				wg.Wait()
				if wins.Load() != 1 {
					t.Fatalf("CAS winners = %d", wins.Load())
				}
				check(b, "race", pair[1])
			}

			swap(a, "live", nil, value, time.Minute, true)
			swap(other, "stale", nil, value, time.Millisecond, true)
			for i := range 4 {
				swap(a, strconv.Itoa(i), nil, value, time.Millisecond, true)
			}
			time.Sleep(10 * time.Millisecond)
			check(b, "0", nil)
			swap(a, "0", value, updated, time.Minute, false)
			swap(b, "0", value, nil, 0, false)
			swap(a, "0", nil, updated, time.Minute, true)
			for _, tc := range []struct {
				store *SQLSessionStore
				want  int64
			}{{a, 2}, {b, 1}, {a, 0}, {other, 1}} {
				if n, err := tc.store.Cleanup(ctx, 2); err != nil || n != tc.want {
					t.Fatalf("cleaned %d, want %d, error %v", n, tc.want, err)
				}
			}
			check(a, "live", value)
			check(b, "0", updated)
		})
	}
}
