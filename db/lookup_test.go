package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func lookupDSN(t *testing.T) string {
	t.Helper()
	url := os.Getenv("FOREST_TEST_POSTGRES_URL")
	if url == "" {
		t.Skip("set FOREST_TEST_POSTGRES_URL for PostgreSQL integration")
	}
	return url
}

func lookupDB(t *testing.T) *DB {
	t.Helper()
	d, err := Connect(t.Context(), Config{URL: lookupDSN(t), MaxConns: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d
}

func TestLookupConfiguration(t *testing.T) {
	for _, cfg := range []LookupConfig{{Workers: -1}, {BatchSize: -1}, {BatchSize: 129}, {QueueSize: -1}, {Timeout: -1}} {
		if _, err := NewLookup[int](&DB{pool: new(pgxpool.Pool)}, "select $1", pgx.RowTo[int], cfg); err == nil {
			t.Fatal("accepted invalid lookup settings")
		}
	}
	if _, err := NewLookup[int](nil, "select $1", pgx.RowTo[int], LookupConfig{}); err == nil {
		t.Fatal("missing pool")
	}
}

func TestLookupQueueLimit(t *testing.T) {
	d := lookupDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	busy, release := make(chan struct{}), make(chan struct{})
	l, err := NewLookup[int](d, "select $1::int", func(row pgx.CollectableRow) (int, error) {
		n, err := pgx.RowTo[int](row)
		switch n {
		case 1:
			close(busy)
			select {
			case <-release:
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		case 3:
			t.Error("rejected read reached the decoder")
		}
		return n, err
	}, LookupConfig{Workers: 1, BatchSize: 8, QueueSize: 1})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	defer func() {
		cancel() // unblock the decoder before closing on failure
		l.Close()
		wg.Wait()
	}()
	read := func(key int) {
		wg.Go(func() {
			if n, err := l.TryGet(ctx, key); err != nil || n != key {
				t.Errorf("TryGet(%d) = %d, %v", key, n, err)
			}
		})
	}
	read(1)
	select {
	case <-busy:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	read(2)
	for len(l.inbox.Load().jobs) != 1 {
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := l.TryGet(ctx, 3); !errors.Is(err, ErrLookupBusy) {
		t.Fatalf("full queue: %v", err)
	}
	if err := d.WithTx(ctx, func(tx context.Context) error {
		n, err := l.TryGet(tx, 4)
		if n != 4 {
			t.Errorf("queued transactional read: %d", n)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	short, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	if _, err := l.Get(short, 5); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Get should wait for queue capacity: %v", err)
	}
	close(release)
	wg.Wait()
	l.Close()
	if _, err := l.TryGet(ctx, 6); !errors.Is(err, ErrLookupClosed) {
		t.Fatalf("after close: %v", err)
	}
}

type lookupRecord struct {
	ID    int
	Label string
}

func (v *lookupRecord) ScanRow(rows pgx.Rows) error {
	return rows.Scan(&v.ID, &v.Label)
}

func TestLookupScanning(t *testing.T) {
	d := lookupDB(t)
	ctx := t.Context()
	l, err := NewLookup[int](d, "select $1::int as id, 'spruce'::text as label", func(row pgx.CollectableRow) (lookupRecord, error) {
		var v lookupRecord
		values, err := row.Values()
		if err != nil {
			return v, err
		}
		if len(row.RawValues()) != 2 || row.FieldDescriptions()[1].Name != "label" || values[1] != "spruce" {
			return v, errors.New("missing lookup values or field descriptions")
		}
		switch values[0].(int32) {
		case 1:
			// A decoder can suppress its own error. The underlying Rows
			// must still report the failed conversion to CollectExactlyOneRow.
			_ = row.Scan(&v.ID, new(int))
			_ = row.Scan(&v.ID, &v.Label) // a second scan must preserve the first error
			return v, nil
		case 2:
			err = row.Scan(&v)
		case 3:
			err = row.Scan(nil, &v.Label)
		default:
			err = row.Scan(&v.ID, &v.Label)
		}
		return v, err
	}, LookupConfig{Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var scanErr pgx.ScanArgError
	if _, err := l.Get(ctx, 1); !errors.As(err, &scanErr) || scanErr.ColumnIndex != 1 || scanErr.FieldName != "label" {
		t.Fatalf("missing column error: %v", err)
	}
	for key, want := range map[int]int{2: 2, 3: 0, 4: 4} {
		if v, err := l.Get(ctx, key); err != nil || v.ID != want || v.Label != "spruce" {
			t.Errorf("key %d: %+v, %v", key, v, err)
		}
	}
}

func TestLookupPipeline(t *testing.T) {
	d := lookupDB(t)
	ctx := t.Context()
	// The sequence proves that concurrent requests with the same key
	// execute independently, even when they share a flush.
	name := fmt.Sprintf("forest_lookup_%d", time.Now().UnixNano())
	if _, err := d.pool.Exec(ctx, "create sequence "+name); err != nil {
		t.Fatal(err)
	}
	defer d.pool.Exec(context.Background(), "drop sequence "+name)
	type result struct {
		Key     int
		Counter int64
	}
	l, err := NewLookup[int](d, "SELECT 120/$1::int, nextval('"+name+"')", func(r pgx.CollectableRow) (v result, e error) {
		e = r.Scan(&v.Key, &v.Counter)
		return
	}, LookupConfig{Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var wg sync.WaitGroup
	var unique sync.Map
	for i := range 512 {
		wg.Go(func() {
			key := i % 8
			v, e := l.Get(ctx, key)
			if key == 0 {
				if e == nil {
					t.Error("expected division error")
				}
				return
			}
			if e != nil || v.Key != 120/key {
				t.Errorf("lookup %d = %+v, %v", key, v, e)
				return
			}
			if _, exists := unique.LoadOrStore(v.Counter, true); exists {
				t.Errorf("reused result %d", v.Counter)
			}
		})
	}
	wg.Wait()
	for _, n := range []int{0, 1, 2} {
		func() {
			q, e := NewLookup[int](d, "select generate_series(1,$1::int)", pgx.RowTo[int], LookupConfig{})
			if e != nil {
				t.Fatal(e)
			}
			defer q.Close()
			v, e := q.Get(ctx, n)
			if !errors.Is(e, []error{pgx.ErrNoRows, nil, pgx.ErrTooManyRows}[n]) || (n == 1 && v != 1) {
				t.Fatalf("cardinality %d got %v %v", n, v, e)
			}
		}()
	}
}

func TestLookupTransaction(t *testing.T) {
	d := lookupDB(t)
	ctx := t.Context()
	l, err := NewLookup[int](d, "select $1::int + current_setting('forest.delta')::int", pgx.RowTo[int], LookupConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	err = d.WithTx(ctx, func(tx context.Context) error {
		if _, err := d.Q(tx).Exec(tx, "SET LOCAL forest.delta = '40'"); err != nil {
			return err
		}
		n, err := l.Get(tx, 2)
		if err != nil || n != 42 {
			t.Fatalf("lost transaction: %d, %v", n, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := lookupDB(t).WithTx(ctx, func(other context.Context) error {
		_, err := l.Get(other, 1)
		return err
	}); !errors.Is(err, ErrTransactionMismatch) {
		t.Fatalf("foreign transaction: %v", err)
	}
}

func TestLookupCancellation(t *testing.T) {
	d := lookupDB(t)
	ctx := t.Context()
	l, err := NewLookup[int](d, "select $1::int", pgx.RowTo[int], LookupConfig{Workers: 1, BatchSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = l.Get(c, 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// Force a pool wait, then verify an abandoned job cannot strand peers.
	for range 4 {
		lease, err := d.pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Release()
	}
	c, cancel = context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	if _, err = l.Get(c, 2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			if _, err := l.Get(ctx, i); !errors.Is(err, ErrLookupClosed) {
				t.Errorf("shutdown: %v", err)
			}
		})
	}
	l.Close()
	wg.Wait()
	if _, err := l.Get(ctx, 3); !errors.Is(err, ErrLookupClosed) {
		t.Fatal(err)
	}
}

func TestLookupCancelsAbandonedAcquire(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(lookupDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	// Hold the worker in Acquire until its context ends. Observe the start
	// explicitly so even a very slow test machine cannot skip this state.
	started := make(chan context.Context, 1)
	cfg.PrepareConn = func(ctx context.Context, _ *pgx.Conn) (bool, error) {
		started <- ctx
		<-ctx.Done()
		return true, ctx.Err()
	}
	ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	l, err := NewLookup[int](WrapPool(pool), "select $1::int", pgx.RowTo[int], LookupConfig{Workers: 1, Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	dropped := make(chan error, 1)
	go func() {
		_, err := l.Get(request, 1)
		dropped <- err
	}()
	select {
	case wait := <-started:
		cancel()
		if err := <-dropped; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		select {
		case <-wait.Done():
			if !errors.Is(wait.Err(), context.Canceled) {
				t.Fatalf("unexpected pool wait error: %v", wait.Err())
			}
		case <-ctx.Done():
			t.Fatal("worker still waiting for a connection after its last caller left")
		}
	case <-ctx.Done():
		t.Fatal("worker never reached pool acquisition")
	}
}

func TestLookupAbandonment(t *testing.T) {
	for _, acquired := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		wait := &lookupWait{cancel: cancel}
		wait.left.Store(2)
		var a, b lookupJob[int, int]
		a.wait.Store(wait)
		b.wait.Store(wait)
		a.abandon()
		a.abandon() // worker and caller can both observe the same cancellation
		if ctx.Err() != nil {
			t.Fatal("one cancellation invalidated a peer's wait")
		}
		if acquired {
			wait.left.Swap(-1)
		}
		b.abandon()
		if (ctx.Err() == nil) != acquired {
			t.Errorf("acquired=%v, context error=%v", acquired, ctx.Err())
		}
		cancel()
	}
}

func TestLookupRecovery(t *testing.T) {
	d := lookupDB(t)
	ctx := t.Context()
	l, err := NewLookup[int](d, "select $1::int", func(row pgx.CollectableRow) (int, error) {
		n, e := pgx.RowTo[int](row)
		if n == 42 {
			panic("decoder")
		}
		return n, e
	}, LookupConfig{Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := l.Get(ctx, 42); err == nil {
		t.Fatal("expected decoder failure")
	}
	if n, err := l.Get(ctx, 7); err != nil || n != 7 {
		t.Fatalf("after panic: %d %v", n, err)
	}
	// Simulate a server forgetting the statement while pgx still has
	// the local description. The first call fails, the next prepares again.
	one, err := Connect(ctx, Config{URL: lookupDSN(t), MaxConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer one.Close()
	q, err := NewLookup[int](one, "select $1::int", pgx.RowTo[int], LookupConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	if _, err := q.Get(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := one.pool.Exec(ctx, "DEALLOCATE ALL"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Get(ctx, 2); err == nil {
		t.Fatal("expected missing plan")
	}
	if got, err := q.Get(ctx, 3); err != nil || got != 3 {
		t.Fatalf("after plan loss: %d, %v", got, err)
	}
}

func TestInvalidPoolReadiness(t *testing.T) {
	for _, params := range []string{
		"pool_health_check_period=0s", "pool_health_check_period=-1s",
		"pool_min_conns=-1&pool_min_idle_conns=-1", "pool_max_conns=1&pool_min_idle_conns=2",
	} {
		url := "postgres://localhost/db?" + params
		if _, err := Connect(t.Context(), Config{URL: url}); err == nil || strings.HasPrefix(err.Error(), "db: ping") {
			t.Fatalf("invalid DSN settings %s must fail before connecting: %v", params, err)
		}
	}
	for _, cfg := range []Config{
		{MaxConns: 1, MinIdleConns: 2},
		{MaxConns: 1, MinConns: 2, WaitForMinConns: true},
		{MinIdleConns: -1},
		{MaxConnLifetimeJitter: -1},
		{HealthCheckPeriod: -1},
		{PingTimeout: -1},
	} {
		cfg.URL = "postgres://localhost/db"
		if d, err := Connect(t.Context(), cfg); err == nil {
			d.Close()
			t.Fatal("accepted invalid minimum or jitter")
		} else if !strings.HasPrefix(err.Error(), "db: minimum") && !strings.HasPrefix(err.Error(), "db: negative") {
			t.Fatalf("invalid settings should fail before connecting: %v", err)
		}
	}
}

func TestPoolReadiness(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	d, err := Connect(ctx, Config{
		URL: lookupDSN(t), MaxConns: 4, MinConns: 1, MinIdleConns: 3, WaitForMinConns: true,
		MaxConnLifetimeJitter: time.Minute, PingTimeout: 2 * time.Second, HealthCheckPeriod: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	p := d.Pool()
	if cfg := p.Config(); cfg.PingTimeout != 2*time.Second || cfg.HealthCheckPeriod != 30*time.Second {
		t.Fatalf("wrong ping timeout %v or health period %v", cfg.PingTimeout, cfg.HealthCheckPeriod)
	}
	if s := p.Stat(); s.IdleConns() < 3 || s.AcquiredConns() != 0 || p.Config().MaxConnLifetimeJitter != time.Minute {
		t.Fatalf("pool not ready: idle %d acquired %d jitter %v", s.IdleConns(), s.AcquiredConns(), p.Config().MaxConnLifetimeJitter)
	}
	held, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	short, stop := context.WithTimeout(ctx, 50*time.Millisecond)
	defer stop()
	if err := warmPool(short, p, 4); !errors.Is(err, context.DeadlineExceeded) || p.Stat().AcquiredConns() != 1 {
		t.Fatalf("warmup leaked leases or missed cancellation: %v, active %d", err, p.Stat().AcquiredConns())
	}
}
