package orm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"
)

var (
	// ErrBudgetExceeded is matched via errors.Is for any runtime query budget violation.
	ErrBudgetExceeded = errors.New("orm: query budget exceeded")
	// ErrLintViolation is matched via errors.Is for any SQL safety lint violation.
	ErrLintViolation = errors.New("orm: query lint violation")
)

// GuardrailError describes a Prisma 8-style runtime query budget or lint violation.
type GuardrailError struct {
	Code    string // e.g. "BUDGET.TIME_EXCEEDED", "BUDGET.MAX_QUERIES", "LINT.UNBOUNDED_SELECT"
	Message string
	Table   string
	SQL     string
	kind    error
}

func (e *GuardrailError) Error() string {
	return fmt.Sprintf("orm [%s]: %s (table=%s)", e.Code, e.Message, e.Table)
}

func (e *GuardrailError) Unwrap() error { return e.kind }

type queryBudgetCounterKey struct{}

// QueryBudgetTracker counts SQL queries executed within a single request/context
// (ideal for catching N+1 query explosions in HTTP handlers or GraphQL resolvers).
type QueryBudgetTracker struct {
	count atomic.Int64
}

// Count returns the number of SQL queries executed under this tracker so far.
func (t *QueryBudgetTracker) Count() int64 { return t.count.Load() }

// WithQueryBudget attaches a per-request QueryBudgetTracker to ctx.
func WithQueryBudget(ctx context.Context) (context.Context, *QueryBudgetTracker) {
	tr := &QueryBudgetTracker{}
	return context.WithValue(ctx, queryBudgetCounterKey{}, tr), tr
}

// QueryBudgetStats returns the active QueryBudgetTracker from ctx, or nil if not attached.
func QueryBudgetStats(ctx context.Context) *QueryBudgetTracker {
	if tr, ok := ctx.Value(queryBudgetCounterKey{}).(*QueryBudgetTracker); ok {
		return tr
	}
	return nil
}

// BudgetConfig configures BudgetMiddleware (Prisma 8 runtime query budgets).
type BudgetConfig struct {
	// MaxDuration flags queries taking longer than MaxDuration (BUDGET.TIME_EXCEEDED).
	MaxDuration time.Duration
	// CancelOnTimeout wraps ctx with context.WithTimeout(ctx, MaxDuration) before running the query.
	CancelOnTimeout bool
	// MaxQueriesPerContext caps total queries allowed within a WithQueryBudget(ctx) scope (BUDGET.MAX_QUERIES).
	MaxQueriesPerContext int
	// Strict returns a *GuardrailError when a budget is violated; when false, logs/invokes OnViolation only.
	Strict bool
	// Logger receives warning logs when Strict is false (defaults to slog.Default()).
	Logger *slog.Logger
	// OnViolation is an optional callback invoked for every violation (metrics/alerting/testing).
	OnViolation func(GuardrailError)
}

// BudgetMiddleware enforces latency and per-context query count budgets across all ORM queries.
func BudgetMiddleware(cfg BudgetConfig) QueryMiddleware {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return func(ctx context.Context, evt QueryEvent, next func(context.Context) error) error {
		// 1. Per-context query count budget (N+1 guard)
		if cfg.MaxQueriesPerContext > 0 {
			if tr := QueryBudgetStats(ctx); tr != nil {
				n := tr.count.Add(1)
				if int(n) > cfg.MaxQueriesPerContext {
					gErr := GuardrailError{
						Code:    "BUDGET.MAX_QUERIES",
						Message: fmt.Sprintf("query count %d exceeds budget of %d per context", n, cfg.MaxQueriesPerContext),
						Table:   evt.Table,
						SQL:     evt.SQL,
						kind:    ErrBudgetExceeded,
					}
					if cfg.OnViolation != nil {
						cfg.OnViolation(gErr)
					}
					if cfg.Strict {
						return &gErr
					}
					logger.Warn(gErr.Error(), "code", gErr.Code, "table", evt.Table, "count", n)
				}
			}
		}

		// 2. Query duration budget
		execCtx := ctx
		var cancel context.CancelFunc
		if cfg.MaxDuration > 0 && cfg.CancelOnTimeout {
			execCtx, cancel = context.WithTimeout(ctx, cfg.MaxDuration)
			defer cancel()
		}

		start := time.Now()
		err := next(execCtx)
		dur := time.Since(start)

		if cfg.MaxDuration > 0 && dur > cfg.MaxDuration {
			gErr := GuardrailError{
				Code:    "BUDGET.TIME_EXCEEDED",
				Message: fmt.Sprintf("query took %s, exceeding budget %s", dur.Round(time.Millisecond), cfg.MaxDuration),
				Table:   evt.Table,
				SQL:     evt.SQL,
				kind:    ErrBudgetExceeded,
			}
			if cfg.OnViolation != nil {
				cfg.OnViolation(gErr)
			}
			if cfg.Strict {
				return &gErr
			}
			logger.Warn(gErr.Error(), "code", gErr.Code, "table", evt.Table, "duration_ms", dur.Milliseconds())
		}
		return err
	}
}

// LintConfig configures LintMiddleware (Prisma 8 SQL safety lints).
type LintConfig struct {
	// DisallowUnboundedSelect flags SELECT queries missing a LIMIT clause (excluding COUNT/EXPLAIN/system tables).
	DisallowUnboundedSelect bool
	// DisallowUnscopedWrite flags UPDATE or DELETE queries missing a WHERE clause.
	DisallowUnscopedWrite bool
	// DisallowSelectStar flags queries containing "SELECT *".
	DisallowSelectStar bool
	// Strict rejects offending queries before hitting the database; when false, logs/invokes OnViolation only.
	Strict bool
	// Logger receives warning logs when Strict is false.
	Logger *slog.Logger
	// OnViolation is an optional callback invoked for every lint violation.
	OnViolation func(GuardrailError)
}

// LintMiddleware inspects SQL statements before execution to catch dangerous patterns
// (unbounded SELECTs, unscoped UPDATE/DELETE writes, SELECT *).
func LintMiddleware(cfg LintConfig) QueryMiddleware {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return func(ctx context.Context, evt QueryEvent, next func(context.Context) error) error {
		upper := strings.ToUpper(strings.TrimSpace(evt.SQL))
		if upper == "" || strings.HasPrefix(upper, "EXPLAIN") || strings.HasPrefix(upper, "CREATE") ||
			strings.HasPrefix(upper, "ALTER") || strings.HasPrefix(upper, "DROP") ||
			strings.HasPrefix(upper, "PRAGMA") || evt.Operation == "migrate" || evt.Operation == "verify" || evt.Operation == "rls" {
			return next(ctx)
		}

		report := func(code, msg string) error {
			gErr := GuardrailError{
				Code:    code,
				Message: msg,
				Table:   evt.Table,
				SQL:     evt.SQL,
				kind:    ErrLintViolation,
			}
			if cfg.OnViolation != nil {
				cfg.OnViolation(gErr)
			}
			if cfg.Strict {
				return &gErr
			}
			logger.Warn(gErr.Error(), "code", code, "table", evt.Table)
			return nil
		}

		if cfg.DisallowSelectStar && strings.Contains(upper, "SELECT *") && !strings.Contains(upper, "COUNT(*)") {
			if err := report("LINT.SELECT_STAR", "avoid SELECT *; specify explicit columns"); err != nil {
				return err
			}
		}

		if cfg.DisallowUnboundedSelect && strings.HasPrefix(upper, "SELECT ") &&
			evt.Operation != "ping" &&
			!strings.HasPrefix(evt.Operation, "preload") &&
			!strings.Contains(upper, "COUNT(") &&
			!strings.Contains(upper, "INFORMATION_SCHEMA") &&
			!strings.Contains(upper, "SQLITE_MASTER") &&
			!strings.Contains(upper, "SET_CONFIG(") &&
			!strings.Contains(upper, " LIMIT ") {
			if err := report("LINT.UNBOUNDED_SELECT", "SELECT query has no LIMIT clause"); err != nil {
				return err
			}
		}

		if cfg.DisallowUnscopedWrite && (strings.HasPrefix(upper, "UPDATE ") || strings.HasPrefix(upper, "DELETE ")) &&
			!strings.Contains(upper, " WHERE ") {
			if err := report("LINT.UNSCOPED_WRITE", "UPDATE/DELETE query has no WHERE clause"); err != nil {
				return err
			}
		}

		return next(ctx)
	}
}
