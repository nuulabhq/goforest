# Forest SDKs

Build one shop API in Go, then use it from a storefront, a server-rendered order history and a mobile app. The examples here follow a single order from sign-in through payment, shipping and a private receipt.

For a first project, [build a shop from schema to deployment](/docs/learn/shop). Follow one order through REST and GraphQL, sign in as another tenant and verify isolation. The tutorial requires a source checkout.

## Choose your client

| What you are building | Start here | What you get |
| --- | --- | --- |
| A React, Vue, Angular, Solid or Svelte app | [Universal TypeScript SDK](/docs/sdks/universal-sdk) | Typed queries, a shared cache and adapters for each framework |
| A Noxid app | [Native Noxid resources](/docs/sdks/universal-sdk#noxid) | Call `get` and `findMany` directly from a `.nox` view using the public JSON schema |
| Server-rendered pages, workers or plain JavaScript | [Server rendering and hydration](/docs/sdks/universal-sdk#render-on-the-server-without-sharing-accounts) | Per-request clients and snapshots for a single identity |
| A React Native or Expo app | [Offline writes and mobile events](/docs/sdks/universal-sdk#work-offline-and-resume-safely) | The TypeScript client with connectivity, deep-link and app lifecycle callbacks |
| SwiftUI, Kotlin Multiplatform or Flutter | [Swift, Kotlin and Dart packages](/docs/sdks/native-sdks) | Generated native clients, session storage and resumable transfers |
| An existing app with its own data layer | [Auth, realtime and storage](/docs/sdks/sdk-services) | Individual services you can use independently |

For an API you wrote by hand, see [connect any frontend](/docs/http-controllers/frontends). The generated clients below use a [Blueprint](/docs/cli-deployment/blueprints) to discover the contract.

## Generate a client from the shop

Use the [v0.8.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli). Follow [the shop setup](/docs/cli-deployment/generated-apis) through the migration step. From the application directory containing `forest.yaml`, inspect the order fields and preview the TypeScript client.

```bash
forest sdk inspect --model Order --json
forest generate sdk --dry-run
forest generate sdk --verify
forest sdk validate
```

Look for `sdk/forest.generated.ts` and `sdk/forest.schema.json`. The order contract includes `status`, `total` and the `customer` relationship. Forest derives the tenant from the caller, so `tenant_id` stays off the form. If a field is missing, check the model’s read policy before regenerating.

For just one native target, add `--target swift`, `--target kotlin` or `--target dart` to the generation command. Use `--all` on `forest generate sdk` to produce all four targets. Review the whole preview because generation also updates the server files that implement the contract.

## Read the first paid order

[Install the local TypeScript package](/docs/sdks/universal-sdk#generate-and-install-the-client), then [enable SDK services and create a local account](/docs/sdks/sdk-services#enable-the-services-in-a-generated-app). Run the example after a form supplies the credentials. This browser client uses a same-origin proxy to the shop.

```ts
import { createForest } from "@forest/sdk"
import { schema } from "./sdk/forest.generated"

const shop = createForest({ schema })

export async function firstPaidOrder(email: string, password: string) {
  await shop.auth.ready()
  await shop.auth.signIn({ email, password })
  const page = await shop.orders.findMany({
    where: { status: "paid" },
    include: { customer: true },
    orderBy: { id: "asc" },
    limit: 1,
  })
  return page.items[0] ?? null
}
```

An empty shop returns `null`. [Create a customer and a paid order](/docs/sdks/universal-sdk#sign-in-and-fetch-related-records), then repeat the query to see the customer on the order. A 403 means the server denied the read. Check both models’ permissions and the caller’s active organization.

Continue with [relationships and cursor pagination](/docs/sdks/advanced-queries). When a second employee ships the order, [subscribe to committed changes](/docs/sdks/sdk-services#follow-a-committed-order-change) and fetch the new row. On sign-out, call `await shop.auth.signOut()` and release subscriptions.

## Move from one account to a deployed app

1. [Connect your identity provider](/docs/sdks/identity-providers) or a user directory. Verify registration, password recovery, MFA and device revocation.
2. [Share sessions across servers](/docs/sdks/shared-sessions) using Redis or a database. Verify that a session created on one server can be revoked from another.
3. [Set up account email](/docs/sdks/account-mail) for verification, password resets and magic links. [Choose a delivery provider](/docs/sdks/email-providers) and test delivery with a private mailbox.
4. [Check contract changes](/docs/sdks/universal-sdk#inspect-and-synchronize-clients) before updating a deployed app. An [MCP agent](/docs/cli-deployment/blueprint-agents#update-sdks-without-sending-the-entire-schema) can inspect a single model and prepare a reviewed update.
