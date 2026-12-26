# One TypeScript SDK for browser, server and mobile

Use one typed client for React, Vue, Svelte, Angular, Solid, a server-rendered page or a plain JavaScript worker. Start by loading orders and their customers in one request. Then keep the list fresh when another user ships an order.

Forest generates the contract from a [reviewed blueprint](/docs/cli-deployment/blueprints). The runtime uses TanStack Query Core v5 for caching, observers, retries and mutations. There is no UI framework dependency in the data client. For Swift, Kotlin Multiplatform and Dart, see [native SDKs](/docs/sdks/native-sdks).

## Generate and install the client

Install the [v0.7.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli) and create and migrate the [shop example](/docs/cli-deployment/generated-apis). From the shop directory, generate the public contract.

```bash
forest generate sdk --dry-run
forest generate sdk --verify
forest sdk inspect --model Order --json
```

| File or entry point | What to use it for |
| --- | --- |
| `sdk/forest.generated.ts` | Literal schema, table names, enum values, relationship metadata and the `Database` type. |
| `sdk/forest.schema.json` | The same public contract for plain JavaScript and tooling. |
| `sdk/forest.js` and `sdk/forest.d.ts` | A small generated [standalone client](/docs/cli-deployment/generated-apps) if you only need HTTP calls. |
| `@forest/sdk` | Queries plus integrated auth, realtime and private storage. |
| `@forest/sdk/client` | Data client only. Bring a trusted token or use public endpoints. |
| `@forest/sdk/auth`, `@forest/sdk/realtime`, `@forest/sdk/storage` | Load an individual service without the query client. |

Install the TypeScript preview archive from the Forest v0.7.0 release in your frontend project. Its package version is `0.1.0-dev.0`. To build it from source, use the [shop tutorial](/docs/learn/shop#build-the-checkout-tools). The snippet assumes an adjacent `shop` directory. If your application uses a monorepo, import the generated file directly from the shared package. Copy only the generated public file into a separate frontend.

```bash
pnpm add https://github.com/nuulabhq/goforest/releases/download/v0.7.0/forest-sdk-0.1.0-dev.0.tgz
mkdir -p src/sdk
cp ../shop/sdk/forest.generated.ts src/sdk/
```

The archive bundles the Forest modules and declares TanStack Query Core as a dependency. Within the Forest workspace, the individual packages are `@forest/client`, `@forest/auth`, `@forest/realtime`, `@forest/storage` and `@forest/sdk`. Keep the blueprint, private schema, delivery credentials and server environment out of the frontend.

## Sign in and fetch related records

[Start the shop with SDK services](/docs/sdks/sdk-services) to enable the local clerk account. Create `src/shop.ts`. Use an absolute API origin for Node or use a same-origin development proxy in a browser.

```ts
import { createForest } from "@forest/sdk"
import { schema } from "./sdk/forest.generated"

export const shop = createForest({
  schema,
  url: "http://127.0.0.1:8080",
  staleTime: 30_000,
})

export async function openOrders(email: string, password: string) {
  await shop.auth.ready()
  await shop.auth.signIn({ email, password })
  const customer = await shop.customers.create({ name: "Ada", email })
  const order = await shop.orders.create({
    customer_id: customer.id, total: "24.50", status: "paid",
  })
  const page = await shop.orders.findMany({
    where: { status: "paid", customer_id: customer.id },
    include: { customer: true },
    orderBy: { id: "desc" },
    limit: 10,
  })
  return { order, label: page.items[0]?.customer?.name }
}
```

Call `openOrders` once with the local account credentials. Expect `label` to be `"Ada"`. Each call inserts a customer and an order. In a real sign-in form, keep inserts in the checkout action. Use the [authentication guide](/docs/sdks/identity-providers) to add registration, email verification, password reset, MFA, passkeys, SSO and device controls.

The TypeScript compiler checks enum values, required insert fields, writable columns, filters and included relations. Fields outside the read policy never enter this schema. The server enforces the caller’s actual permissions. Treat decimal amounts as strings. Keep large IDs as strings when they exceed the safe integer range.

## Choose the query shape

```ts
const order = await shop.orders.get(1, { include: { customer: true } })
const customer = await shop.orders.relations.customer(1)
const orders = await shop.customers.relations.orders(1, { limit: 10 })
const next = orders.next_cursor
  ? await shop.customers.relations.orders(1, { cursor: orders.next_cursor })
  : undefined
```

Change `transport` to `"graphql"` in `createForest` to use the same methods against GraphQL. When a table name conflicts with a client property, use `shop.model("Order")`. The server must enable the selected transport.

Use `findMany` for top-level pages. It returns `items`, `limit`, `offset`, `has_more` and an optional `next_cursor`. Preserve the filter, ordering and size on each subsequent request. For a GraphQL to-many relation, use `offset` and a limit up to 99. That nested list uses one extra row to detect another page. See [filters, includes and cursors](/docs/sdks/advanced-queries) for bounds, costs and SQL behavior.

```ts
const pages = await shop.queryClient.fetchInfiniteQuery({
  ...shop.orders.infiniteQueryOptions({ limit: 10, include: { customer: true } }),
  pages: 2,
})
const rows = pages.pages.flatMap(page => page.items)
```

## Keep one view up to date

```ts
const list = shop.orders.watch({
  include: { customer: true }, realtime: true, refetchOnReconnect: true,
})
const stop = list.subscribe(state => {
  if (state.isError) console.error("Could not load orders")
  if (state.data) console.log(state.data.items.length, state.isFetching)
})
// When the screen closes
stop()
```

Reads with the same API, schema revision, transport, identity and arguments share cache entries and concurrent work. Fresh reads use the cached result for 30 seconds by default. `prefetch` warms a route before navigation. Active stale queries can refetch on focus, reconnect or a configured `refetchInterval`. Browser reads retry eligible temporary failures twice by default. Server reads default to no retries. Writes require an explicit retry decision.

An order list including customers depends on both models. A customer mutation or a matching realtime event invalidates that list. For calculated fields that use another table outside the include graph, pass `dependencies: { Order: ["Customer"] }` when creating the client. Call `await shop.invalidate("Order")` after an outside write.

### React and TanStack Query

Use `@tanstack/react-query` v5 with the same `QueryClient`. This also works with the existing Query provider, mutation tools and devtools. Render authenticated components only after the session is ready. Re-render them when the identity changes so new option objects use the current account.

```tsx
import { useQuery, useMutation } from "@tanstack/react-query"
import { shop } from "./shop"

export function Orders() {
  const list = useQuery(shop.orders.queryOptions({ realtime: true }), shop.queryClient)
  const edit = useMutation(shop.orders.mutationOptions(), shop.queryClient)
  if (list.isPending) return <p>Loading orders…</p>
  if (list.isError) return <p>Check your shop access.</p>
  return <ul>{list.data.items.map(row =>
    <li key={row.id}>
      {row.total} · {row.status}
      <button disabled={edit.isPending} onClick={() => edit.mutate({
        action: "update", id: row.id, input: { status: "shipped" },
      })}>Ship</button>
    </li>
  )}</ul>
}
```

### Other UI frameworks

These adapters take the same `list` watch from above. Create it once per view and argument set. Use a framework's normal component lifecycle to release it.

| Import from | Call in your component | Read the page |
| --- | --- | --- |
| `@forest/sdk/react` | `const state = useForestQuery(list)` with a memoized watch | `state.data` |
| `@forest/sdk/vue` | `const state = useForestQuery(list)` in setup | `state.value.data` |
| `@forest/sdk/svelte` | `const state = forestQuery(list)` | `$state.data` |
| `@forest/sdk/solid` | `const state = createForestQuery(list)` | `state().data` |
| `@forest/sdk/angular` | `readonly state = injectForestQuery(list)` in an injection context | `this.state().data` |
| Web components or another UI | `const stop = list.subscribe(render)` | `list.snapshot().data` |

## Apply an optimistic update

```ts
await shop.orders.update(1, { status: "shipped" }, {
  optimistic: row => ({ ...row, status: "shipped" }),
})
```

Forest cancels competing reads, patches matching cached item and ordinary list rows, then invalidates dependent queries on success. A failed write rolls back the patch if no newer value has replaced it. Nested relations and infinite lists refresh through invalidation. Use `queryClient` directly for a custom optimistic insertion, page reordering or a multi-model transaction display.

## Render on the server without sharing accounts

Create a client **inside each request**. Pass a verified credential from the server session and a non-secret scope that distinguishes the user, shop and permission revision. The browser must use the same origin, schema, transport and scope to hydrate this snapshot. Use the same client entry point and session strategy on both sides.

```ts
import { createForest } from "@forest/sdk/client"
import { schema } from "./sdk/forest.generated"

export async function loadPage(token: string, scope: string, url: string) {
  const api = createForest({ schema, token, scope, url })
  try {
    await api.orders.findMany({ limit: 10 })
    return api.snapshot()
  } finally {
    api.dispose()
  }
}
```

On the browser, create the request-scoped equivalent using its own authenticated transport. Call `api.hydrate(snapshot)` before mounting the view. A mismatched or expired snapshot returns `false`. The default age limit is five minutes. Snapshots contain successful results and query arguments. Pass them only through the framework’s escaped per-user data serialization. Disable shared caching for private responses and never serialize a bearer token into HTML.

When you own the token callback, call `api.setScope(next)` after replacing the credential and before reading the next user’s data. With the managed `shop.auth` session the integrated SDK handles that automatically.

## Work offline and resume safely

First enable [idempotency receipts](/docs/sdks/advanced-queries) on the server. Use a durable shared store for retries that cross restarts. Pick a queue deadline shorter than receipt retention. Provide a protected store with `getItem`, `setItem` and `removeItem` methods. They can return promises.

```ts
import { createQueue, persistCache, restoreCache } from "@forest/sdk/offline"
import type { Store } from "@forest/sdk"

async function connectOffline(store: Store) {
  await shop.auth.ready()
  if (!shop.auth.getSession()) throw new Error("Sign in first")
  await restoreCache(shop, store)
  const cache = persistCache(shop, store)
  const queue = createQueue(shop, { store, maxAge: 6 * 60 * 60 * 1000 })
  return { queue, cache }
}
```

```ts
const { queue, cache } = await connectOffline(encryptedStore)
await queue.enqueue("Order", { action: "update", id: 1, input: { status: "paid" } })
await cache.flush()
const result = await queue.flush()
if (result.conflict) {
  // Ask the user to review the current row before discarding or replacing the edit.
  console.log("Pending edits", result.pending)
}
```

Supply `encryptedStore` from your application. A failed transport keeps the write and key for a later flush. An in-progress receipt keeps its original key. A record conflict pauses the queue by default. Review `queue.list()`, then explicitly `discard(id)` or provide an `onConflict` callback. A replacement payload is a new operation. Never generate a new key just because a response was lost.

Use a single queue writer per namespace. Before signing out, decide whether to flush or `clear()` pending edits. Cache persistence purges the old snapshot on identity change. Pending writes are separately partitioned and cannot flush under a different account. Recreate the queue and persistence binding after switching users.

React Native and Expo can provide network, app-state, push-token and deep-link callbacks to `connectMobile` from `@forest/sdk/mobile`. Pass the push provider explicitly. The platform supplies only a token. This adapter uses Firebase Cloud Messaging and keeps the same account active for the duration of the subscription.

```ts
import { connectMobile, type MobilePlatform } from "@forest/sdk/mobile"
import { shop } from "./shop"

export function attachMobile(platform: MobilePlatform) {
  return connectMobile(platform, {
    registerPush: token => shop.auth.registerPush("fcm", token),
    onError: () => console.warn("Could not register this device"),
  })
}
```

Call `attachMobile(platform)` once after sign-in. Call the returned handle's `dispose()` before switching accounts. For offline writes and file transfers, connect `flush` to your queue and `resumeUploads` to your transfer manager. Check the exact redirect URL and provider state. Supply Fetch, Web Crypto and a secure store where required by your runtime.

## Inspect and synchronize clients

```bash
forest sdk inspect --model Order --json
forest sdk diff --json
forest sdk validate
forest sdk sync --target swift --target kotlin --dry-run
forest sdk sync --target swift --target kotlin --verify
```

`validate` exits unsuccessfully on missing or changed generated clients and blocked output. Review removed fields and newly required inputs before syncing. The sync rebuilds the blueprint and remembers the requested targets. Review the entire preview, including migration files. It does not apply live database migrations. Use `forest generate sdk --all` for TypeScript, Swift, Kotlin and Dart together.

For cache debugging, `inspect(shop)` from `@forest/sdk/devtools` returns query statuses, observer counts and timestamps without row values or filter arguments. `mountDevtools(shop, element)` mounts a local diagnostic view and returns a cleanup function. Keep it in development builds.

Run `pnpm --dir sdks types`, `pnpm --dir sdks test` and `pnpm --dir sdks bench` after building the workspace. The tests start a disposable shop and exercise REST and GraphQL. The benchmark counts requests for concurrent identical reads and warm-cache reads using a local mock. Use your own workload to measure end-to-end latency.
