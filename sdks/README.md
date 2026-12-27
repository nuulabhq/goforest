# Forest client SDKs

This workspace builds a local ESM package for browsers, servers, workers and React Native. It also holds the integration tests for the Go-generated contract. Forest v0.8.0 includes typed plugin actions in the SDK preview. Download [the packaged SDK](https://github.com/nuulabhq/goforest/releases/download/v0.8.0/forest-sdk-0.1.0-dev.1.tgz) or build it locally.

## Build and test

Run these commands from the Forest repository root with Go 1.26+, Node 24 and the pnpm version pinned in `sdks/package.json`.

```sh
make cli
pnpm --dir sdks install --frozen-lockfile
pnpm --dir sdks build
pnpm --dir sdks types
pnpm --dir sdks test
pnpm --dir sdks bench
pnpm --dir sdks/bundle pack --pack-destination "$PWD/sdks"
```

Install the resulting `forest-sdk-0.1.0-dev.1.tgz` in a frontend project. The archive exposes `@forest/sdk` plus optional subpaths. UI framework peers are optional. The full development workspace contains separate `@forest/client`, `@forest/auth`, `@forest/realtime`, `@forest/storage` and `@forest/sdk` packages.

To install the published archive directly in a frontend, run the following command from the frontend project.

```sh
pnpm add https://github.com/nuulabhq/goforest/releases/download/v0.8.0/forest-sdk-0.1.0-dev.1.tgz
```

Use [the plugin client](../docs/content/batteries-ecosystem/11-plugin-clients.md) to bind a reviewed `sdk/actions.ts` contract with `createPlugin` from `@forest/sdk/plugins`. The host application checks permissions for each action.

## Generate the contract

In the application containing a reviewed `forest.yaml`, set `FOREST_DIR` to this checkout.

```sh
"$FOREST_DIR/bin/forest" generate sdk --dry-run --forest-dir "$FOREST_DIR"
"$FOREST_DIR/bin/forest" generate sdk --verify --forest-dir "$FOREST_DIR"
"$FOREST_DIR/bin/forest" sdk validate --forest-dir "$FOREST_DIR"
```

Use `--all` on `generate sdk` to add Swift, Kotlin Multiplatform and Dart. Use `sdk sync --target swift` to add one native package later. The builder preserves earlier targets, reviews all generated files and leaves application-owned service hooks in place.

## Authenticate a request

Follow the [local account setup](../docs/content/sdks/03-sdk-services.md) and put the generated `sdk/forest.generated.ts` beside the frontend entry point. For a browser, proxy the service paths to the same origin. Construct a separate client per request on the server.

```ts
import { createForest } from "@forest/sdk"
import { schema } from "./sdk/forest.generated"

const shop = createForest({ schema })
export async function paidOrders(email: string, password: string) {
  await shop.auth.ready()
  await shop.auth.signIn({ email, password })
  return shop.orders.findMany({
    where: { status: "paid" },
    include: { customer: true },
  })
}
```

Sessions default to memory. When the user signs out, call `await shop.auth.signOut()`. Release listeners with `shop.dispose()` when closing the app or completing a server request. Use a verified account and tenant on the server. A client-side role check controls UI visibility only.

- [SDK guide and first authenticated query](../docs/content/21-sdks.md)
- [Authentication, registration, MFA, SSO, passkeys and device sessions](../docs/content/sdks/05-identity-providers.md)
- [SQL accounts and queued verification codes](../docs/content/sdks/07-account-mail.md)
- [Resend, Mailgun and other email providers](../docs/content/sdks/08-email-providers.md)
- [Shared Redis and SQL sessions](../docs/content/sdks/06-shared-sessions.md)
- [SQLite registration, password reset and private test mailbox](../examples/sdkaccounts/README.md)
- [Typed queries, adapters, SSR, offline replay and cache isolation](../docs/content/sdks/01-universal-sdk.md)
- [Filtering, relationship queries, pagination and idempotency](../docs/content/sdks/02-advanced-queries.md)
- [Realtime and storage](../docs/content/sdks/03-sdk-services.md)
- [Native and cross-platform mobile clients](../docs/content/sdks/04-native-sdks.md)

## Maintain the test fixture

`tests/shop.yaml` matches the shop guide. `tests/app.test.mjs` builds the checkout CLI, generates the clients in a temporary application, compares the generated TypeScript with `tests/forest.generated.ts`, migrates SQLite and tests sign-in through sign-out over REST and GraphQL. If the public contract changes intentionally, generate in a disposable application, review the diff and copy only the new TypeScript fixture here. The benchmark measures requests through a mocked transport and gzipped browser bundle sizes. It makes no claim about server throughput.
