# Build a shop from schema to deployment

Give an order desk a Go API and a typed TypeScript client. Create a customer over REST, fetch their order over GraphQL and prove a second shop cannot see it. Finish with a readiness check and an offline rollout preview.

Use a fresh local directory, Bash, Go 1.26 or newer, Node 24, pnpm and curl. This tutorial builds both the CLI and the TypeScript package from the [Forest v0.7.0 source](https://github.com/nuulabhq/goforest/tree/v0.7.0). For a first project using the published Go module alone, follow the [trail log](/docs/learn).

## Build the checkout tools

Start at the root of the Forest repository in terminal A. Keep this terminal open for the server.

```bash
export FOREST_DIR="$PWD"
export PATH="$FOREST_DIR/bin:$PATH"
make cli
forest sdk --help
pnpm --dir sdks install --frozen-lockfile
pnpm --dir sdks build
pnpm --dir sdks/bundle pack --pack-destination "$FOREST_DIR/sdks"
mkdir ../forest-shop
cd ../forest-shop
```

Expect SDK commands including `inspect`. If you see `unknown command`, check `command -v forest`. It should point to `bin/forest` in your checkout. The package archive stays in the checkout, outside the shop.

## Review the two tables

Copy the tested [shop blueprint](/docs/cli-deployment/generated-apis#define-the-shop) into your project. The file below already includes both REST and GraphQL.

```bash
cp "$FOREST_DIR/sdks/tests/shop.yaml" forest.yaml
forest plan show
forest build --include sdk,tests --dry-run --forest-dir "$FOREST_DIR"
```

Read `forest.yaml` before accepting the preview. One customer can place many orders. Each order points to one customer through `customer_id`. Both rows belong to a tenant. A customer support agent can look up customers, while only an admin may read orders or write either table. The server supplies `tenant_id` from the signed-in identity.

```bash
forest build --include sdk,tests --verify --forest-dir "$FOREST_DIR"
forest sdk validate --forest-dir "$FOREST_DIR"
go build -o shop ./cmd/forestapp
```

Look for passing tests and inspect `forest/openapi.json`, `forest/schema.graphql` and `sdk/forest.generated.ts`. The client should expose `customer_id` as writable and omit `tenant_id`. If validation reports changes, compare the [SDK diff](/docs/sdks/universal-sdk#inspect-and-synchronize-clients) before regenerating.

## Apply the first migration

Use a new SQLite file. Review the SQL from the first command before confirming the second.

```bash
export DATABASE_URL="$PWD/shop.db"
go run ./cmd/forestmigrate dry-run
go run ./cmd/forestmigrate up --confirm
go run ./cmd/forestmigrate dry-run
```

The second preview should show no pending changes. A service can reach the database even if a table is absent. Treat migrations and a successful authorized request as separate deployment checks.

## Start the north shop

In terminal A choose a temporary development password of at least 15 characters at the prompt. The server receives only the digest. Use a fresh shell without any production Forest settings.

```bash
export FOREST_SDK_SERVICES=1
export FOREST_SDK_EMAIL=clerk@example.test
FOREST_SDK_PASSWORD_HASH="$(forest sdk password-hash)"
export FOREST_SDK_PASSWORD_HASH
export FOREST_SDK_ROLES=admin
export FOREST_ADDR=127.0.0.1:8080
export FOREST_TENANT_ID=north
./shop
```

Open terminal B in `forest-shop`. Leave the server running. Test that it can reach SQLite and that an unsigned visitor cannot list orders.

```bash
curl -i http://127.0.0.1:8080/ready
curl -i http://127.0.0.1:8080/api/orders
```

Expect **200** and **401**, in that order. For a startup error, check the directory containing `shop.db` and the database permissions. For a 404 from `/auth/user` check `FOREST_SDK_SERVICES`. Keep these development settings on loopback.

## Sign in and place an order

In terminal B adjust the checkout path if its directory has another name. Put the TypeScript project beside the generated `sdk` directory. This local test client runs in Node so no browser proxy is required.

```bash
export FOREST_DIR="$(cd ../goforest && pwd)"
export PATH="$FOREST_DIR/bin:$PATH"
printf '%s\n' '{"private":true,"type":"module"}' > package.json
pnpm add "$FOREST_DIR/sdks/forest-sdk-0.1.0-dev.0.tgz"
pnpm add -D typescript@5 @types/node@24
```

Save the following as `order.ts`. The first run uses REST to create two related records. The same program uses GraphQL to fetch them on the next run. Each invocation creates a fresh session, then signs out.

```ts
import { createForest } from "@forest/sdk"
import { schema } from "./sdk/forest.generated.ts"

const password = process.env.SHOP_PASSWORD
if (!password) throw new Error("Enter the clerk password")
const create = process.argv.includes("--create")
const shop = createForest({
  url: process.env.SHOP_URL ?? "http://127.0.0.1:8080",
  schema,
  transport: create ? "rest" : "graphql",
})
try {
  await shop.auth.signIn({ email: "clerk@example.test", password })
  const user = await shop.auth.user()
  if (create) {
    const person = await shop.customers.create({ name: "Ada", email: "ada@example.test" })
    await shop.orders.create({ customer_id: person.id, total: "9.95", status: "paid" })
  }
  const page = await shop.orders.findMany({ include: { customer: true }, limit: 10 })
  console.log(user.tenant_id, page.items.length)
  for (const order of page.items) console.log(order.customer?.name, order.status)
  await shop.auth.signOut()
} finally {
  shop.dispose()
}
```

Type the same local password at the hidden prompt. Pass it only to the local test process. A browser client should obtain credentials from a sign-in form.

```bash
pnpm exec tsc --noEmit --strict --target es2022 --module nodenext --allowImportingTsExtensions order.ts
read -rsp 'Clerk password ' SHOP_PASSWORD
echo
SHOP_PASSWORD="$SHOP_PASSWORD" node order.ts --create
SHOP_PASSWORD="$SHOP_PASSWORD" node order.ts
```

Each invocation should print `north 1` followed by `Ada paid`. A second `--create` creates another order. To check the contract, temporarily change `paid` to `settled` and rerun the type checker. The enum should reject it. Restore `paid` before continuing.

## Verify the tenant boundary

Stop the server with Ctrl+C in terminal A. Restart it with the same database and a different tenant for the development account.

```bash
FOREST_TENANT_ID=south ./shop
```

In terminal B, sign in again without creating anything.

```bash
SHOP_PASSWORD="$SHOP_PASSWORD" node order.ts
unset SHOP_PASSWORD
```

Expect `south 0`. An order from north here would block a release. For a denied cross-shop write, run the [foreign key check](/docs/cli-deployment/generated-apis#check-tenant-isolation) with the service account setup in that chapter. Real shops must resolve membership on the server for each identity.

## Preview the deployment

Use terminal B to check a rollout plan offline with a sample service and revision.

```bash
forest deploy render --service srv-shop --revision 0123456789abcdef0123456789abcdef01234567 --json
```

The plan identifies `srv-shop` and the required credential. It sends no deployment request. Stop the local server and clear `FOREST_SDK_PASSWORD_HASH`. Before deploying a real revision, check the following.

1. Build `./cmd/forestapp` and `./cmd/forestmigrate` with the same Forest source revision. The generated module has a local `replace` directive. Provide that checkout in CI and adjust the path for the builder. Keep local database files, credentials and binaries out of Git.
2. Remove the development account, set `FOREST_ENV=production` and configure [identity](/docs/sdks/identity-providers) and [shared sessions](/docs/sdks/shared-sessions). Use a persistent SQLite volume for a single instance. For a shared database, select its dialect and review a new migration plan before moving any data.
3. Run the reviewed migration once. Start the API with the host's `PORT` and leave `FOREST_ADDR` unset. Route traffic only after `/ready` returns 200. Check a signed-in request, an unsigned denial and tenant isolation on staging.
4. Use the actual pushed revision and existing service in [cloud deployments](/docs/cli-deployment/cloud-deployments). Review the target before applying the plan. After rollout, repeat the checks against the new service.

Continue with [a frontend using this contract](/docs/sdks/universal-sdk) or [invalidate an order list after a change](/docs/sdks/sdk-services#follow-a-committed-order-change).
