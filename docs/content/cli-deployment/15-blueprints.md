# Build an application from a blueprint

Use a blueprint when several tables, API routes and tests need to change together. Forest reads one versioned YAML or JSON document. The CLI and MCP server use the same Go code to validate it, calculate changes and generate files.

Install the [v0.7.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli) with Go 1.26 or later. Start outside the Forest repository in a POSIX shell.

```bash
mkdir shop
cd shop
forest plan "Build a multi-tenant ecommerce platform with customers, products, inventory, orders, discounts and payments" \
  --dialect sqlite --rest --graphql \
  --read Customer:admin:id,name,email --write Customer:admin:name,email \
  --read Order:admin:id,customer_id,total,status --write Order:admin:customer_id,total,status
forest plan show
```

The first command in the shop creates `forest.yaml`. Expect seven models including `OrderItem`, which connects orders and products. Every model has a tenant column. Only customers and orders have grants. Review the generated fields and the meaning of each relationship before building. A payment record stores a reference and state. Charging a card still requires application code and a payment provider.

For a guided start, run `forest plan` without arguments. Enter the description, select the database, choose whether records belong to a tenant and choose REST, GraphQL or both. Confirm the save after reviewing the inferred names. In scripts use a task argument and `--dry-run` to see the complete proposal without saving.

## Choose the source of truth

| Starting point | First step | What Forest reads |
| --- | --- | --- |
| New application | `forest plan "Build projects with tasks and users"` | Local recipes for commerce, subscriptions, projects, tasks and posts |
| Existing domain model | `forest plan "Add invoices" --orm-context` | Names and supported types from tagged Go structs, without executing application code |
| Existing database | [Pull a schema](/docs/cli-deployment/schema-inspection) | Catalog metadata and foreign keys from SQLite, PostgreSQL or MySQL |
| Custom domain | Author `forest.yaml` or [submit a document through MCP](/docs/cli-deployment/blueprint-agents) | Your chosen columns, keys, relations, roles and fields |
| Connected model | `forest plan "Track authors, books and library loans" --ai openai` | A single provider proposal checked against the same schema rules |

Local planning recognizes a limited vocabulary. Read the model list to catch ignored terms. An unrecognized request with no inferred models returns an error. ORM context recognizes conventional foreign keys and supported tags. It skips tests, generated files, nested modules and credential fields. Use a database pull to preserve actual table names, defaults and constraints.

### Write a small plan by hand

For a separate example, create an empty directory and save this as `forest.yaml`. The compact form accepts scalar field types and relationship expressions.

```yaml
version: 1
name: shop
database: sqlite
rest: true
graphql: true
models:
  Customer:
    fields:
      name: string
      email: { type: string, unique: true }
    relations:
      orders: hasMany(Order)
    policy:
      read: [admin]
      fields: [id, name, email]
  Order:
    fields:
      total: decimal(12,2)
      status: enum(pending,paid,shipped)
    relations:
      customer: belongsTo(Customer)
    policy:
      read: [admin]
      fields: [id, customer_id, total, status]
```

Without an explicit table name, Forest supplies a plural snake_case table and an auto-incrementing `id`. The two relationship declarations describe the same foreign key. The blueprint records it once on `orders.customer_id`. The inverse of a unique reference is `hasOne`. Use `manyToMany(Tag)` for a simple join and an explicit join model when membership carries extra fields. With explicit physical tables, declare the primary key yourself. A table with no key stays out of the API.

Use `forest schema visualize` to print the actual Mermaid diagram. The short plan produces this relationship.

```mermaid
erDiagram
    Customer ||--o{ Order : "customer_id"
    Customer {
        bigint id PK
        string name
        string email UK
    }
    Order {
        bigint id PK
        bigint customer_id FK
        decimal total
        enum status
    }
```

For a full example with two tenants, authenticated writes and nested queries, follow [Serve a relational API](/docs/cli-deployment/generated-apis).

## Review and build the shop

Return to the seven-model shop for this sequence.

```bash
forest schema lint
forest plan validate
forest plan diff
forest build --dry-run --all
forest build --all --verify
forest build status
```

The preview lists affected paths, the number of readable and writable models, and the migration SQL. `--verify` runs Go tests, which can execute project code and update module files. Use it only in trusted projects. The v0.7.0 CLI pins the matching Forest release in a new module. For local development against another revision, pass `--forest-dir /path/to/goforest` to the preview and build. That adds a machine-specific `replace` directive to `go.mod`.

After a successful build, status should show zero new statements and no file changes. Read `forest/migrations/000001.sql` before applying it to a new development database. Set a development-only bearer token in `FOREST_API_TOKEN` before starting the service.

```bash
export DATABASE_URL="$PWD/shop.sqlite"
go run ./cmd/forestmigrate dry-run
go run ./cmd/forestmigrate up --confirm
export FOREST_TENANT_ID=shop-a
go run ./cmd/forestapp
```

In another terminal with the same token, try `curl -H "Authorization: Bearer $FOREST_API_TOKEN" http://127.0.0.1:8080/api/customers`. The fresh database has no customers. Without the token the call should be denied. The generated single-service credential is a development starting point. Replace the authentication hook with verified user identity and tenant membership before opening the service to customers.

### Generate only the extras you need

The default build includes typed ORM models, a server, the authentication hook, a migration runner and the selected API contracts. REST writes `forest/openapi.json`. GraphQL writes `forest/schema.graphql`. `forest build --all` includes the default extras and TypeScript contract. Use [`forest generate sdk --all`](/docs/sdks/universal-sdk) to add Swift, Kotlin and Dart as well. Choose a subset with `--include tests,policies,sdk` or add them later.

```bash
forest generate api --rest --graphql
forest generate sdk
forest generate admin
forest generate policies
forest generate events
forest generate tests
forest generate factories
forest generate seed
```

Each command updates the shared build and remembers previous extras. Use `--dry-run` on any of them. See [Run and customize a generated application](/docs/cli-deployment/generated-apps) for the editor, hooks, SDK, seed and test workflow.

## Extend an existing plan

Stop the server and preview the new proposal. Inspect `proposal.json` and check its `proposal`, `plan` and `base_revision`. Copy the `digest` from the reviewed output. Use that value at the prompt, even if another process supplied the file.

```bash
forest plan "Add multiple warehouses and inventory transfers" --dry-run --json > proposal.json
cat proposal.json
read -rp 'Approved digest ' digest
forest plan apply --digest "$digest" < proposal.json
forest plan show
forest plan diff
forest build --all --verify --repair
go run ./cmd/forestmigrate dry-run
```

`forest plan show` displays the saved plan. Before `apply` it still shows your original models. Applying a reviewed proposal uses the exact schema you approved. If the proposal or saved base changes, review a fresh preview. Running the planning prompt again with `--save` can produce a different result, especially with a connected model.

The commerce plan now includes `Warehouse` and `InventoryTransfer`. The transfer has two warehouse references, one for the source and one for the destination. The new inventory reference is nullable so existing rows can be backfilled. The second migration leaves the first one intact. Apply it separately after reviewing how existing inventory should be assigned. Write business rules such as preventing negative stock in your application.

### Recover from a conflict

- Keep your reviewable plan, `forest/blueprint.lock.json`, the generated migration runner and SQL history together in version control. Keep credentials in the environment.
- Put custom logic in `internal/foresthooks` or separate packages. Forest preserves those hooks. It blocks builds that would replace hand-edited generated files. Move the changes into your own code and restore the reviewed generated version.
- `forest build repair` restores missing generated output from an unchanged plan, runs `go mod tidy` and verifies the app. `--verify --repair` on a build allows a single repair and retest after verification fails. It cannot resolve a business logic failure or rewrite your code.
- A drop, rename or required addition without a safe migration blocks automatic generation. Review the database impact and plan a backfill. See [Inspect a schema and review migrations](/docs/cli-deployment/schema-inspection) before proceeding.

Export the normalized plan for review with `forest blueprint export --format json`. Read it again using `--plan shop.json` if you saved that output to `shop.json`. Avoid redirecting into your input file because the shell truncates it before the CLI starts.
