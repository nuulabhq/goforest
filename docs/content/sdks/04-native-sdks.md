# Build a mobile client with Swift, Kotlin or Dart

Use the [shop blueprint](/docs/cli-deployment/generated-apis) to display a customer’s orders, keep the last result available offline and save a change when the device reconnects. The generated packages work independently. You can share a Go backend across a SwiftUI app, a Kotlin app and a Flutter app without running JavaScript on the device.

## Generate the package for your app

Run the matching command from the directory containing `forest.yaml`. Use the [v0.7.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli) for these commands.

```bash
forest sdk inspect --model Customer
forest generate sdk --target swift
forest generate sdk --target kotlin
forest generate sdk --target dart
```

`forest generate sdk --all` also includes the [TypeScript SDK](/docs/sdks/universal-sdk). Keep your UI, device integrations and secrets outside the generated directories.

| App | Add the local dependency | Check the package |
| --- | --- | --- |
| SwiftUI or UIKit | In Xcode, add `sdk/swift` as a local package and link the `ForestClient` product. The package targets iOS 15+, macOS 12+, tvOS 15+ and watchOS 8+. | `cd sdk/swift && swift build` |
| Kotlin Multiplatform | Include `sdk/kotlin` as a Gradle subproject and depend on it from your app. The module has JVM, iOS device, Apple Silicon iOS simulator and macOS ARM64 targets. It uses Ktor with OkHttp on JVM and Darwin on Apple. | `cd sdk/kotlin && gradle compileKotlinJvm` with a JDK 21 toolchain |
| Flutter or Dart VM | Add `forest_client` as a path dependency pointing at `sdk/dart` in the app’s `pubspec.yaml`. Run `flutter pub get` in the Flutter app. | `cd sdk/dart && dart pub get && dart analyze` |

Use HTTPS on a device. A phone’s `localhost` points to the phone. Use an address the device can reach and a certificate it trusts. Supply the API origin without `/api`. When the blueprint exposes both transports the native packages use REST. A GraphQL-only blueprint generates the same methods with GraphQL operations. Authentication, events and files use their HTTP endpoints in both cases.

## Load a customer’s orders

These examples expect the shop API with [SDK services](/docs/sdks/sdk-services) enabled, an admin account and an existing customer. The caller supplies credentials from a sign-in form. An app with an existing bearer token can instead pass `token` to the constructor and manage renewal itself. Use one long-lived client per signed-in account.

### Swift

Call the actor from an asynchronous task. For a SwiftUI view, pass the client into the view and start reads in `.task`.

```swift
import ForestClient

let client = try ForestClient(baseURL: "https://shop.example.com")
_ = try await client.signIn(email: email, password: password)
let page = try await client.customers.list(limit: 10, cursor: "", maxAge: 60)
if let customer = page.items.first {
    let orders = try await client.customers.relatedOrders(String(customer.id))
    for order in orders.items { print(order.status, order.total) }
}
```

### Kotlin

Run the suspending calls in a lifecycle-bound coroutine. Close the client when its owner is disposed.

```kotlin
import forest.*

val client = ForestClient("https://shop.example.com")
client.signIn(email, password)
val page = client.customers.list(limit = 10, cursor = "", maxAgeMillis = 60_000)
page.items.firstOrNull()?.let { customer ->
    val orders = client.customers.relatedOrders(customer.id.toString())
    orders.items.forEach { println("${it.status} ${it.total}") }
}
```

### Flutter and Dart

Use the returned future from a view model or state manager. Close the client with `client.close()` when disposing of its owner.

```dart
import 'package:forest_client/forest.dart';

final client = ForestClient('https://shop.example.com');
await client.signIn(email, password);
final page = await client.customers.list(
  limit: 10, cursor: '', maxAge: const Duration(minutes: 1),
);
if (page.items.isNotEmpty) {
  final id = page.items.first.id.toString();
  final orders = await client.customers.relatedOrders(id);
  for (final order in orders.items) {
    print('${order.status} ${order.total}');
  }
}
```

### Read the generated contract

`CustomerRecord` exposes readable fields. `CustomerFilter` supports equality checks. `CustomerPatch` only accepts writable fields. A missing patch field keeps its value. Nullable fields have explicit clearing methods. Use strings for path IDs and keep exact decimals such as `"12.50"` as strings. For a composite key, pass its components in primary key order separated by commas.

- `customers.get(id)` returns a record or a missing result. `customers.relatedOrders(id)` returns a page. `orders.relatedCustomer(id)` returns one related record or a missing result.
- `orders.list` accepts `filter`, `sort` and an advanced JSON predicate. To start cursor pagination use an empty cursor. Reuse `nextCursor` with the same query until `hasMore` is false. Use `limit` and `offset` for nested pages. See [advanced queries](/docs/sdks/advanced-queries).
- `create`, `update` and `delete` appear when the model supports them. The server still checks the current role, tenant and ownership. A support user in the shop can read a customer but receives a permission error when following the orders relation. Show an access message instead of treating that error as an empty order history.

## Sign up and recover an account

Enable the server’s accounts adapter and delivery callback. All three packages expose the same four methods. Swift labels the arguments as shown below. Kotlin and Dart take the values in the same order.

| Screen | Swift call | What happens next |
| --- | --- | --- |
| Register | `try await client.signUp(email: email, password: password)` | Show a neutral message asking the user to check their inbox. |
| Confirm email | `try await client.verifyEmail(token: verificationToken)` | After verification, call `signIn` to start a session. |
| Forgot password | `try await client.forgotPassword(email: email)` | Show the same message for registered and unregistered addresses. |
| Choose a new password | `try await client.resetPassword(token: resetToken, password: newPassword)` | A successful reset revokes sessions. Return to sign-in. |

Handle each token only on its intended callback path. Registration and recovery tokens are single use. The `verifyLink` helper handles passwordless sign-in links. Keep account verification and reset flows separate from passwordless sign-in. A successful password reset clears the saved session and holds unsent edits for review after sign-in.

## Restore a session on launch

The default client keeps state in memory. For persistence, provide a protected vault before calling `restore()`. The vault contains the managed session, cached reads and queued writes. Use one app-private file per API and account. Exclude it from backups, and avoid sharing a file between running clients.

```swift
import Foundation
import ForestClient

let directory = try FileManager.default.url(
    for: .applicationSupportDirectory, in: .userDomainMask,
    appropriateFor: nil, create: true
)
let vault = try ForestAppleVault(
    service: "com.example.shop", account: "primary",
    file: directory.appendingPathComponent("shop.state")
)
let client = try ForestClient(baseURL: "https://shop.example.com", vault: vault)
try await client.restore()
if await client.user == nil {
    _ = try await client.signIn(email: email, password: password)
}
```

`ForestAppleVault` keeps a device-only encryption key in Keychain and writes an encrypted file. Unlock the device before restoring. On JVM, use `ForestJvmVault(file) { loadKey() }` with a private `Path` and an AES key from the OS key store. A Kotlin/Native app implements `ForestVault` with its platform’s storage APIs. In Dart, import `package:forest_client/forest_io.dart` and use `encryptedFileVault(file, loadKey)`. The callback returns the same protected 32-byte `SecretKey` on every launch. Keep the key separate from the encrypted state. Device unlock and biometric prompts belong in the platform key provider.

Managed sessions refresh before expiry. A network failure or HTTP 503 keeps the session and unsent work available for retry. A rejected refresh (401 or 403) or an authenticated request returning 401 clears the local session, cached reads and subscription cursors. Remove previously rendered private content from the screen, stop the old subscriptions and ask the user to sign in again. A 403 on an ordinary request clears cached reads and leaves the session active.

Call `signOut()` when ending a session. Resolve pending work first when possible. Remaining edits are held in the same vault, which must stay private to that account. A static bearer token and a managed vault are separate authentication modes. A fixed-token client keeps edits only in memory.

## Work offline and reconcile changes

A positive maximum age caches a successful read. While online, the default is a fresh request. Offline, a matching cached read can outlive its normal freshness window. Show that the result may be stale. An uncached read fails offline. A successful mutation invalidates cached reads.

Sign in and enable server-side idempotency before queueing writes. Use a unique key for each user action. The queue stores the request and key together, so a retry of the same action can retrieve its original result. Ordinary mutation calls send immediately. The explicit `enqueue` methods let the UI distinguish pending edits from acknowledged changes.

```swift
try await client.lifecycle(online: false, active: true)
let key = UUID().uuidString
try await client.orders.enqueueUpdate("42", OrderPatch(status: "paid"), key: key)
let pendingCount = await client.pending

// When the network returns and the app is in the foreground
try await client.lifecycle(online: true, active: true)
```

Forward connectivity and foreground changes from the app. Use SwiftUI scene phase and a network monitor, Android lifecycle and connectivity callbacks, or Flutter’s `AppLifecycleListener` and a connectivity adapter. The client only knows the state supplied by the app. Returning online and active runs `sync()` in insertion order.

1. Keep queued actions visible until the server acknowledges them. The queue accepts at most 100 pending changes.
2. If the network fails, retry `sync()` when connectivity recovers. A server rejection or expired replay window leaves the failed item at the front.
3. A 409 can mean the original operation is still running. Wait before retrying. A 422 can mean a key was reused for different input. For a conflict, load the latest server record, let the user review it, then pass the matching `firstPendingKey` to `discard`. Submit any revised action with a fresh key and resume sync. A key protects against duplicate execution. It cannot decide how to merge two edits.
4. The default replay window is 23 hours. Set `replayWindowSeconds` below the server’s idempotency retention period. Review older entries manually before resubmitting.

### Review edits after a permission change

Suppose an admin queues an order update offline. Before they reconnect their role changes to support. Once the client learns about the change, it clears cached records and pauses the queue. The same protection applies when the session ends. Neither a new sign-in nor a return to the original roles automatically releases those edits.

- For the original account and tenant, `reviewRequired` is true and `pending` includes held edits. A different account or tenant sees zero pending edits and cannot discard or replay them.
- `heldKeys` contains the ordered idempotency keys only when the original permissions match. Use them to identify actions in the app’s private local history and ask the user to review the entire queue. An empty list with `reviewRequired` means the original permissions are unavailable. The user can wait or explicitly discard the queue with `discardHeld()`.
- After confirmation, pass the first reviewed key to `resumePending`. This releases the **whole queue**. Call `sync()` to submit the edits with their original keys. To remove only the first edit, use `discard(key)` instead. New edits cannot enter a held queue.

Swift and Dart expose `reviewRequired`, `pending`, `firstPendingKey` and `heldKeys` as properties. Kotlin exposes suspending functions with the same names. In Swift, run this code only from the confirmation action after reviewing the list.

```swift
if let first = await client.heldKeys.first {
    try await client.resumePending(first)
    try await client.sync()
}
```

## Receive updates and resume an upload

`poll` returns one batch of events. `watch` wraps foreground polling as a Swift async stream, Kotlin Flow or Dart Stream. The first poll establishes the cursor. On reset, reload the whole view because earlier events may have fallen outside retention. On invalidation, reload the visible list. Cancel the consumer with its screen or session.

Each distinct set of channels has its own cursor. Reading orders cannot advance the chat subscription. Channel order and duplicate names have no effect. If two screens consume the same set independently, give each a stable `subscription` name. The client keeps up to 100 cursor entries. A new or evicted subscription starts with a reset, as does the first poll after upgrading from a client with a single shared cursor.

```kotlin
client.watch(channels = listOf("orders"), subscription = "order-list").collect { event ->
    // Hand the event to the view model and refresh affected records.
    handleOrderEvent(event)
}
```

For small files use `upload` and `download`. For a resumable upload, persist the upload ID and keep the original bytes available. On retry, pass the same ID and bytes to `resumeUpload`. The client checks the server offset and sends the remaining chunks.

```swift
let uploadID = try await client.startUpload(
    "private", "receipts/42.jpg", size: photo.count, contentType: "image/jpeg"
)
_ = try await client.resumeUpload(uploadID, data: photo) { sent in
    print("Uploaded", sent, "bytes")
}
```

Call `abortUpload` to cancel. If an upload has expired, start a new one. The helper takes the original file in memory. Apps that need background execution must schedule work through the operating system. Treat a `signedURL` as a temporary credential.

## Connect device features

- Configure verified HTTPS app links in the OS. Pass the received URL and a fixed, trusted callback URL to `verifyLink`. The helper expects a single `token` query parameter. Discard the URL after use and keep it out of analytics.
- Use `begin` and `complete` with the device’s authentication UI for [identity providers](/docs/sdks/identity-providers). The app owns the browser or passkey prompt. Pass the second factor when the provider requires it.
- After the OS issues a push token, call `registerPush` and repeat on rotation. Configure the server’s push registration handler and a delivery provider separately. Use `devices` and `revokeDevice` for session management.

## Keep clients in sync

Run `forest sdk diff` after a blueprint change. Regenerate the affected package, inspect the diff and rebuild the consuming app. A removed writable field should produce a compile error where the app still sets it.

```bash
forest sdk sync --target swift
forest sdk validate
```

In the Forest checkout, run `FOREST_TEST_MOBILE=1 go test -count=1 -v ./blueprint/mobile` with Swift, Gradle, a JDK and Dart installed. To test just one client, add `-run '^TestMobileLive$/^swift$'` before the package path, replacing `swift` with `kotlin` or `dart` as needed.

The native CI jobs generate clients in temporary directories and run them against a local Forest server with SQLite over REST and GraphQL. The suite exercises a lost acknowledgement after commit, a temporary outage, a rejected refresh, role changes, vault restoration and interleaved subscriptions. Test OS permissions, app links, hardware keys, background restrictions and push delivery on the devices you ship.
