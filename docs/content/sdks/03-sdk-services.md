# Sign in, follow orders and upload a receipt

Give the [shop API](/docs/cli-deployment/generated-apis) a local user. Watch for an order to change in a second window, upload a private receipt and share it through a short-lived link. The same HTTP endpoints serve the TypeScript and [mobile clients](/docs/sdks/native-sdks).

## Enable the services in a generated app

Start in the migrated shop directory with the v0.7.0 CLI on your path. Stop the previous server first. The password helper prompts for a temporary password of 15 to 1,024 characters. Choose one you'll remember for the next step.

```bash
forest generate sdk --dry-run
forest generate sdk --verify
export FOREST_SDK_SERVICES=1
export FOREST_SDK_EMAIL=clerk@example.test
FOREST_SDK_PASSWORD_HASH="$(forest sdk password-hash)"
export FOREST_SDK_PASSWORD_HASH
export FOREST_SDK_ROLES=admin
export FOREST_TENANT_ID=north
export DATABASE_URL="$PWD/shop.db"
export FOREST_STORAGE_DIR="$(mktemp -d)"
go run ./cmd/forestapp
```

The SDK routes are opt-in. Without `FOREST_SDK_SERVICES=1`, `GET /auth/user` returns 404. With services enabled, a request without credentials returns 401. Check this from a second terminal.

```bash
curl -i http://127.0.0.1:8080/auth/user
```

The email and digest enable **one development account**. Its ID stays `development` even when the email changes. Remove both settings before installing your own login provider. Keep service tokens and password hashes on the server. Use a same-origin proxy when developing in a browser, or configure CORS for the specific application origin.

## Connect a user

Follow the [TypeScript setup](/docs/sdks/universal-sdk) for the local `@forest/sdk` package. The example imports the three services directly so you can use them with an existing data client. With `createForest` you can use `client.auth`, `client.realtime` and `client.storage` instead.

```ts
import { createAuth, createRealtime, createStorage } from "@forest/sdk"

const baseURL = "http://127.0.0.1:8080"
const auth = createAuth({ baseURL })
const realtime = createRealtime({ baseURL, token: auth.token })
const storage = createStorage({ baseURL, token: auth.token })

async function login(password: string) {
  await auth.signIn({ email: "clerk@example.test", password })
  const user = await auth.user()
  return { id: user.id, shop: user.tenant_id, roles: user.roles }
}
```

Call `login` from a form. Expect `development`, `north` and `["admin"]`. Pass `auth.token` as a function so that later requests use the latest credential. Keep one client per application in the browser and create a fresh client per request on the server. Never embed the session in page HTML.

By default, session state stays in memory. An optional `store` provides `read()` and `write(sessionOrNull)`. Supply a protected store and await `auth.ready()` before checking `auth.getSession()` after startup. Set `channel` to a unique app name to coordinate browser tabs that share a store. Tabs exchange change notifications. The credentials stay in the store.

The default access lifetime is 15 minutes. Calling `token()` in the last 30 seconds renews access. Concurrent calls on one client share a refresh. Using an old refresh token again revokes that device's session. Sign in again after 30 days, or sooner if a device is revoked.

```ts
const devices = await auth.devices()
for (const device of devices) {
  if (!device.current) await auth.revokeDevice(device.id)
}
```

For registration, password recovery, magic links, organization membership, MFA and passkeys, configure [identity providers](/docs/sdks/identity-providers). The server owns role assignments, verification and delivery. The development account alone cannot create new users.

## Follow a committed order change

Start the subscription after signing in. From another terminal, update an order using the [generated API](/docs/cli-deployment/generated-apis) with an admin account in `north`. The first message asks for a fresh read. A successful update then delivers an invalidation for `Order`. A rejected write produces no invalidation.

```ts
const stop = realtime.subscribe(event => {
  if (event.event === "reset") console.log("Reload visible orders")
  if (event.event === "invalidate" && event.model === "Order") {
    console.log("Reload orders after", event.action)
  }
})
```

Replace the log calls with your data client's refetch function. The invalidation contains the model and action. The server checks read policy and tenant before delivery and omits row contents. Always fetch the record through the authorized API. A support account from the shop guide only receives customer changes.

| Transport | How to choose it | What happens on the wire |
| --- | --- | --- |
| Server-sent events | Default | One fetch stream with a bearer header. The client falls back to polling if the response has no readable stream. |
| WebSocket | `transport: "websocket"` | An authenticated POST issues a single-use socket ticket valid for 15 seconds. Keep ticket URLs out of logs. |
| Polling | `transport: "poll"` | `GET /realtime/poll` returns an event array and a `Forest-Cursor` response header. The default interval is three seconds. |

The first subscriber opens the connection. The last unsubscribe releases it. Use `realtime.setOnline(false)` when suspending the app and `setOnline(true)` on resume. Reconnects carry the last cursor. Each process retains 256 events. An unknown or expired cursor causes a `reset`, so a client can recover even if a change was missed.

### Plan for many subscribers

A connected SDK stream checks its account once per second while idle, and rechecks the current device, expiry, access proof and permissions before each event batch. Forest reuses the device locator from the authenticated handshake. Session state still comes from the shared store. A private change wakes listeners in that tenant. Public invalidations and broker resets can wake everyone. Size the session store for periodic checks plus event traffic. Test revocation on another replica while the client stays connected.

## Allow an order desk channel

By default, channel requests are denied. In `internal/foresthooks/services.go`, add the following inside `ConfigureServices(opts *services.Options)` before `return nil`. Import `context`, `errors`, `slices` and `github.com/nuulabhq/goforest/blueprint/api`. Restart the app after changing the hook.

```go
opts.AuthorizeChannel = func(_ context.Context, p api.Principal, name, action string) error {
    if p.ID != "" && p.TenantID != "" && name == "order-desk" && slices.Contains(p.Roles, "admin") {
        switch action {
        case "listen", "broadcast", "typing", "presence":
            return nil
        }
    }
    return errors.New("order desk access denied")
}
```

Open the channel in two signed-in windows. Wait for the connection to reach `connected`, then send a message from either window.

```ts
const desk = realtime.channel("order-desk")
const leave = desk.listen(event => {
  console.log(event.event, event.data?.sender, event.data?.payload)
})

await desk.presence({ state: "available" })
await desk.typing(true)
await desk.broadcast({ message: "Ready to pack" })
await desk.typing(false)
```

The server sets the sender and scopes delivery to one tenant. Treat payloads as untrusted. Presence and typing are transient messages. Expire stale indicators in your UI. Use persistent records for assignments or order status.

The integrated client resets channels when the account, organization or roles change. With standalone clients, call `realtime.reset()` on those changes. It discards the resume cursor, removes channel callbacks and cancels in-flight channel sends. Join the authorized channels again with new channel handles.

## Save a private receipt

A storage bucket belongs to one account in one tenant. Another user in the same shop cannot retrieve the object through their own bucket. The upload key is relative to the bucket. Use simple paths such as `orders/123/receipt.png` without leading slashes or parent directories.

```ts
const receipts = storage.bucket("receipts")
const key = "orders/123/receipt.png"

async function saveReceipt(file: File, uploadID?: string) {
  return receipts.upload(key, file, {
    resumable: true,
    uploadID,
    onCheckpoint: progress => console.log(progress.id, progress.offset),
    onProgress: fraction => console.log(Math.round(100 * fraction), "%"),
  })
}
```

Choose a PNG file and call `saveReceipt(file)`. In an app, save the checkpoint ID with the account, tenant, key and a fingerprint of the source file. After interruption, call `saveReceipt(file, savedID)` with **the same bytes**. The client requests the server's offset and resumes there. Matching sizes alone cannot prove that two files are identical.

```ts
const entries = await receipts.list("orders/123/")
const original = await receipts.download(key)
const thumbnail = await receipts.download(key, { width: 240 })
const link = await receipts.signedUrl(key, { expiresIn: 60 })
```

The preview is a JPEG. Resizing accepts JPEG or PNG sources up to 16 MiB and 12 million pixels, with output dimensions up to 2,048 pixels per side. Request a single dimension to preserve aspect ratio. Anyone with `link` can read the object for 60 seconds, including after sign-out. Choose a lifetime of 1 to 3,600 seconds. Set `FOREST_PUBLIC_URL` to the externally reachable HTTPS origin behind a proxy.

| Operation | Behavior |
| --- | --- |
| `receipts.upload(key, file)` | One PUT by default. Progress reports completion. The default size limit is 32 MiB. |
| `receipts.status(id)` | Read the committed offset for a pending upload. Parts default to 1 MiB and can be up to 4 MiB. |
| `receipts.abort(id)` | Discard temporary data. Unfinished uploads also expire after an hour. |
| `receipts.stream(key)` | Return the response body for incremental reads. |
| `receipts.delete(key)` | Delete the stored object. |

## Move beyond a single process

Keep custom policy in `ConfigureServices`. The generator preserves this hook. Choose storage and delivery behavior before deploying.

- **Private files.** Without `FOREST_STORAGE_DIR`, the default disk lives in memory. Set `opts.Disk` to a persistent `storage.Disk` for shared files. Use `AuthorizeFile` for bucket and key access, `ValidateFile` for content checks and `MaxUploadBytes` for the size limit. Configure quotas on the backing store. Finalizing an upload buffers the file for validation.
- **Direct uploads.** Enable `AllowDirectUpload` only for a disk that supports signed PUTs. `uploadDirect` sends bytes directly to that origin. Enforce size, CORS and content policy there. A configured `ValidateFile` disables this route. Supply `SignDownload` to delegate link signing to a CDN.
- **Multiple servers.** Set `opts.Redis` and a unique `opts.RedisChannel` per environment to distribute events. Configure [Redis or SQL sessions](/docs/sdks/shared-sessions) separately for credentials, one-use challenges and tickets. The default memory store loses them on restart. Keep default signed links and unfinished uploads on their issuing instance. Redis Pub/Sub offers no durable delivery.
- **External writers.** A direct SQL change bypasses the generated API. After commit, an outbox worker can call `svc.Invalidate(ctx, "Order", "north", "refresh")` and retry if publishing fails. Keep a durable audit log separately.

When leaving the application, release subscriptions, revoke the session and close both clients.

```ts
leave()
stop()
realtime.close()
await auth.signOut()
auth.close()
```

To use the same backend from a phone, continue with [Swift, Kotlin or Dart](/docs/sdks/native-sdks).
