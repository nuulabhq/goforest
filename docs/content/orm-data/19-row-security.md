# Use PostgreSQL row security

Declare a tenant policy, review the SQL it generates and pass an authenticated tenant into every query in a transaction.

## Separate the database policy from request state

Two park operators use the same `reports` table. An application guard determines which operator the caller represents. A database policy checks that the rows an operation reads or writes belong to that operator. The link between those decisions is a transaction-local setting called `app.tenant_id`.

There are two steps. First install the policy in a reviewed migration. Then set the current tenant for the transaction that uses it. Calling [WithRLS](/reference/orm#Engine.WithRLS) does not install a policy. Defining a Go method alone cannot change an existing table.

## Declare a policy and a tenant operation

The following model uses a text identifier. The policy names an application role called `forest_reader`. Create and grant that role through your normal database provisioning process before applying the policy. Use a separate role for schema changes.

```go
package example

import (
	"context"
	"errors"
	"strings"

	"github.com/nuulabhq/goforest/orm"
)

type Report struct {
	orm.Model
	TenantID string `orm:"notNull,index" validate:"required"`
	Title    string `orm:"notNull"`
}

func (Report) RLSPolicies() []orm.RLSPolicy {
	const sameTenant = "tenant_id = NULLIF(current_setting('app.tenant_id', true), '')"
	return []orm.RLSPolicy{{
		Name:      "reports_for_tenant",
		Roles:     []string{"forest_reader"},
		Command:   orm.RLSAll,
		Using:     sameTenant,
		WithCheck: sameTenant,
	}}
}

func PolicyStatements() []string {
	return orm.GenerateRLSDDL(orm.PostgresDialect{}, "reports", Report{}.RLSPolicies())
}

func TenantReports(ctx context.Context, engine *orm.Engine, tenant string) ([]Report, error) {
	if engine.Dialect().Name() != "postgres" {
		return nil, errors.New("reports require PostgreSQL")
	}
	tenant = strings.TrimSpace(tenant)
	if tenant == "" {
		return nil, errors.New("missing tenant")
	}
	var rows []Report
	err := engine.WithRLS(ctx, map[string]string{"app.tenant_id": tenant}, func(tx context.Context) error {
		var err error
		rows, err = orm.Query[Report](engine).WhereEq("tenant_id", tenant).
			OrderBy("id", orm.Desc).Limit(25).All(tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}
```

The explicit predicate expresses the business query. The database policy is a second check. `Using` restricts existing rows. `WithCheck` restricts proposed row values when the operation permits writes. The policy does not grant table privileges. For a read-only application role, grant just the needed reads. A writer using another role needs its own policy coverage and privileges.

## Review the generated statements

```go
for _, statement := range PolicyStatements() {
    fmt.Println(statement)
}
```

Expect three statements. Forest enables row-level security, drops the named policy if present and creates the replacement. The default policy mode is permissive. `Restrictive: true` changes the emitted mode. Review other policies on the table as part of the same migration. The expression strings are literal SQL, so keep them in source code. [GenerateRLSDDL](/reference/orm#GenerateRLSDDL) returns no statements for a dialect whose name differs from `postgres`.

Inside `WithRLS`, Forest sorts the setting names and calls `SELECT set_config($1, $2, true)` for each name and value. It then invokes the callback with the transaction context. Pass that derived context to every repository. Bind a tenant selected by the authenticated application's membership checks. A request query parameter by itself cannot establish membership.

## Verify isolation using the application role

Create two test tenants and a single report for each. Use a restricted database role that actually exercises the policy. The table owner or a role with elevated privileges can give misleading results.

1. Call `TenantReports` once for each tenant. Confirm each list contains its own report only.
2. In a separate integration test, query the table inside `WithRLS` without the explicit tenant filter. This verifies the policy independently of the application predicate.
3. Run that same unfiltered read on a reused connection after the transaction ends. Confirm the previous tenant's setting grants no access.
4. If writes are permitted, try inserting a row for a different test tenant inside the transaction and expect rejection.

Keep one tenant per outer transaction. A nested [savepoint](/docs/orm-data/transactions) is part of the same transaction, so releasing a savepoint can leave the setting active for subsequent outer work. Avoid sharing cached responses across tenants. Forest v0.7.0 bypasses the ORM query cache inside transactions. On v0.6.1 omit `Cache` explicitly. A cache hit could return data without consulting PostgreSQL at all.

```bash
go test ./orm -run TestORMDeclarativeRLSDDLAndWithRLS -v
```

The package test covers SQL and transaction behavior. The role-based checks above belong in a deployment test against your own database grants and migrations.
