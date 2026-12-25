package orm_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/orm"
)

func TestMigrationPreviewIsReadOnlyAndPrimaryOnly(t *testing.T) {
	for _, dialect := range []orm.Dialect{orm.PostgresDialect{}, orm.SQLiteDialect{}, orm.MySQLDialect{}} {
		t.Run(dialect.Name(), func(t *testing.T) {
			primary, replica := new(mockExecutor), new(mockExecutor)
			primary.onQueryRow = func(_ string, _ []any) orm.Row { return &memRow{vals: []any{int64(0)}} }
			engine := orm.New(primary, dialect, orm.WithReadReplicas(replica))
			migration := orm.Migration{Version: "001", Up: []string{"CREATE TABLE example (id INT)"}}
			m := orm.NewMigrator(engine, migration)
			if status, err := m.Status(t.Context()); err != nil || len(status) != 1 || status[0].State != "pending" {
				t.Fatalf("empty history %v, %v", status, err)
			}
			if pending, err := m.DryRun(t.Context()); err != nil || len(pending) != 1 {
				t.Fatalf("empty history %v, %v", pending, err)
			}
			primary.onQueryRow = nil
			primary.onQuery = func(_ string, _ []any) (orm.Rows, error) {
				return &memRows{data: [][]any{{"001", "initial", migration.Checksum(), time.Now()}}}, nil
			}
			if status, err := m.Status(t.Context()); err != nil || len(status) != 1 || status[0].State != "applied" {
				t.Fatalf("existing history %v, %v", status, err)
			}
			denied := errors.New("metadata permission denied")
			primary.onQueryRow = func(_ string, _ []any) orm.Row { return &memRow{err: denied} }
			if _, err := m.DryRun(t.Context()); !errors.Is(err, denied) {
				t.Fatalf("lost inspection error %v", err)
			}
			for _, call := range primary.calls {
				if !strings.HasPrefix(call.SQL, "SELECT ") {
					t.Fatalf("unexpected write: %+v", call)
				}
			}
			if len(replica.calls) != 0 {
				t.Fatalf("replica used for migration status: %v", replica.calls)
			}
		})
	}
}

func TestCustomMigrationLockCanCancel(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	mock := new(mockExecutor)
	mock.onExec = func(sql string, _ []any) (orm.ExecResult, error) {
		if sql == "apply" {
			close(entered)
			<-release
		}
		return orm.ExecResult{}, nil
	}
	engine := orm.New(mock, orm.PostgresDialect{})
	m := orm.NewMigrator(engine, orm.Migration{Version: "001", Up: []string{"apply"}})
	done := make(chan error, 1)
	go func() {
		_, err := m.Up(t.Context())
		done <- err
	}()
	<-entered
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := orm.NewMigrator(engine).Rollback(ctx, 1)
	close(release)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("waiting rollback: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := orm.NewMigrator(engine).Up(t.Context()); err != nil {
		t.Fatal(err)
	}
}
