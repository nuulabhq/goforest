# Filter orders, load relations and retry writes

Build on the shop from the generated API guide. Use Forest v0.7.0, run the server as an admin for tenant `north` and keep the bearer token in `FOREST_API_TOKEN`. The examples use the same two models from that guide, `Customer` and `Order`.

## Find orders in a price range

Suppose support needs the customer name beside each open order. As an admin, request the first ten pending or paid orders worth at least ten dollars. Use `--data-urlencode` so the JSON stays intact in transit.

```bash
base=http://127.0.0.1:8080
auth="Authorization: Bearer $FOREST_API_TOKEN"
where='{"status":{"in":["pending","paid"]},"total":{"gte":"10.00","lt":"100.00"}}'
curl -G "$base/api/orders" -H "$auth" \
  --data-urlencode "where=$where" \
  --data-urlencode 'include=customer' \
  --data-urlencode 'sort=-total' \
  --data-urlencode 'limit=10' \
  --data-urlencode 'cursor='
```

The response includes `items`, `limit`, `offset`, `has_more` and `next_cursor`. Each order includes a nested `customer`. A support account in this example only has customer access, so the same request returns 403. To grant additional access, review the policy for both models and regenerate.

All comparisons in `where` must match. Use `in` for alternatives on one field. Forest accepts only fields exposed by the model's read policy and binds the values as SQL parameters.

| Comparison | Example | Meaning |
| --- | --- | --- |
| Exact value | `{"status":"paid"}` | Shorthand for `{"status":{"eq":"paid"}}` |
| Exclude a value | `{"status":{"ne":"shipped"}}` | Exclude shipped orders |
| Membership | `{"id":{"in":[1,3,5]}}` | Match 1 to 100 candidate values |
| Range | `{"id":{"gt":10,"lte":20}}` | Use `gt`, `gte`, `lt` or `lte` on numeric, date or text fields |
| Substring | `{"name":{"contains":"Ada"}}` | Search a customer name. Percent and underscore are literal. Case matching follows the database. |
| Presence | `{"name":{"isNull":false}}` | Match a non-null value. An empty string still counts as present. |

A filter accepts up to 32 comparisons and 256 bound values. The REST `where` value has a 16 KiB limit. Keep existing equality filters such as `filter[status]=paid` if they already express the query.

## Move through a changing list

Include `cursor=` on the first REST call. When `has_more` is true, pass the returned `next_cursor` back as `cursor`. Keep the same sort, filters and collection. Use `--data-urlencode "cursor=$next"` if you saved the token in `next`. For a quick test, set `limit=1` and create two matching orders with the same total.

Forest sorts equal totals by primary key and puts nulls last. The next query starts after the previous row's sort values. An insert before that position will not move an order onto the next page. Changing the sort value of an existing order can still move it across the boundary. For a consistent export, use a database snapshot.

Treat the cursor as opaque. It can contain readable field values, so keep it out of logs. Every request still needs authorization. A final page has a null cursor. If `has_more` is true and the cursor is null, use `offset` pagination instead. This can happen with hidden keys, binary or JSON sorts and oversized positions. Omit `cursor` to keep the original offset response. Combining a cursor with a nonzero offset is invalid.

## Load a graph without a request per row

REST accepts comma-separated paths such as `include=customer` or `include=orders.customer` on a customer. Each nested collection defaults to 20 rows. To page through all orders for one customer, use `/api/customers/1/orders?limit=20&cursor=`. For a custom field selection or different limits on each level, use GraphQL.

```graphql
query OpenOrders($where: JSON, $after: String) {
  pageOrder(where: $where, sort: "-total", limit: 10, cursor: $after) {
    items {
      id
      status
      total
      customer { name }
    }
    has_more
    next_cursor
  }
}
```

Send these variables on the first request. Replace `after` with the returned cursor for the next page.

```json
{
  "where": {
    "status": { "in": ["pending", "paid"] },
    "total": { "gte": "10.00", "lt": "100.00" }
  },
  "after": ""
}
```

Use `listOrder` when you only want the array. Forest batches relation lookups across parents, checks each target's policy and applies the current tenant at each step. Large batches may require several SQL statements. Both transports enforce `api.Options.MaxDepth` and `MaxCost`, defaulting to 6 and 5,000. If a request exceeds the budget, reduce the page size or fetch secondary collections separately.

## Retry one write after losing a connection

Generate a unique `Idempotency-Key` for each logical write. Persist it alongside the exact request before sending. Reuse that key after reconnecting. Without a configured store the server returns 503 for a keyed write before executing it. Ordinary writes without the header continue to work.

For a local demonstration, restart the generated app with `FOREST_IDEMPOTENCY=memory go run ./cmd/forestapp`. This store lasts only for one server process. With customer 1 already present, run the loop once.

```bash
key=$(uuidgen)
for attempt in 1 2; do
  curl -i "$base/api/orders" -H "$auth" \
    -H 'Content-Type: application/json' -H "Idempotency-Key: $key" \
    -d '{"customer_id":1,"total":"19.95","status":"pending"}'
done
```

Both responses contain the same order ID. The second includes `Idempotent-Replayed: true`. The same mechanism covers REST updates, deletes and GraphQL mutations. The server checks authorization again and scopes receipts to the application, account and tenant.

| Response | Client action |
| --- | --- |
| 409 with `Retry-After` | A write is in progress. Wait before retrying the same request. |
| 422 with `idempotency_mismatch` | The key belongs to a different request, schema or role set. Inspect the queued operation before proceeding. |
| 503 with `idempotency_unavailable` | Restore the store and check the operation. Keep the key on any retry. |
| Success with `Idempotency-Receipt: pending` | The database committed. Keep the successful result and reconcile the receipt on the server. |

## Share receipts across replicas

Set `FOREST_IDEMPOTENCY=sql` and provision `forest_idempotency_keys` before accepting traffic. For SQLite and PostgreSQL, run `idempotency.NewSQLStore(db, postgres).AutoMigrate(ctx)` in a migration, with `postgres` true only for PostgreSQL. On MySQL, use a sized primary key and enable `parseTime=true` in the driver connection string.

```sql
CREATE TABLE forest_idempotency_keys (
  idempotency_key VARCHAR(64) PRIMARY KEY,
  fingerprint VARCHAR(64) NOT NULL,
  status VARCHAR(32) NOT NULL,
  status_code INTEGER NOT NULL DEFAULT 0,
  headers_json VARCHAR(64) NOT NULL DEFAULT '{}',
  body LONGBLOB,
  encrypted BOOLEAN NOT NULL DEFAULT FALSE,
  created_at TIMESTAMP NOT NULL,
  expires_at TIMESTAMP NOT NULL
);
```

Alternatively supply `api.Options.IdempotencyStore` in Go. Protect stored response bodies like application data and schedule cleanup of expired receipts. Size `IdempotencyTTL`, which defaults to 24 hours, to exceed the longest automatic retry window. Once a receipt expires, the same key can create a new order.

The write and receipt use separate commits. A crash between them can leave a key in progress until it expires. Reconcile ambiguous outcomes against the database before sending a new operation. For business rules such as one charge per invoice, also enforce a unique business identifier in the database.
