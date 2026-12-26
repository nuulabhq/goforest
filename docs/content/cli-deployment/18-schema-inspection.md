# Build on an existing database

Import a customer database, review its relationships and add one nullable column. Use the live schema to check for drift, then rehearse the migration and rollback on a disposable copy.

## Inspect a working shop

Install the [v0.7.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli). This walkthrough uses the SQLite shell and a new project directory. The shop already has two tables and one order before Forest sees it.

```bash
mkdir shop-import
cd shop-import
export DATABASE_URL="$PWD/shop.sqlite"
sqlite3 "$DATABASE_URL" <<'SQL'
PRAGMA foreign_keys = ON;
CREATE TABLE customers (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  email TEXT NOT NULL UNIQUE
);
CREATE TABLE orders (
  id INTEGER PRIMARY KEY,
  customer_id INTEGER NOT NULL REFERENCES customers(id),
  total DECIMAL(12,2) NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending'
);
CREATE INDEX orders_by_customer ON orders(customer_id);
INSERT INTO customers VALUES (1, 'Sam', 'sam@example.test');
INSERT INTO orders (id, customer_id, total) VALUES (1, 1, 24.95);
SQL
forest schema inspect --dialect sqlite
```

Look for `Customer` and `Order`, the unique email key, the order index and the `customer_id` foreign key. The catalog shows the default for `status`. Sam's name, address and order total stay in the database. Inspect reads metadata only. Review output before sharing it because identifiers and literal defaults can still reveal business information.

### Inspect another environment

For a named connection, provide `FOREST_PRODUCTION_URL` and `FOREST_PRODUCTION_DIALECT` through your environment or secret manager. Use an account with read-only metadata access. Keep the local `DATABASE_URL` pointed at your disposable copy.

```bash
forest schema inspect --database production
```

| Dialect | Connection value | Catalog scope |
| --- | --- | --- |
| `sqlite` | Existing file path | Ordinary tables in the main database |
| `postgres` | PostgreSQL connection URL | Tables in `current_schema()`, including partitioned parents |
| `mysql` | Go MySQL driver DSN such as `ranger@tcp(localhost:3306)/shop` | Base tables in the selected database |

Inspection skips views and Forest's migration history. PostgreSQL users should check the search path if a schema looks empty. Use a separate inspection for each database or schema.

## Save and review the baseline

```bash
forest schema pull --dialect sqlite
forest schema visualize --plan forest.yaml
forest schema lint --plan forest.yaml
forest schema diff --dialect sqlite --plan forest.yaml
```

The pull saves an editable `forest.yaml` and a snapshot in `forest/schema.base.json`. Keep the snapshot with the project. It tells the first build which objects already exist. Subsequent builds compare the plan with `forest/blueprint.lock.json`. A live diff compares the selected database with the plan, so it can also reveal changes made outside Forest.

On the first diff, expect no statements. The diagram should show one customer with many orders. Lint can flag private models. Imported tables start with no API grants. Grant only the fields and operations a particular caller needs.

### Check what Forest inferred

- A single-column foreign key creates a `belongsTo` relation. The inverse is `hasMany`, or `hasOne` when the referencing column is unique.
- A two-column join with two foreign keys to distinct primary keys and a unique pair can supply a `manyToMany` shortcut. A membership with a role or an activation date remains an explicit model.
- Composite keys retain their ordered columns. A composite foreign key stays in the physical schema without a single-column shortcut. A table without a primary key needs a stable key before you expose it.
- The portable field type drives generation. `sql_type` records the native type for review. Inspect warnings for unsupported types, generated expressions, cross-schema references, unusual indexes and omitted defaults. Review native checks, triggers, grants, collations and partition rules separately. Keep a native backup for restoration.

Keep SQL quotes inside YAML defaults. For example, `default: "'pending'"` represents a string literal, while `default: CURRENT_TIMESTAMP` represents a database timestamp. The generator accepts a narrow set of literals and time keywords. Custom SQL functions need a reviewed migration. PostgreSQL and MySQL expose native enum choices. On SQLite, Forest recognizes the inline enum checks its generator emits.

## Add one column

In `forest.yaml`, add this entry inside `models.Order.fields`. Keep all existing columns and keys.

```yaml
delivery_note:
  type: text
  nullable: true
```

Run the live diff again, then preview and verify the generated project.

```bash
forest schema diff --dialect sqlite
forest build --dry-run
forest build --verify
```

Review `forest/migrations/000001.sql`. The forward statement should be `ALTER TABLE "orders" ADD COLUMN "delivery_note" TEXT`. The reverse statement drops only that column. If the preview creates either original table, stop and check the baseline and selected database.

A required column without a default needs a backfill plan. Add it as nullable, populate existing rows in a reviewed data migration and verify them before enforcing the final constraint. Forest blocks table and column removals, primary key changes and other rewrites that need manual review. A blocked diff withholds the entire SQL batch.

## Rehearse the change and recovery

Use the generated runner and the same local `DATABASE_URL`. It reads the SQL embedded in the generated application. Keep the review files, generated source and lock together in version control. A build or HTTP server startup never applies migrations.

```bash
go run ./cmd/forestmigrate status
go run ./cmd/forestmigrate dry-run
go run ./cmd/forestmigrate up --confirm
go run ./cmd/forestmigrate status
sqlite3 "$DATABASE_URL" 'SELECT id, status, delivery_note IS NULL FROM orders'
```

The status moves from `000001  pending` to `000001  applied`. SQLite prints `1|pending|1`. The original order remains, and its new field is null. Repeating the confirmed apply reports no changes.

Rollback reverts one applied version. Dropping the column discards every note written since the migration. On this disposable copy, test the reverse path before anyone writes notes.

```bash
go run ./cmd/forestmigrate rollback --confirm
go run ./cmd/forestmigrate status
sqlite3 "$DATABASE_URL" 'SELECT id, status FROM orders'
```

Expect `000001  pending` again and `1|pending`. An application built for the new column needs the forward migration before serving traffic.

### If a migration fails

The runner locks writes and records both directions in a checksum in `forest_blueprint_migrations`. An unknown version, a gap or a changed statement blocks further writes. Restore the matching release and compare its history with the live database. Add a new correction after reconciling the histories. Deleting checksum records can cause a migration to run twice.

SQLite and PostgreSQL wrap the batch in a transaction. MySQL can commit individual DDL statements before recording the version. After a MySQL failure, inspect the live schema and migration history before retrying. Reconcile any partial changes on a copy and restore a verified backup if needed.

## Generate an API directly

For an existing database that already has the desired schema, start in a separate empty project with `DATABASE_URL` pointing at the shop file. This alternative imports the schema and grants an `admin` role read access to selected columns. It grants no writes.

```bash
forest generate api --from database --dialect sqlite --rest --graphql \
  --read 'Customer:admin:id,name,email' \
  --read 'Order:admin:id,customer_id,total,status' \
  --verify
```

Continue with [Run and customize a generated application](/docs/cli-deployment/generated-apps) to configure a local identity and query related records. Skip the fresh-database seed step when using the populated shop.
