# Register accounts and send recovery codes

A customer signs up on a laptop, opens their email on a phone and enters the code on the laptop. The two requests can reach different servers. Forest keeps accounts and queued messages in SQL. The [shared session store](/docs/sdks/shared-sessions) holds the one-use challenges, so any replica can finish verification.

Use the built-in directory for a single organization and role per account. If people belong to several shops, connect your membership tables through the [identity callbacks](/docs/sdks/identity-providers#run-a-complete-account-lifecycle).

## Configure a generated shop

Start with a generated application from Forest v0.7.0. This example uses Redis for sessions, PostgreSQL for accounts and Resend for delivery. To put sessions in SQL as well, select `FOREST_SESSION_DRIVER=sql` and supply the [session database settings](/docs/sdks/shared-sessions#postgresql-mysql-or-sqlite). You can change to [Mailgun or another provider](/docs/sdks/email-providers) without editing the signup form.

```bash
unset FOREST_SDK_EMAIL FOREST_SDK_PASSWORD_HASH FOREST_API_TOKEN
export FOREST_ENV=production
export FOREST_SDK_SERVICES=1
export FOREST_SESSION_DRIVER=redis
export FOREST_SESSION_NAMESPACE=shop-production
export FOREST_SDK_ACCOUNTS=sql
export FOREST_ACCOUNT_DATABASE=postgres
export FOREST_APP_NAME="Forest Shop"
export FOREST_MAIL_PROVIDER=resend
export FOREST_MAIL_FROM="Forest Shop <accounts@shop.example>"
```

Replace the example sender with a verified address. Set the following secrets for the migration job and every replica. Keep them out of frontend bundles, repository files and CI output.

| Secret | What to supply |
| --- | --- |
| `FOREST_SESSION_REDIS_URL` | Private address of the shared Redis primary with TLS and credentials. Omit for SQL sessions. |
| `FOREST_ACCOUNT_DATABASE_URL` | Writable SQL connection for accounts and mail. Defaults to `DATABASE_URL`. |
| `RESEND_API_KEY` | Sending key scoped to the verified domain. |
| `FOREST_ACCOUNT_MAIL_KEY` | Generate once with `forest sdk auth mail-key`. Save its output directly in the secret manager. All replicas must decrypt the same queued messages. |

You can also select `mysql` or `sqlite`. Without `FOREST_ACCOUNT_DATABASE` the project dialect applies. Use a private database or schema per application and environment. The session namespace separates queued messages and session records. **Accounts share the entire account table.** Never expose these internal tables through an API or a generated model.

## Provision and start

Run the migration in a deployment job with permission to create tables. Run the check again with the application's runtime credentials.

```bash
forest sdk auth migrate
forest sdk auth check
go run ./cmd/forestapp
```

The migration creates `forest_sdk_accounts` and `forest_sdk_mail`, plus `forest_sdk_sessions` when SQL sessions are selected. The check probes storage and validates local mail settings. It does not exercise an external provider. Each running server starts a delivery worker. No separate queue service is needed.

## Wire up the forms

Use the `shop` client from the [universal SDK](/docs/sdks/universal-sdk). Call one function for each form submission. After signup, show the same message for every accepted address, such as “Check your inbox for a verification code if this address is eligible.”

```ts
import { shop } from "./shop"

export function register(email: string, password: string) {
  return shop.auth.signUp({ email, password })
}

export async function confirm(code: string) {
  await shop.auth.verifyEmail(code.trim())
  // Show the sign-in form. Verification does not start a session.
}

export function signIn(email: string, password: string) {
  return shop.auth.signIn({ email, password })
}

export function requestReset(email: string) {
  return shop.auth.forgotPassword(email)
}

export async function reset(code: string, newPassword: string) {
  await shop.auth.resetPassword(code.trim(), newPassword)
  // Clear private UI state and ask the customer to sign in again.
}
```

Passwords must contain 15–1024 characters. Use `ValidatePassword` for additional policy. Re-registering a pending address replaces the pending password and invalidates its previous verification code. Verified or disabled accounts cannot be overwritten by signup.

For passwordless login call `shop.auth.sendMagicLink(email)`, then `shop.auth.verifyMagicLink(code)`. The built-in message contains a code the recipient can paste into the app. Codes expire five minutes after the request and can be used once, only for the intended action. Keep them out of URLs, logs and analytics. A successful reset invalidates earlier recovery and magic codes and revokes all devices. Follow the [OWASP password recovery guidance](https://cheatsheetseries.owasp.org/cheatsheets/Forgot_Password_Cheat_Sheet.html) when designing the surrounding forms and abuse controls.

## Grant access after verification

Signup grants no tenant or role. A trusted administrator must confirm the customer's membership before granting access. For example, a PostgreSQL admin service can bind the verified account ID as `$1` and check that exactly one row changed.

```sql
UPDATE forest_sdk_accounts
SET tenant_id = 'north', role = 'support'
WHERE id = $1 AND verified = 1 AND disabled = 0;
```

Have the customer sign in again for the new organization. Existing access tokens carry a permissions snapshot. For actions that require immediate enforcement, check current membership on the server before allowing the operation.

## Test delivery and handle failures

Run the two-server test from the framework checkout. It exercises registration, verification, session rotation and recovery with a private test mailbox.

```bash
go test -race -count=1 -run TestSharedAuthLifecycle -v ./blueprint/services
```

Before launch, send a signup to a mailbox you control through the configured provider. Verify on a different replica, sign in on two devices, reset the password and confirm that both old sessions are rejected.

| Symptom | Check |
| --- | --- |
| The form succeeded but no email arrived | Check sender verification, the provider's delivery log and the worker's sanitized errors. An unknown recovery address receives the same public response as an eligible one. |
| Messages accumulate | Check the age of pending rows, SQL write access, the session store, encryption keys and provider quota. Workers retry transient failures with increasing delays up to one minute until expiry. |
| A duplicate arrived | A worker can stop after provider acceptance and before deleting its leased row. A retry reuses the same code. Only one redemption can succeed. |
| A valid-looking code fails | Check expiry, earlier use, re-registration, resets and matching session namespaces across replicas. Request a fresh code. |

To rotate encryption keys, first deploy `old,new` in `FOREST_ACCOUNT_MAIL_KEY` to every worker, then deploy `new,old`. The first key encrypts new messages. Keep the previous key until all messages written with it have drained or expired. Remove it in a final rollout.
