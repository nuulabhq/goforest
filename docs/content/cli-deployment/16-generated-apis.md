# Serve a relational API with REST and GraphQL

Create a customer and an order over HTTP. Read them together with GraphQL, then check that a caller from another shop cannot see the order. Both endpoints use the same SQL tables, tenant checks and field permissions.

To continue through sign-in, the TypeScript client and deployment, follow [the complete shop tutorial](/docs/learn/shop) with this same blueprint.

## Define the shop

Install the [v0.7.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli). Start in an empty application directory outside the framework checkout. Save this as `forest.yaml`.

```yaml
version: 1
name: shop
database: sqlite
rest: true
graphql: true
models:
  Customer:
    tenant: tenant_id
    fields:
      tenant_id: string
      name: string
      email: string
    relations:
      orders: hasMany(Order)
    policy:
      read: [admin, support]
      fields: [id, name, email]
      write: [admin]
      writable: [name, email]
  Order:
    tenant: tenant_id
    fields:
      tenant_id: string
      total: decimal(12,2)
      status: enum(pending,paid,shipped)
    relations:
      customer: belongsTo(Customer)
    indexes:
      - name: orders_by_customer
        fields: [customer_id, tenant_id, id]
    policy:
      read: [admin]
      fields: [id, customer_id, total, status]
      write: [admin]
      writable: [customer_id, total, status]
```

Forest supplies integer identity keys and resolves the two relation declarations to the same `orders.customer_id` foreign key. An admin can read and write both models. Support can look up a customer. Following `orders` also requires read access to `Order`, so support receives HTTP 403 there.

### Decide which fields to expose

| Declaration | Effect |
| --- | --- |
| No read policy | The model has no collection, item or GraphQL operations. A relationship to that model is omitted. |
| `read` and `fields` | A matching role can read, sort and filter the listed fields. Use `public` only for genuinely public, unscoped data. |
| `write` and `writable` | A matching reader can update the listed fields and delete records. Creation also requires a key Forest can assign and a value source for each required field. |
| `tenant: tenant_id` | Forest takes the tenant from the authenticated principal, sets it on insert and scopes reads, updates, deletes and relation queries. |
| `sensitive: true` on a field | Forest rejects a policy that includes the field. Common credential names such as `password_hash` are recognized automatically. |

A writer must have read access. Primary keys, generated columns and the tenant column cannot be writable. A table imported without a primary key stays private. Keep database privileges narrow and review existing triggers and cascading constraints before enabling writes.

## Build and migrate

Run the following commands from the shop directory. Check the preview before generating any files.

```bash
forest build --plan forest.yaml --include tests --dry-run
forest build --plan forest.yaml --include tests --verify
go mod tidy
export DATABASE_URL="$PWD/shop.db"
go run ./cmd/forestmigrate dry-run
go run ./cmd/forestmigrate up --confirm
```

`--include tests` adds executable checks for the generated code. If verification reports that the project compiled without passing tests, check which tests exist and whether any were skipped. Compilation alone cannot prove tenant isolation.

Inspect `forest/openapi.json` for the HTTP contract, `forest/schema.graphql` for query and mutation types, and `forest/schema.mmd` for the relationship diagram. Starting the server leaves migrations untouched.

## Start a local session

For this exercise, choose a temporary bearer token. Enter it at the hidden prompt in both terminals. The generated service account takes its roles and tenant from the server environment.

```bash
read -rs FOREST_API_TOKEN
export FOREST_API_TOKEN
export FOREST_API_ROLES=admin
export FOREST_TENANT_ID=north
go run ./cmd/forestapp
```

In a second terminal, enter the same token. The first request deliberately omits it.

```bash
read -rs FOREST_API_TOKEN
base=http://127.0.0.1:8080
auth="Authorization: Bearer $FOREST_API_TOKEN"
curl -i "$base/api/customers"
curl -i "$base/api/customers" -H "$auth" -H 'Content-Type: application/json' \
  -d '{"name":"Ada","email":"ada@example.org"}'
```

Expect HTTP 401 followed by HTTP 201. On a fresh database the customer has ID 1. Use the returned ID in the next commands if your database already has data.

## Add an order and follow the relationship

```bash
curl -i "$base/api/orders" -H "$auth" -H 'Content-Type: application/json' \
  -d '{"customer_id":1,"total":"19.95","status":"pending"}'
curl -g "$base/api/customers/1/orders?filter[status]=pending&sort=-id&limit=5" -H "$auth"
```

The second response is a page scoped to the customer. The minus sign requests descending order. Each list uses the primary key as a tie breaker.

```json
{
  "items": [{"id": 1, "customer_id": 1, "status": "pending", "total": "19.95"}],
  "limit": 5,
  "offset": 0,
  "has_more": false
}
```

Collections default to 20 rows. Set `limit` between 1 and 100 and `offset` between 0 and 1,000,000. When `has_more` is true, advance the offset by the page size. A list can change between requests, so offset pagination can skip or repeat records during concurrent inserts.

| Request | Result |
| --- | --- |
| `GET /api/orders/1/customer` | One customer object, or HTTP 404 when absent |
| `GET /api/customers/1/orders` | A page of orders |
| `PATCH /api/orders/1` with `{"status":"paid"}` | The updated order |
| `DELETE /api/orders/1` | HTTP 204 after a successful delete |

A `belongsTo` or `hasOne` edge returns one object. A `hasMany` or `manyToMany` edge returns a page. For a many-to-many relationship, Forest joins through the declared model and applies its tenant scope. Granting the relationship does not automatically grant direct access to the join table.

## Request only the fields you need

Send a query to `POST /graphql`. The variable controls the number of orders returned **for each customer**. The operation uses model names and preserves the column and relation names from the plan.

```bash
curl "$base/graphql" -H "$auth" -H 'Content-Type: application/json' -d '{
  "query": "query Recent($take:Int!){ listCustomer(limit:10){ name orders(limit:$take,sort:\"-id\"){ id total status } } }",
  "variables": {"take":2}
}'
```

Expect Ada with one order in `data.listCustomer`. GraphQL collections are arrays. Forest groups parent keys and loads related orders in batches. This example takes two SQL reads for ten customers with orders. An empty customer list skips the second read.

Mark the order paid and request the related customer's name in the same mutation.

```bash
curl "$base/graphql" -H "$auth" -H 'Content-Type: application/json' -d '{
  "query": "mutation Pay($id:ID!,$input:OrderInput!){ updateOrder(id:$id,input:$input){ status customer { name } } }",
  "variables": {"id":"1","input":{"status":"paid"}}
}'
```

Look for `"status":"paid"` and `"name":"Ada"`. All root fields in a mutation run inside one transaction. If a later write or related read fails, Forest rolls back the transaction. The optional `AfterCommit` callback runs only after success.

### Keep nested queries bounded

Forest validates the operation against the generated schema, checks permissions on each selected model and estimates the largest result before running SQL. Each list multiplies the work below it by its requested page size. A request for 100 customers with 100 orders each exceeds the default budget even with an empty database. Reduce both limits or split the query.

The defaults are six levels and 5,000 field values. An application that mounts the generated server can set `api.Options.MaxDepth` and `api.Options.MaxCost`. The runtime also limits an operation to 32 root fields and a document to 2,048 parser tokens. Use the generated schema file in your editor. Runtime schema introspection is disabled.

## Check tenant isolation

Stop the server and start it again in the first terminal with the same database and a new tenant.

```bash
FOREST_TENANT_ID=south go run ./cmd/forestapp
```

In the second terminal, try to retrieve the northern customer and to attach a southern order to that customer.

```bash
curl -i "$base/api/customers/1" -H "$auth"
curl -i "$base/api/orders" -H "$auth" -H 'Content-Type: application/json' \
  -d '{"customer_id":1,"total":"5.25","status":"pending"}'
```

Expect HTTP 404 on the read and HTTP 403 on the attempted link. The failed order is rolled back. Sending `tenant_id` in the body fails field validation, and setting a client-side tenant header has no effect.

### Understand a blocked cascade

Suppose an existing database deletes orders when a customer is deleted and deletes shipments when an order is deleted. A shipment might belong to a different tenant. Forest returns HTTP 403 if a declared chain of foreign key actions can reach a tenant-scoped table indirectly. This applies even if the intermediate table is private or unscoped, or the current customer has no shipments. An `ON DELETE SET NULL` action can also start a chain of `ON UPDATE` actions.

For a direct cascading delete, Forest checks that matching tenant-scoped children belong to the caller's tenant. It rejects cascading key changes and `SET DEFAULT` actions involving tenant-scoped models when it cannot verify the resulting links. Ordinary edits to unrelated fields can still proceed. Keep the blueprint in sync with the database. For a required multi-step delete, use a service that checks ownership at each step inside a transaction and review database triggers separately.

## Move beyond the demo

Replace the single service account in `internal/foresthooks/auth.go` with a verified session or a [JWT guard](/docs/security-auth/jwt-guard). Return an `api.Principal` with a trusted user ID, roles and tenant membership. Use the optional `Authorize` hook for additional checks on the action and model. Put row-specific rules such as order ownership in an application service before exposing a resource to end users.

Review the generated operations for existing schemas. A composite key uses comma-separated components in primary-key order, so components containing commas need an application-specific route. Automatic creation requires one auto-incrementing key or a UUID key Forest can assign. Required database fields outside the writable list need a default, a generated value or the tenant assignment. Use custom handlers for other creation rules, file uploads or multi-step business operations. The [resource generator](/docs/cli-deployment/resource-generation) shows how to own the handlers and tests directly.
