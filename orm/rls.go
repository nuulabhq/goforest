package orm

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// RLSCommand selects the SQL command(s) governed by a PostgreSQL Row-Level Security policy.
type RLSCommand string

const (
	RLSAll    RLSCommand = "ALL"
	RLSSelect RLSCommand = "SELECT"
	RLSInsert RLSCommand = "INSERT"
	RLSUpdate RLSCommand = "UPDATE"
	RLSDelete RLSCommand = "DELETE"
)

// RLSPolicy declares a PostgreSQL Row-Level Security policy right on a Go model
// (Prisma ORM 8 @@rls / policy_select equivalent).
type RLSPolicy struct {
	Name        string     `json:"name"`
	Command     RLSCommand `json:"command"`               // ALL, SELECT, INSERT, UPDATE, DELETE
	Roles       []string   `json:"roles,omitempty"`       // optional Postgres roles (defaults to PUBLIC)
	Using       string     `json:"using,omitempty"`       // USING (...) expression
	WithCheck   string     `json:"with_check,omitempty"`  // WITH CHECK (...) expression
	Restrictive bool       `json:"restrictive,omitempty"` // AS RESTRICTIVE instead of AS PERMISSIVE
}

// RLSProvider may be implemented by any entity struct to declare PostgreSQL RLS policies
// emitted automatically by GenerateDDL, AutoMigrate, and DataContract exports.
type RLSProvider interface {
	RLSPolicies() []RLSPolicy
}

// GenerateRLSDDL renders PostgreSQL ENABLE ROW LEVEL SECURITY and CREATE POLICY
// statements for a table's policies.
func GenerateRLSDDL(d Dialect, table string, policies []RLSPolicy) []string {
	if len(policies) == 0 || d.Name() != "postgres" {
		return nil
	}
	tbl := d.QuoteIdent(table)
	stmts := []string{
		fmt.Sprintf("ALTER TABLE %s ENABLE ROW LEVEL SECURITY", tbl),
	}
	for _, p := range policies {
		cmd := p.Command
		if cmd == "" {
			cmd = RLSAll
		}
		mode := "PERMISSIVE"
		if p.Restrictive {
			mode = "RESTRICTIVE"
		}
		var b strings.Builder
		fmt.Fprintf(&b, "CREATE POLICY %s ON %s AS %s FOR %s", d.QuoteIdent(p.Name), tbl, mode, cmd)
		if len(p.Roles) > 0 {
			quotedRoles := make([]string, len(p.Roles))
			for i, r := range p.Roles {
				quotedRoles[i] = d.QuoteIdent(r)
			}
			b.WriteString(" TO ")
			b.WriteString(strings.Join(quotedRoles, ", "))
		}
		if strings.TrimSpace(p.Using) != "" {
			b.WriteString(" USING (")
			b.WriteString(strings.TrimSpace(p.Using))
			b.WriteByte(')')
		}
		if strings.TrimSpace(p.WithCheck) != "" {
			b.WriteString(" WITH CHECK (")
			b.WriteString(strings.TrimSpace(p.WithCheck))
			b.WriteByte(')')
		}
		stmts = append(stmts,
			fmt.Sprintf("DROP POLICY IF EXISTS %s ON %s", d.QuoteIdent(p.Name), tbl),
			b.String(),
		)
	}
	return stmts
}

// WithRLS executes fn inside a transaction after applying transaction-local PostgreSQL
// session settings via parameterized `SELECT set_config($1, $2, true)` (equivalent to SET LOCAL),
// ensuring strict multi-tenant RLS isolation with zero SQL-injection risk.
//
// Example:
//
//	err := engine.WithRLS(ctx, map[string]string{"app.tenant_id": tenantID}, func(txCtx context.Context) error {
//	    docs, err := docRepo.FindAll(txCtx)
//	    ...
//	})
func (e *Engine) WithRLS(ctx context.Context, settings map[string]string, fn func(ctx context.Context) error) error {
	return e.Transaction(ctx, func(txCtx context.Context) error {
		if len(settings) > 0 {
			keys := make([]string, 0, len(settings))
			for k := range settings {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				sql := fmt.Sprintf("SELECT set_config(%s, %s, true)", e.dialect.Placeholder(1), e.dialect.Placeholder(2))
				if _, err := e.execSQL(txCtx, "rls", "rls", sql, k, settings[k]); err != nil {
					return fmt.Errorf("orm: set RLS config %q: %w", k, err)
				}
			}
		}
		return fn(txCtx)
	})
}
