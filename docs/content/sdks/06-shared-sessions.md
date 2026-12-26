# Share sessions across servers

Share sessions in Redis or SQL across replicas. A shopper signs in on server A. The load balancer sends their next order request to B. Later they sign out from a phone, and A must reject the revoked credential. Give both servers the same session store and namespace to make this work without sticky routing for login.

Start with a [generated application](/docs/cli-deployment/generated-apps) from Forest v0.7.0. The TypeScript, Swift, Kotlin and Dart clients use the same HTTP contract across all stores.

## Choose the store

| Store | Use it for | Operational requirement |
| --- | --- | --- |
| Memory | Local development and isolated tests | Sessions disappear on restart. Each process has its own state. |
| Redis 6.2+ | Multiple processes sharing an existing Redis installation | Connect to a durable primary. Allow the session script and configure the store to avoid eviction. |
| PostgreSQL or MySQL | Multiple application instances sharing an existing transactional database | All replicas use the writable primary and the same namespace. Schedule cleanup of expired records. |
| SQLite | Tests and several processes on one host | Use the same local file. An independent file in each container creates independent stores. |

Sessions and accounts have different jobs. Sessions track devices, credentials and active permissions. An account directory stores users and password hashes. You can put sessions in Redis and [accounts and queued mail in PostgreSQL](/docs/sdks/account-mail). You can also keep your existing [identity provider](/docs/sdks/identity-providers).

## Configure every replica

Run these examples from the application directory with the v0.7.0 CLI on your path. Keep the environment identical across instances, apart from addresses. Clear the development account and any unused service token before deployment.

```bash
unset FOREST_SDK_EMAIL FOREST_SDK_PASSWORD_HASH FOREST_API_TOKEN
export FOREST_ENV=production
export FOREST_SDK_SERVICES=1
export FOREST_SESSION_NAMESPACE=shop-production
```

The namespace accepts 1–128 letters, digits, periods, underscores, colons or hyphens. Use a separate value for each project and environment. Changing it makes existing sessions inaccessible. To sign in, configure your own login callbacks in `internal/foresthooks/services.go` or [enable the SQL directory](/docs/sdks/account-mail).

### Redis

```bash
export FOREST_SESSION_DRIVER=redis
forest sdk auth check
```

Supply `FOREST_SESSION_REDIS_URL` through your secret manager. Use `rediss://` for TLS. A local test server might use `redis://127.0.0.1:6379/6`. The session client uses a separate configuration from the Redis realtime event bus. The primary must support `GETEX` and the compare-and-swap script using `GET`, `SET`, `DEL`, `EVALSHA` and `EVAL`. The check writes, reads, updates and deletes a short-lived probe.

Choose [persistence](https://redis.io/docs/latest/operate/oss_and_stack/management/persistence/) and test failover. Standard [Redis replication](https://redis.io/docs/latest/operate/oss_and_stack/management/replication/) is asynchronous. Promotion of a replica that missed a revocation can restore older state. If your deployment cannot tolerate that window, use a database configured for the durability you require. After a recovery from stale backups, invalidate affected credentials before reopening traffic.

### PostgreSQL, MySQL or SQLite

```bash
export FOREST_SESSION_DRIVER=sql
forest sdk auth migrate
forest sdk auth check
```

Forest uses the dialect in `forest.yaml` and the application's `DATABASE_URL`. Set `FOREST_SESSION_DATABASE` to `postgres`, `mysql` or `sqlite` and `FOREST_SESSION_DATABASE_URL` to a private DSN to use a separate database. For MySQL use a driver DSN, for PostgreSQL a connection URL and for SQLite a local path. Outside a project use `--database postgres` or the appropriate default dialect on the CLI commands.

Run `migrate` with schema creation privileges before deploying the application. It creates `forest_sdk_sessions` and an expiry index. Starting the server never creates the tables. Grant the runtime role select, insert, update and delete on the session table. The application refuses to start if the selected store fails its readiness probe.

Expired records stop granting access immediately. Reclaim their space in bounded batches with a scheduled command. Run more batches if each removes the full limit.

```bash
forest sdk auth cleanup --limit 1000
```

The limit is 1–10,000 records in this namespace. Redis expires keys itself. Run the cleanup command only for SQL.

## Understand rotation and revocation

1. A successful login creates a random device identifier, short-lived access token and rotating refresh token. The service stores credential digests. Treat user metadata and device names as private data.
2. Either replica can look up the active device. The default access lifetime is 15 minutes. A device's absolute refresh lifetime is 30 days. A refresh cannot extend that deadline.
3. Refresh and organization changes reload membership through `Resolve` when configured. A conditional update permits only one winner. Reuse of a previously consumed refresh token revokes the entire device. Coordinate refreshes across tabs and workers.
4. Signing out or deleting a device revokes its access across replicas. Resetting a password retires every device for that account across tenants and invalidates earlier reset and magic codes. Existing data already downloaded to a device must be cleared by the app.

Up to 64 live devices can be active per account. The device list shows only the current organization. Enrollment, role changes and disabling accounts still require trusted server-side policy. Already issued sessions carry their role snapshot until refresh or revocation. Check live membership on every sensitive operation that needs immediate enforcement.

### Which state travels with the session?

| State | Behavior |
| --- | --- |
| Login sessions and device revocation | Shared across every server using the store. An unavailable store fails closed. |
| Email codes and provider challenges | Encrypted one-use records with a five-minute lifetime. A challenge started on A can finish on B. |
| Passkey enrollment | Set `PasskeyOptions.Sessions` to `opts.Sessions` so both requests share state. Each request still needs recent authentication. |
| SAML assertions | Supply `SAMLOptions.Sessions` or your own shared assertion replay cache. Keep browser-bound ACS state shared too. |
| WebSocket upgrades and streams | One-use upgrade tickets last 15 seconds. Active SDK streams recheck on delivery and once per second while idle. |
| Realtime events and file transfers | Configure the [Redis event bus and persistent storage](/docs/sdks/sdk-services#move-beyond-a-single-process) separately. Upload checkpoints and default file-link tickets are local to a process. |

### Use your own Go connection

For applications that construct `services.Options` directly, pass the store when creating the server. The caller owns the connection. These snippets assume `opts` is the options value you pass to `services.New`. Run migrations separately.

```go
sessions, err := services.NewSQLSessionStore(db, "postgres", "shop-production")
if err != nil {
    return err
}
opts.Sessions = sessions
opts.AccessTTL = 10 * time.Minute
opts.RefreshTTL = 14 * 24 * time.Hour
```

For Redis use `services.NewRedisSessionStore(client, "shop-production")` with a `redis.UniversalClient`. A generated app uses `services.FromEnv`, which attaches the selected store before calling `ConfigureServices`. Use the same `opts.Sessions` for security providers.

## Verify two servers

Use a staging account and two replicas. Run the requests through distinct hosts or directly against two local ports. Keep test credentials in private memory.

| Step | Expected result |
| --- | --- |
| Sign in on A and call `GET /auth/user` on B | Same user and tenant. |
| Restart A and call the same endpoint | A recognizes the session while it is valid. |
| Refresh on B, then present the old access token to A | A returns 401. The replacement works. |
| Repeat the previous refresh on A | A returns 401. B now rejects that device's replacement too. |
| Sign in on two devices and reset the password | Both devices lose access. An earlier unused magic code fails as well. |
| Temporarily disconnect the session store | Protected requests fail. The app cannot silently start a separate memory session. |

For automated coverage run `go test -race -run TestSharedAuthLifecycle -v ./blueprint/services` in the checkout. SQLite runs by default. Use disposable instances for `FOREST_TEST_REDIS_URL`, `FOREST_TEST_POSTGRES_URL` and `FOREST_TEST_MYSQL_URL`.

Keep server clocks synchronized. The default shared auth budget permits a burst of 30 requests per source address and refills once per second. Behind a proxy, supply `opts.ClientAddress` only after validating the proxy. A separate password budget per address allows a burst of 12 sign-ins and refills once every five seconds. Signup, password recovery and magic login each allow four email requests per mailbox and refill once per minute across all replicas. A 429 response includes a retry delay. Monitor abuse and review the [OWASP session guidance](https://cheatsheetseries.owasp.org/cheatsheets/Session_Management_Cheat_Sheet.html) before rollout.
