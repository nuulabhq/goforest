# Run and customize a generated application

Start the customer and order service from a reviewed blueprint. Load related records, try the local editor, and add a rule that survives regeneration. The same permission checks apply to REST, GraphQL and the generated client.

## Build and verify the application

Start in the project directory from [Blueprints](/docs/cli-deployment/blueprints). For a complete example, copy the [shop blueprint](/docs/cli-deployment/generated-apis#define-the-shop) into a new directory as `forest.yaml`. Use the [v0.7.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli). This walkthrough uses SQLite, both API transports, an `admin` role and a fresh development database.

```bash
forest build --all --verify
go test -race ./...
```

Check the generated files before connecting a database. The mapping test checks ORM columns, relations and private JSON fields. The application test uses an isolated SQLite pool and rejects invalid credentials. Neither test needs your application database.

| File or directory | How to use it |
| --- | --- |
| `cmd/forestapp` | Start the HTTP service with the generated options and your hooks. |
| `internal/forestgen/schema.json` | Inspect the model and permission contract embedded in the binary. Change the source blueprint to update it. |
| `internal/forestgen/models` | Import the typed entities, columns, relations and optional factories. |
| `internal/foresthooks` | Edit authentication, additional restrictions and event subscriptions here. Existing hooks survive rebuilds. |
| `sdk/forest.generated.ts` and `sdk/forest.schema.json` | Load the public contract into the [universal SDK](/docs/sdks/universal-sdk). |
| `internal/foresthooks/services.go` | Configure [identity providers](/docs/sdks/identity-providers), [realtime and storage](/docs/sdks/sdk-services) in an SDK build. |
| `sdk/forest.js` and `sdk/forest.d.ts` | Import the JavaScript client with TypeScript definitions. |
| `cmd/forestmigrate` and `cmd/forestseed` | Apply reviewed migrations and explicitly load test fixtures. |

Keep your own services and integration tests in separate files. Hand edits to managed output can block a subsequent build. Move those edits into a hook, a separate package or the source blueprint before regenerating.

## Load development data

Set `DATABASE_URL` to a new local SQLite file. Review the migration SQL before confirming. The HTTP process never runs migrations or seeds on startup.

```bash
export DATABASE_URL="$PWD/shop-dev.sqlite"
go run ./cmd/forestmigrate up --confirm
go run ./cmd/forestseed --confirm
```

The seed command inserts one row per eligible model in a transaction. It inserts the customer first and uses the assigned ID for the order. On a fresh database both IDs should be `1`. A second run refuses to seed non-empty tables. Keep existing data and use another disposable database when you need a fresh run.

If a model needs a required credential, a key the fixture cannot obtain or a required cyclic reference, the command names the skipped model. Dependent rows can also be skipped. Supply those fixtures explicitly in application tests. Nullable relationships can start empty.

## Start the service

The default identity is a single service account for development. Choose a strong temporary token with a password manager. In Bash, read it without putting the value into shell history.

```bash
read -rsp 'Local service token ' FOREST_API_TOKEN
echo
export FOREST_API_TOKEN
export FOREST_API_ROLES=admin
export FOREST_TENANT_ID=tenant_id-1
go run ./cmd/forestapp
```

The shop fixture assigns the string `tenant_id-1` to both rows. Match that value on the server for this example. The server uses `FOREST_ADDR` when set, then the hosting platform's `PORT`, then `127.0.0.1:8080`. Unset `FOREST_ADDR` to let the host choose the port. The database check has a ten-second timeout at startup and a two-second timeout on `/ready`. A failed startup check stops the service. If the database later becomes unreachable, `/ready` fails until it recovers. Use `/health` for liveness. Apply migrations and test an authenticated query separately. An absent token configuration disables the service account. Without an Authorization header, only reads explicitly granted to `public` can succeed. A malformed or incorrect credential fails even on a public route.

In a second terminal in the same project, read the same token and try both paths.

```bash
read -rsp 'Local service token ' FOREST_API_TOKEN
echo
export FOREST_API_TOKEN
base=http://127.0.0.1:8080
curl -i "$base/api/customers"
curl -i -H "Authorization: Bearer $FOREST_API_TOKEN" \
  "$base/api/customers/1/orders?limit=10&offset=0"
```

Expect **401** for the first request on an admin-only schema. The second returns **200** and a page with an `items` array containing the seeded order. If the response is **403**, check both read and write grants for your role. A tenant-scoped model also requires a verified tenant. Set `FOREST_TENANT_ID` on the server to the tenant of your test rows and restart it.

To read the same relationship in GraphQL, send a selection to `/graphql`. Only fields selected in the query are returned.

```bash
curl -i "$base/graphql" \
  -H "Authorization: Bearer $FOREST_API_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"query":"{ getCustomer(id: 1) { name orders(limit: 10) { id status total } } }"}'
```

## Try the local editor

Open `http://127.0.0.1:8080/admin` in your browser. Select **Customer**, enter the token and choose **Load rows**. Select the seeded customer, choose **orders** and click **Show related**. To change the order, select **Order**, load its rows, select the row and replace the JSON input with the fields to change.

```json
{"status":"paid"}
```

Choose **Update selected** and confirm. Reload the customer's orders and look for `paid`. Choose **Clear session** to remove the token and loaded records from the editor. The editor keeps the token in the page and uses the same API as other clients. Buttons reflect available operations. The server checks each request against the caller's grants.

The editor serves only loopback socket peers. A local reverse proxy can appear as a loopback client. Exclude `/admin` and its assets from public proxy routes or omit the editor when generating a deployed service.

For managed sessions, caching and reactive views, use the [universal SDK](/docs/sdks/universal-sdk). The next example uses the standalone JavaScript client.

## Use the typed client

Run this from the second terminal using Node.js with built-in fetch. The example uses the service token in a local process. Keep that credential out of frontend bundles. In a browser, supply a token callback for the signed-in user's short-lived session.

```bash
node --input-type=module <<'JS'
import { createClient } from "./sdk/forest.js"

const client = createClient({
  baseURL: "http://127.0.0.1:8080",
  token: () => process.env.FOREST_API_TOKEN
})
const customer = await client.Customer.get(1)
if (!customer) throw new Error("Expected the seeded customer")

const orders = await client.Customer.relations.orders(customer.id, {
  limit: 10, offset: 0, sort: "-id"
})
console.table(orders.items)
const order = await client.Order.create({
  customer_id: customer.id, total: "24.50", status: "pending"
})
console.log(await client.Order.update(order.id, { status: "paid" }))
JS
```

The client uses REST when available. On a GraphQL-only build it issues GraphQL operations and returns the same page shape. REST accepts up to 100 rows per page. The GraphQL client accepts up to 99, fetching one extra row to determine `has_more`. Advance by the returned `limit` while `has_more` is true.

Use strings for exact decimals. For a composite key, pass a comma-separated string in the declared primary key order. A missing record or single related row returns `null`. A collection relation returns a page. The client omits methods the blueprint cannot expose. For example, `create` needs a server-assigned key and a source for every required value.

## Add an application rule

Replace the development account in `internal/foresthooks/auth.go` with verified session or token handling before supporting multiple users. Return an `api.Principal` with a stable ID, roles and the tenant from verified claims or a trusted membership lookup. Never take the tenant or roles directly from a request header or submitted JSON.

The generated policy hook can narrow permissions after Forest checks the model grants. To keep order history, add this condition inside `Authorize` in `internal/foresthooks/policy.go` before its final return.

```go
if model == "Order" && action == "delete" {
    return errors.New("retain order history")
}
```

Restart the server and try deleting a disposable order with an otherwise authorized account.

```bash
curl -i -X DELETE -H "Authorization: Bearer $FOREST_API_TOKEN" \
  "$base/api/orders/1"
```

Expect **403**. Fetch the row again to verify it is still present. The same hook applies to the GraphQL deletion. The hook sees the principal, action and model. For a rule that depends on the current row or an atomic state transition, use a dedicated service operation and remove the corresponding general write permission.

## Subscribe to committed changes

Add a typed listener inside `RegisterEvents` in `internal/foresthooks/events.go`. This example uses the imports already in the generated file.

```go
events.OnTyped(bus, "Order.update", func(ctx context.Context, change api.Event) error {
    slog.InfoContext(ctx, "Order updated", "id", change.ID)
    return nil
})
```

Topics use the singular model name followed by `create`, `update` or `delete`. Use `Order.*` to observe all three. Events include the model, action, record ID and principal. Row contents stay out of the event. Delivery happens in process after commit. An error from a listener cannot roll back the write. Use a transactional outbox when delivery must survive a process crash.

## Build fixtures for your own tests

Inside a test that imports the generated `internal/forestgen/models` package as `models`, build a deterministic order without connecting a database.

```go
orders := (models.Order{}).Factory(nil)
paid := orders.Make(func(o *models.Order) {
    o.CustomerID = 1
    o.Status = "paid"
    o.Total = "24.50"
})
if paid.Status != "paid" {
    t.Fatal("expected a paid order")
}
```

Use `MakeMany` for in-memory lists. To insert records, pass a repository to `Factory` and use `Create` with an isolated database. The generated module registers typed repositories for models with one primary key. Keep tenant filters and permissions explicit when accessing repositories directly. The HTTP permission checks run on API requests.

Continue with [repository injection](/docs/orm-data/repository-injection) and [transactions](/docs/orm-data/transactions) to add application operations that span several models.
