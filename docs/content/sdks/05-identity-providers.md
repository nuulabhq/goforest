# Authentication, MFA and identity providers

A shopper should be able to register, verify an email address, recover a password and sign out a lost phone. An employee might use a company identity provider and switch between two shops. Both need the same answer to a fundamental question. Which orders can this person read **right now**?

This guide uses the [generated shop](/docs/cli-deployment/generated-apis) and the [universal SDK](/docs/sdks/universal-sdk) from Forest v0.7.0. Start with the [development account](/docs/sdks/sdk-services) for a working sign-in. For a hand-written Forest handler, see [guards and Passport](/docs/security-auth).

## Sign in and read a protected order

Run the shop with SDK services enabled. Mount your frontend behind the same origin or proxy `/auth`, `/api` and `/graphql` to the shop. Keep the service account token and the password hash out of the client.

```ts
import { createForest, AuthError } from "@forest/sdk"
import { schema } from "./sdk/forest.generated"

const shop = createForest({ schema })
await shop.auth.ready()

export async function login(email: string, password: string, factor?: string) {
  try {
    await shop.auth.signIn({ email, password, factor })
    const user = await shop.auth.user()
    if (!shop.auth.hasRole("admin")) return { user }
    const page = await shop.orders.findMany({ limit: 1 })
    return { user, order: page.items[0] }
  } catch (e) {
    if (e instanceof AuthError && e.status === 401) {
      throw new Error("Check your sign-in details and try again.")
    }
    throw e
  }
}
```

The local example returns user `development` in shop `north`. An empty order list is expected before the first sale. Change the development role to `support` on the server and restart. Sign in again. That user can read customers, and a direct order request receives 403. Hiding the order button is a user interface choice. The blueprint enforces the policy for every caller, including a caller who skips the SDK.

| Use this method | When you need |
| --- | --- |
| `auth.getSession()` | The current local session, or `null`. Treat the entire value as private. |
| `await auth.user()` | The identity recognized by the session endpoint. |
| `await auth.token()` | A short-lived bearer for another trusted API client. Pass the function to Forest services so they can renew it. |
| `await auth.refreshSession()` | An explicit rotation. Concurrent refresh callers share one request. |
| `auth.onChange(listener)` | Sign-in, rotation, switching and sign-out notifications. Call the returned function when the view unmounts. |
| `await auth.signOut()` | Clear local identity and ask the server to revoke the device. Report a network failure if remote revocation is unconfirmed. |

## Run a complete account lifecycle

The development login accepts one email and password. For a deployed shop, [enable the built-in SQL directory and account email](/docs/sdks/account-mail) and [share sessions across servers](/docs/sdks/shared-sessions). For a self-contained example of custom account callbacks, run the SQLite example from the checkout.

```bash
cd "$FOREST_DIR/examples"
go test -count=1 -race -v ./sdkaccounts
```

The test starts an HTTP handler with a fresh database. A private test mailbox captures the one-use codes. It checks that unverified accounts cannot sign in, that an older code stops working after re-registration and that password reset revokes other sessions. It sends no mail.

To use that implementation in the shop, copy `examples/sdkaccounts/accounts.go` to `internal/sdkaccounts`. The accompanying `examples/sdkaccounts/README.md` shows how to open a private SQLite database and supply the mail queue. Unset `FOREST_SDK_EMAIL` and `FOREST_SDK_PASSWORD_HASH`. Keep `FOREST_SDK_SERVICES=1`. Add your configuration to `internal/foresthooks/services.go`. Forest creates that file once and preserves your changes during regeneration.

```go
// Inside ConfigureServices. db is a private SQLite handle.
// enqueueAccountMail places a message on the application's private queue.
directory, err := sdkaccounts.New(context.Background(), db, enqueueAccountMail)
if err != nil {
    return err
}
return directory.ConfigureServices(opts)
```

The example assigns no role or tenant during signup. Grant membership from a trusted admin workflow after verification. If you already have a user table, implement `services.Accounts` and supply the following callbacks on `services.Options`.

| Option | Application responsibility |
| --- | --- |
| `Accounts.SignUp` | Store the supplied password hash for an unverified account and queue the verification code privately. Preserve an existing verified account. |
| `Accounts.VerifyEmail` | Check the account ID and current mailbox still match before marking it verified. |
| `Password` | Verify the password against the stored hash with `auth.VerifyPassword` and reject unverified or disabled users. Return a stable account ID, authorized tenant and roles. |
| `Accounts.ForgotPassword` | Send a reset code privately. Return an empty user for an unknown mailbox. |
| `Accounts.ResetPassword` | Replace the hash only for the matching active account. |
| `SendMagic` | Deliver a one-use login code to the verified owner of the address. |
| `Resolve` | Reload membership and permissions for this same account and requested tenant. Deny a disabled account or inactive membership. |

### Wire the forms

Each function belongs to a separate form submission. Keep codes out of URLs, analytics and request logs. The mail can ask the recipient to enter the code in the original app.

```ts
const { auth } = shop

export function register(email: string, password: string) {
  return auth.signUp({ email, password })
}
export async function confirmEmail(code: string) {
  await auth.verifyEmail(code)
  // Return to the sign-in form.
}
export function requestReset(email: string) {
  return auth.forgotPassword(email)
}
export async function changePassword(code: string, newPassword: string) {
  await auth.resetPassword(code, newPassword)
  // Ask for a new sign-in on each device.
}
export function requestMagicLink(email: string) {
  return auth.sendMagicLink(email)
}
export function redeemMagicLink(token: string, factor?: string) {
  return auth.verifyMagicLink(token, factor)
}
```

### Reset a password

On the sign-in screen, pass the submitted email to `requestReset`. Send the recovery code through [account mail](/docs/sdks/account-mail). Collect the code and new password on a separate form and call `changePassword`. Ask the user to sign in again and confirm that their previous device session is rejected.

For a successful signup, magic or reset request, show the same check-your-inbox message regardless of account membership. Signup and reset accept 15–1,024 characters by default. Add your own `ValidatePassword` check and rate limits for the mailbox and network. A challenge lasts five minutes and can be consumed once. An expired link, wrong purpose or failed second factor requires a fresh challenge. Verification and password reset do not sign the user in. Redeeming a magic link does.

Guest access requires `opts.Anonymous = true` and `await auth.signInAnonymously()`. A guest receives no shop administrator grant.

## Switch organizations and remove devices

The development account and the SQLite example each have a single tenant. For a multi-organization app, implement `Resolve` using a membership lookup keyed by the verified user ID and the requested tenant. In the shop below, both memberships must exist.

```ts
const former = shop.signal
await auth.switchOrganization("south")
const user = await auth.user()
if (user.tenant_id !== "south" || !former.aborted) {
  throw new Error("Shop change did not complete")
}
const orders = await shop.orders.findMany()

export async function removeOtherDevices() {
  for (const device of await auth.devices()) {
    if (!device.current) await auth.revokeDevice(device.id)
  }
}
```

The integrated client partitions data by account, organization and roles. A change cancels previous reads, removes old cache entries and resets channel subscriptions. Discard references to old pages, forms and file handles too. Recreate queues and subscriptions for the new identity. An access token already issued can carry old permissions until refresh. For immediate policy changes, also check current membership in server authorization.

Browser sessions default to memory. For a protected store, implement `read()` and `write(sessionOrNull)`, then pass `auth: { store }` to `createForest`. Wait for `auth.ready()` before private reads. To coordinate tabs with a shared store, give them the same `channel` value. Keep credentials out of page state and query caches. For [mobile clients](/docs/sdks/native-sdks), use the platform vault and send the new session to storage after each rotation.

## Require a second factor

Enable `CheckFactor` only once your application can enroll users and recover lost factors. Provision the authenticator seed during a verified enrollment, confirm a code, then store the seed encrypted. The adapter accepts six-digit TOTP codes with a 30-second period and one adjacent step on either side.

```go
factors := identity.Factors{
    Secret:          accounts.LoadTOTPSecret,
    ConsumeStep:     accounts.ClaimTOTPStep,
    ConsumeRecovery: accounts.DeleteRecoveryDigest,
}
opts.CheckFactor = factors.Check
```

These are application methods. `Secret` receives a context and `services.User` and returns a base32 secret and error. `ConsumeStep` also receives the matching `int64` time step. It must atomically claim that step once per account. A table with a unique key on `(account_id, step)` can do this with a single insert. `ConsumeRecovery` receives a digest string. Delete the matching account and digest in one statement. Both callbacks return true only when exactly one row changed. Deny on a storage error.

Use `code, digest := identity.NewRecoveryCode()` for each recovery code. Store the digest and display the code once. Supply either the authenticator code or a recovery code as `factor` to sign-in. A configured factor applies to session issuance, including provider sign-in. It does not re-prompt on every access-token refresh.

## Connect OAuth or OpenID Connect

Use `blueprint/identity` for server-side protocol verification and `blueprint/services` for local sessions. For OIDC, configure the discovery issuer, client credentials and a registered HTTPS callback. Use a trusted HTTPS development proxy for local testing. Add the following inside `ConfigureServices`. The application supplies `accounts.BySubject`, which maps a verified issuer and subject to a local active membership.

```go
ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()
work, err := identity.NewOIDC(ctx, identity.OIDCOptions{
    Issuer:       os.Getenv("WORK_ISSUER"),
    ClientID:     os.Getenv("WORK_CLIENT_ID"),
    ClientSecret: os.Getenv("WORK_CLIENT_SECRET"),
    RedirectURL:  "https://shop.example.test/login/callback",
    Resolve: func(ctx context.Context, token *oidc.IDToken) (services.User, error) {
        return accounts.BySubject(ctx, token.Issuer, token.Subject)
    },
})
if err != nil {
    return err
}
opts.Providers = map[string]services.Provider{"work": work}
```

Use `github.com/coreos/go-oidc/v3/oidc` for `oidc.IDToken`. Forest holds the PKCE verifier on the server, verifies the returned state and checks the signed ID token, issuer, audience, expiry and nonce before calling the resolver. For plain OAuth use `identity.NewOAuth` with a fixed `oauth2.Config` and a resolver that calls the provider’s user endpoint through the authorized HTTP client. Link accounts using a stable provider identifier. Never grant roles from a browser-submitted email or tenant name.

### Complete a full-page redirect

In the initiating tab, keep the pending challenge ID and expected state together. This example keeps only those values in session storage. The destination comes from the configured provider.

```ts
type Login = { url: string, state: string }
export async function startWorkLogin() {
  const { id, challenge } = await auth.begin<Login>("work")
  sessionStorage.setItem("work-login", JSON.stringify({ id, state: challenge.state }))
  location.assign(challenge.url)
}

export async function finishWorkLogin(factor?: string) {
  await auth.ready()
  const saved = sessionStorage.getItem("work-login")
  sessionStorage.removeItem("work-login")
  const params = new URL(location.href).searchParams
  history.replaceState(null, "", location.pathname)
  if (!saved) throw new Error("Start sign-in again")
  const pending = JSON.parse(saved)
  const state = params.get("state")
  const code = params.get("code")
  if (!code || !state || state !== pending.state) throw new Error("Invalid callback")
  await auth.complete("work", pending.id, { code, state }, factor)
}
```

For a popup or a platform browser that returns to the same running function, `auth.signInWithOAuth<Login>({ provider: "work", authorize })` wraps the two steps. Your `authorize` callback must verify the source window, exact origin and state before returning `{ code, state }`.

## Use SAML single sign-on

Register `identity.NewSAML(identity.SAMLOptions{ServiceProvider: sp, Resolve: resolveAssertion})` in the same provider map. Configure `sp` with a stable entity ID, an HTTPS assertion consumer service (ACS), trusted IdP metadata, its signing certificate and a Redirect SSO endpoint. The resolver receives a verified `*saml.Assertion` from `github.com/crewjam/saml`. Map the trusted issuer and expected NameID format to your directory.

1. Begin a service-provider-initiated login with `auth.begin("company")`. Bind the challenge ID and expected `relay_state` to the initiating browser in a short-lived server session.
2. Redirect to the returned `url`. The identity provider posts `SAMLResponse` and `RelayState` to your ACS.
3. At the ACS, recover the challenge ID from that session. Check the relay value and submit `{ id, response: { saml_response, relay_state }, factor }` to `POST /auth/providers/company/complete`. The response is a private session. Keep it server-side when using a backend for frontend.

An unsolicited identity-provider launch is rejected. Keep the completion request within the service's JSON size limit. Set `SAMLOptions.Sessions` to `opts.Sessions` for shared replay protection across instances, or supply your own SAML replay cache. The application owns the ACS and browser session binding.

## Enroll and use passkeys

Configure `identity.NewPasskeys` with the relying-party ID, display name and explicit allowed origins in `webauthn.Config`. Implement `Lookup` for credential ID plus user handle, `Account` for enrollment and `Save` for persistence. Use a unique stable binary handle for each account. Save full credentials, enforce globally unique credential IDs and reject stale nonzero counters on assertion. Set `PasskeyOptions.Sessions` to `opts.Sessions` to share pending ceremonies across servers. Register the returned provider under `passkey`.

Expose enrollment only after a recent sign-in. The application's `requireRecentLogin` below must enforce freshness, current tenant and CSRF checks on **both** requests. `SessionUser` validates the SDK session. Its presence alone cannot establish when the user last proved their identity.

```go
opts.RegisterRoutes = func(r *forest.Router, server *services.Server) error {
    return keys.RegisterEnrollment(r, func(c *forest.Ctx) (services.User, error) {
        user, err := server.SessionUser(c)
        if err != nil {
            return services.User{}, err
        }
        return user, requireRecentLogin(c, user)
    })
}
```

Call these helpers from separate user gestures in a secure browser context with WebAuthn JSON support.

```ts
import { enrollPasskey, signInWithPasskey } from "@forest/sdk/passkeys"

export const addKey = () => enrollPasskey(auth)
export const useKey = (factor?: string) => signInWithPasskey(auth, { factor })
```

The authenticator retains the private key. A cancelled prompt ends the attempt. On a native device, connect the platform credential UI to the same provider challenge and completion operations.

## Before deploying

| Observation | What to check |
| --- | --- |
| `/auth/user` returns 404 | Enable SDK services on the generated server. |
| The user signs in but receives 403 | Check the active tenant, read and write policy, fields and included relations. |
| Verification or login fails after restart | Pending challenges and SDK sessions live in one server process. Start a new attempt. |
| The same refresh token was used twice | Sign in again. Reuse revokes that device. Coordinate renewal across workers or tabs. |
| Other replicas lose sessions | Check that all replicas use the same [Redis or SQL session store](/docs/sdks/shared-sessions) and namespace. The optional Redis event bus does not persist login sessions. |

The SQLite example persists accounts only. For managed delivery, [choose an email provider](/docs/sdks/email-providers). Your application still owns membership provisioning, authenticator enrollment, recovery policy and identity-provider registration. Run `go test -race ./blueprint/identity ./blueprint/services` to exercise verification and revocation locally without connecting a real identity provider.
