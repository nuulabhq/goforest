# Forest compared with Laravel for Go

Reviewed 24 December 2026 against the [Laravel for Go main manual](https://laravel.com/go/docs/main/installation) and the local Forest working tree based on `v0.5.0` (`2778ed5`). The linked Laravel branch moves. This comparison uses its documented behavior, without running Laravel or assuming that a feature in PHP is available in Go. The [20-site review](framework-docs-review.md) separately compares how frameworks teach their APIs.

**The checkout now includes [web starters](content/cli-deployment/06-starter-options.md), database commands and an application console.** The next gap for browser applications is account management, including general session storage, form redirects and recovery. For teams shipping APIs today, forwarded addresses and database behavior deserve attention sooner.

## Where the same task takes different paths

| Task | Laravel for Go | Forest today |
| --- | --- | --- |
| Start a service | The [starter](https://laravel.com/go/docs/main/installation) asks for Go 1.27+, Node 22.18+ and PostgreSQL. It includes an Inertia/React frontend, TypeScript, Tailwind, Vite, example tests and migrations for users, features and jobs. | The [`forest new` wizard](../cmd/forest/wizard.go) creates an HTTP API or MCP server. Passing a name skips prompts. The default API includes OpenAPI, a greeting module and tests. HTML, Vue, React and database-backed examples are optional. No Node process or database is required for its first request. |
| Work locally | A single dev command runs the server, worker, scheduler and asset server. | [`forest dev`](../cmd/forest/ops.go) watches a Go target. Registering a queue in the generated API still leaves worker handlers, scheduling and process management to the application. |
| Submit an invalid browser form | [Validation](https://laravel.com/go/docs/main/validation) and the [session](https://laravel.com/go/docs/main/session) carry errors and previous values through a redirect. | A typed API normally returns a structured 422. A browser form needs a page rendering policy and a place to keep errors and safe input. [CSRF](../security.go#L190) expects a cookie and a matching header. |
| Commit a write and send a message | [Event listeners](https://laravel.com/go/docs/main/events) can wait for a transaction to commit. | The [event bus](../events/events.go) dispatches independently of the transaction. The [SQL outbox](../outbox/stores.go#L274) can persist a message on a supplied `*sql.Tx`. A dispatcher still has to deliver it. |
| Pause for approval | The [workflow worker](https://laravel.com/go/docs/main/workflows) advances persisted runs through the queue and can consume an input received before the wait. | [WorkflowKit](../workflowkit/kit.go) supports recovery. The underlying engine also uses local goroutines, hook registrations and timers. Verify the restart behavior for each wait type before promising delivery across replacement workers. |

## What to address first

The following items are recommendations for future framework work. The observations below distinguish the current checkout from the published v0.5.0 release.

1. **Define the HTTP trust boundary.** [Laravel middleware](https://laravel.com/go/docs/main/middleware) configures trusted proxies and production hosts. [Forest’s client address](../context.go#L316) prefers forwarding headers before the peer address. It supplies the default keys for [basic](../middleware.go#L245) and [tiered](../security.go#L316) limiters. Introduce explicit trusted peers and accepted hosts for general HTTP. Test direct connections, a trusted chain and a disallowed host. Until then, have the ingress normalize forwarding headers and enforce allowed hosts before traffic reaches Forest.
2. **Protect query results and writes.** Add explicit per-parent limits, conflict recovery for get-or-create, a primary-read option and an atomic factory path. Preserve existing global limits for callers using them intentionally. Reproduce each case below before designing the new API.
3. **Finish the browser account lifecycle.** Build server-side sessions, named links, form validation redirects, verification and one-use recovery. An acceptance test should submit an invalid form, redisplay only safe values once, sign in, rotate the session, reset the account and reject a second use of the same link. [Laravel’s reset contract](https://laravel.com/go/docs/main/passwords) also covers resend limits and consistent responses for unknown accounts. The [Forest example](../examples/19_social_oauth_hub/app.go#L367) returns the link to the caller and should stay local.
4. **Make asynchronous delivery testable across restarts.** Specify which actions follow commit, which are persisted and how consumers deduplicate delivery. Test that a rollback publishes nothing, a worker can restart during a sleep and a signal arriving before a wait is consumed once. Include a controllable clock and transport fakes in these tests.
5. **Connect browser sign-in to persisted users.** The generated starter can serve HTML, Vue or React, issue a JWT for a configured account and run migrations, jobs and schedules. Connecting browser forms to stored accounts, displaying field errors and supervising multiple processes still need application code.

## Five observations from PostgreSQL

I ran the following cases against Forest with an isolated PostgreSQL 18 instance. Two parks each owned four trails, with IDs 1–4 and 5–8 respectively. Each row below records Forest behavior. The reports about Laravel come from its manual. A different API contract can be intentional.

| Probe | Observed result | How to handle it today |
| --- | --- | --- |
| [Descending cursor](../orm/query.go#L737) with a page size of two | The checkout returned 8 and 7, then 6 and 5. Published v0.5.0 returned 8 again. | Use a matching descending order on a unique ID or use the multi-column API for ties. [Cursor guide](content/orm-data/06-pagination.md) |
| [Grouped pagination](../orm/query.go#L425) by park, at least three trails | The checkout returned two groups with a total of two. Published v0.5.0 reported eight. | The checkout counts the grouped result after `HAVING`. [Aggregate example](content/orm-data/09-aggregates.md) |
| [Preload limit](../orm/query.go#L961) of three, ordered by trail ID | The parks received three and zero trails. The limit applied to the combined query. [Laravel’s constrained load](https://laravel.com/go/docs/main/model-relationships) applies the limit to each parent. | Use a window function partitioned by parent for top-N lists. [Relation guide](content/orm-data/07-relations.md) |
| [Factory creation](../orm/factory.go#L96) with a duplicate second label | The second insert failed and the first remained committed. Unlike `Repository.CreateMany`, `Factory.CreateMany` has no implicit transaction. [Laravel factories](https://laravel.com/go/docs/main/factories) roll back the whole call. | Run the factory through an explicit transaction context and return the error. [Transaction guide](content/orm-data/13-transactions.md) |
| [FindOrCreate](../orm/repository.go#L257) with another insert between the lookup and insert | The second write returned PostgreSQL `23505`. The creation callback inserted the competing row to reproduce this race deterministically. [Laravel’s model helper](https://laravel.com/go/docs/main/models) reads back the winner for a unique index. | Define a unique key and an explicit conflict policy. If the goal is to preserve the winner, avoid overwriting it with an unconditional update. [Conflict guide](content/orm-data/04-batch-upsert.md) |

To repeat these observations from the checkout, set `FOREST_TEST_POSTGRES_URL` to a disposable PostgreSQL database and run `go run ./docs/scripts/observe-orm.go`. The [probe](scripts/observe-orm.go) uses temporary tables and prints returned data so future releases can be compared without making today's limitations into test requirements.

## How to read the inventory

The 63 rows follow all 11 sidebar sections of the Go manual. Each title links to the Laravel page. The final column points to a relevant Forest implementation or the nearest existing facility. I checked the source, tests, examples and guides for comparable behavior. A link on a missing feature points to the area where developers would otherwise have to supply their own code. A provider name, a Go dependency or the ability to hand-write an adapter is insufficient evidence of a built-in solution.

- **Covered** (8) means Forest supports the page’s central task through a public API or documented convention. Smaller differences are listed.
- **Partial** (46) means a related feature exists but the row identifies an important missing operation, default or integration.
- **Example** (2) means the end-to-end feature is application code in a sample.
- **Missing** (7) means I found no equivalent first-party application feature. Some utilities may be better served by Go packages.

These are page classifications. A page on database access contains far more behaviors than a page on sampling. Counting them equally would give a misleading percentage.

### Getting started

| Laravel for Go | Status | Forest behavior and remaining work | Forest source |
| --- | --- | --- | --- |
| [Installation](https://laravel.com/go/docs/main/installation) | Partial | The HTTP starter wires a Go API, greeting, cache, events, trace, metrics, queue and workflow. Optional web assets, trail migrations, generated credentials, tests, workers and schedules are available. Persisted browser accounts and a multi-process supervisor remain separate. | [cmd/forest/starter.go](../cmd/forest/starter.go) |
| [Configuration](https://laravel.com/go/docs/main/configuration) | Covered | Typed settings, validation, YAML, JSON, environment files, namespaces and conditional modules cover configuration. Each service selects its own settings and test overrides. The generated server reads `PORT` directly. | [config/config.go](../config/config.go#L44) |
| [Directory structure](https://laravel.com/go/docs/main/structure) | Covered | A generated module owns its controller and service. This serves the same organization goal with a feature directory instead of global folders by file type. | [docs/content/getting-started/02-project-layout.md](../docs/content/getting-started/02-project-layout.md) |
| [Deployment](https://laravel.com/go/docs/main/deployment) | Partial | Forest has signal handling, graceful shutdown, health and readiness routes and a [container guide](content/cli-deployment/03-deploy-a-service.md). The CLI can generate Docker and Compose configurations and run project migrations. Maintenance mode and coordinated worker deployment remain separate. A hosting platform is a separate decision. | [app.go](../app.go#L518) |

### Architecture concepts

| Laravel for Go | Status | Forest behavior and remaining work | Forest source |
| --- | --- | --- | --- |
| [Request lifecycle](https://laravel.com/go/docs/main/lifecycle) | Covered | Bootstrapping, provider hooks, request execution and shutdown have explicit stages. [Standalone applications](../standalone.go) can resolve services and shut down without a listener. | [app.go](../app.go#L225) |
| [The context](https://laravel.com/go/docs/main/context) | Partial | `Ctx.Context()` carries Go cancellation. `Inject`, request IDs and local values cover a handler. Passing public and private metadata into jobs and tracking work after response require explicit integration. | [context.go](../context.go#L134) |

### The basics

| Laravel for Go | Status | Forest behavior and remaining work | Forest source |
| --- | --- | --- | --- |
| [Routing](https://laravel.com/go/docs/main/routing) | Partial | Groups, versioning, path parameters and wildcards work. Missing conveniences include named routes, resource and singleton registration, domain groups, constrained segments, method override and route model binding. | [router.go](../router.go) |
| [Handlers](https://laravel.com/go/docs/main/handlers) | Covered | Typed handlers, body-free and empty-response variants and DI controllers cover request-to-response functions with dependencies. | [handler.go](../handler.go) |
| [Middleware](https://laravel.com/go/docs/main/middleware) | Partial | Middleware, guards, interceptors and filters compose. General HTTP lacks a trusted-proxy policy and a host allowlist. [MCP host checks](../mcp/server.go#L222) cover a separate handler. | [context.go](../context.go#L316) |
| [Requests](https://laravel.com/go/docs/main/requests) | Partial | Bind JSON, path values, headers and query strings and reach the underlying Go request. General form binding, content negotiation and old input after a redirect need more application code. | [handler.go](../handler.go#L132) |
| [Validation](https://laravel.com/go/docs/main/validation) | Partial | Tags and custom validators cover common field checks. The rule set lacks built-in database existence and uniqueness checks, extensive conditional rules and automatic restoration of field errors on redirect. | [validate.go](../validate.go#L129) |
| [Responses](https://laravel.com/go/docs/main/responses) | Covered | JSON, text, HTML, redirects and status helpers combine with [downloads, chunked output and NDJSON](../http_extras.go#L112). Redirects carrying flash data depend on general sessions. | [context.go](../context.go#L458) |
| [URL generation](https://laravel.com/go/docs/main/urls) | Partial | `SignedURL`, `TemporarySignedURL` and `SignedURLGuard` accept concrete URLs. There is no reverse lookup from a route name and typed parameters. | [http_extras.go](../http_extras.go#L207) |
| [Sessions](https://laravel.com/go/docs/main/session) | Partial | `SessionManager` encrypts an authentication principal into a cookie. General key/value sessions with database or Redis storage, flash data, previous input, ID regeneration and centralized revocation are missing. | [auth/authz.go](../auth/authz.go#L116) |
| [Cookies](https://laravel.com/go/docs/main/cookies) | Partial | Plain and signed cookies are available and sign-in cookies are encrypted separately. General-purpose web routes lack a default cookie encryption and decryption layer with exclusions. | [context.go](../context.go#L349) |
| [CSRF protection](https://laravel.com/go/docs/main/csrf) | Partial | The middleware issues a signed cookie and checks the matching request header. A plain HTML hidden token by itself does not satisfy that check. Laravel also integrates form fields. | [security.go](../security.go#L190) |
| [Error handling](https://laravel.com/go/docs/main/errors) | Partial | HTTP errors, recovery, exception filters and JSON validation responses exist. Reporting policies, negotiated error views and validation redirects need application wiring. | [errors.go](../errors.go#L158) |
| [Logging](https://laravel.com/go/docs/main/logging) | Partial | Structured request logging and [trace-aware slog](../trace/slog.go) exist. Configured daily channels and a bundled Sentry log destination are absent. | [middleware.go](../middleware.go#L58) |
| [Tracing](https://laravel.com/go/docs/main/tracing) | Covered | Forest supplies [propagation](../trace/propagation.go), [sampling](../trace/sampling.go), spans and OTLP export. The starter uses a local recorder. A service configures the remote exporter explicitly. | [trace/otlp.go](../trace/otlp.go) |

### Frontend

| Laravel for Go | Status | Forest behavior and remaining work | Forest source |
| --- | --- | --- | --- |
| [Inertia](https://laravel.com/go/docs/main/inertia) | Missing | No Forest application adapter for Inertia page responses, partial or deferred props, form handling and server rendering. The Nuxt documentation site is independent of generated applications. | [cmd/forest/starter.go](../cmd/forest/starter.go) |
| [Views](https://laravel.com/go/docs/main/views) | Partial | Embedded templates, directory loading, reload, layouts and rendering exist. Shared request data, package view namespaces and fragment responses need integration. | [application.go](../application.go#L546) |
| [Templates](https://laravel.com/go/docs/main/templates) | Partial | Go `html/template` and layouts provide escaped rendering. Built-in helpers for named links, assets, old inputs and CSRF form fields are missing. | [application.go](../application.go#L546) |
| [Head metadata](https://laravel.com/go/docs/main/head) | Missing | A developer can pass title and social metadata into a layout. Forest lacks a shared page metadata builder with defaults and per-page overrides. | [application.go](../application.go#L546) |
| [Asset bundling (Vite)](https://laravel.com/go/docs/main/vite) | Partial | React and Vue starters use esbuild and embed the built assets in the Go executable. Vite manifest handling, hot reload and test asset substitution remain separate. | [cmd/forest/starter.go](../cmd/forest/starter.go) |

### Digging deeper

| Laravel for Go | Status | Forest behavior and remaining work | Forest source |
| --- | --- | --- | --- |
| [Broadcasting](https://laravel.com/go/docs/main/broadcasting) | Partial | Gateway rooms, private access, presence and an adapter interface exist. Echo/Reverb compatibility, sender exclusion integrated with requests, transactional broadcast delivery and a dedicated fake remain open. | [ws_gateway.go](../ws_gateway.go#L45) |
| [Cache](https://laravel.com/go/docs/main/cache) | Partial | Memory, Redis, L1/L2 backfill, tags, shared loads and [locks](../lock/lock.go) cover common workloads. Missing store features include database and failover drivers, stale-while-revalidate, counters and request-scoped memoization. | [cache/redis.go](../cache/redis.go#L149) |
| [Concurrency and tasks](https://laravel.com/go/docs/main/tasks) | Partial | Async listeners, parallel workflow steps and the scheduler cover individual cases. There is no general task API for tracked background work, the first result including an error, transaction coordination and test control. | [events/events.go](../events/events.go#L84) |
| [Console](https://laravel.com/go/docs/main/console) | Partial | The framework CLI offers a [project wizard](../cmd/forest/wizard.go), eleven generators, live reload and static route discovery. The [application console](content/cli-deployment/04-application-commands.md) registers commands with flags and testable output. A shared prompt and progress API for application commands is still missing. | [cmd/forest/ops.go](../cmd/forest/ops.go) |
| [Events](https://laravel.com/go/docs/main/events) | Partial | The typed event bus has synchronous and asynchronous listeners. [SQL outbox writes](../outbox/stores.go#L274) are explicit. Automatic after-commit dispatch, queued listeners and selective event fakes are missing. | [events/events.go](../events/events.go#L49) |
| [Feature flags](https://laravel.com/go/docs/main/feature-flags) | Partial | Boolean rules, stable rollouts, overrides and custom resolvers exist. Rich values, persisted results per subject and eager loading of flag values are different capabilities. | [flags/flags.go](../flags/flags.go#L166) |
| [File storage](https://laravel.com/go/docs/main/filesystem) | Partial | Local storage, [S3 uploads](../storage/s3.go#L84) and signing exist. S3 `Put` buffers the input. Read-through disks, cross-disk operations and end-to-end bounded streaming need work. | [storage/storage.go](../storage/storage.go#L37) |
| [HTTP client](https://laravel.com/go/docs/main/http-client) | Partial | Reusable clients, JSON, retries and hooks are present. There is no comparable high-level API for multipart, pooled requests, streamed responses, SSE consumption or request assertions and fakes. | [httpclient/client.go](../httpclient/client.go) |
| [Package development](https://laravel.com/go/docs/main/packages) | Partial | Modules bundle providers, imports, exports, routes and lifecycle hooks. A single package registration contract for commands, assets, migrations and driver extensions is missing. | [module.go](../module.go#L103) |
| [Processes](https://laravel.com/go/docs/main/processes) | Missing | The agent shell toolkit is scoped to tool execution. A general app API for process pools, streaming output, signals, cancellation and test doubles is missing. | [tools/shell.go](../tools/shell.go) |
| [Queues](https://laravel.com/go/docs/main/queues) | Partial | Memory, Redis-compatible queues, [PostgreSQL leases](../queue/pgqueue/pgqueue.go#L305), dependencies, [batch processing](../queue/batch.go) and [sharding](../queue/shard.go) exist. Missing pieces include SQS, debouncing, job middleware and inspectable, cancellable chains and batches. | [queue/advanced.go](../queue/advanced.go#L74) |
| [Rate limiting](https://laravel.com/go/docs/main/rate-limiting) | Partial | Tiered guards with custom keys and a [Redis store](../auth/authz.go#L418) charge on admission. A separate check without charging and accounting based on the outcome would help with failed-login limits. | [security.go](../security.go#L274) |
| [Task scheduling](https://laravel.com/go/docs/main/scheduling) | Partial | Cron, intervals, one-off timers, runtime controls and local overlap prevention exist. [Distributed locks](../lock/lock.go#L274) exclude concurrent runners only while held. Per-task time zones, lifecycle hooks and a durable claim for each scheduled occurrence are missing. | [schedule/schedule.go](../schedule/schedule.go#L87) |
| [Workflows](https://laravel.com/go/docs/main/workflows) | Partial | Forest has checkpoints, recovery, retries, typed hooks, approvals and webhooks. [Engine execution](../workflow/engine.go#L431) uses goroutines and [sleep](../workflow/steps.go#L577) uses a timer. [Run-specific signals](../workflow/engine.go#L704) buffer up to 64 values per run and signal name in memory. [WorkflowKit](../workflowkit/kit.go#L441) deduplicates recent event IDs. Gaps include persisted inboxes, queue-driven advancement and a unique key for the lifetime of an active run. | [workflow/durable.go](../workflow/durable.go) |

### Database

| Laravel for Go | Status | Forest behavior and remaining work | Forest source |
| --- | --- | --- | --- |
| [Database](https://laravel.com/go/docs/main/database) | Partial | Named connections, replicas, transactions and savepoints exist. [Read selection](../orm/advanced.go#L42) uses the primary in a transaction. Sticky reads after writes, a primary override, deadlock retry policy and after-commit callbacks are missing. | [orm/executor.go](../orm/executor.go#L200) |
| [Query builder](https://laravel.com/go/docs/main/queries) | Partial | Typed conditions, joins, grouping, streaming, row locks and [vector operations](../orm/vector.go) are available. Union and subquery composition, per-group limits, key-based chunking and selective bulk upserts often require SQL. Grouped totals need a separate count. | [orm/query.go](../orm/query.go#L425) |
| [Pagination](https://laravel.com/go/docs/main/pagination) | Covered | The checkout adds count-free offset pages, bidirectional multi-column cursors and filter-preserving links to existing numbered and scalar cursor pages. Keyset values must be selected and non-null. | [orm/pagination.go](../orm/pagination.go) |
| [Schema builder](https://laravel.com/go/docs/main/schema) | Partial | Forest infers tables and indexes and produces additive diffs with reverse steps. Renames, type and default changes, generated columns and broader online alterations need explicit migrations. [Live verification](../orm/contract.go#L178) checks presence. | [orm/diff.go](../orm/diff.go#L74) |
| [Migrations](https://laravel.com/go/docs/main/migrations) | Partial | The ORM has checksums, status, dry runs and rollback. Laravel Go documents forward-only migrations and more generator and deployment commands. Forest’s separate [pgx path](../db/db.go#L127) takes a deployment lock. The [generated database CLI](content/cli-deployment/05-database-commands.md) exposes migration, status, dry run, rollback and seed commands. The ORM runner still lacks that lock. | [orm/migrator.go](../orm/migrator.go#L162) |
| [Seeding](https://laravel.com/go/docs/main/seeding) | Partial | `Engine.Seed` runs ordered seeders in a transaction. Named dependency resolution, once-per-run selection, production confirmation and a test client seed helper are missing. | [orm/advanced.go](../orm/advanced.go#L78) |
| [Redis](https://laravel.com/go/docs/main/redis) | Partial | Forest uses go-redis for cache, [pub/sub](../microservice/transport_redis.go), queues and locks. It lacks an app-wide named manager with lazy opening, cluster routing and coordinated shutdown across those packages. | [cache/redis.go](../cache/redis.go#L32) |

### Models

| Laravel for Go | Status | Forest behavior and remaining work | Forest source |
| --- | --- | --- | --- |
| [Models](https://laravel.com/go/docs/main/models) | Partial | Entity CRUD, hooks, optimistic locking, soft deletion and restoration exist. `FindOrCreate` can lose a unique-key race. [Upsert](../orm/repository.go#L407) handles one entity. Missing capabilities include selective batch upserts, update-or-create and typed post-commit events. [Bulk updates](../orm/query.go#L764) bypass entity hooks and version checks. | [orm/repository.go](../orm/repository.go#L257) |
| [Model relationships](https://laravel.com/go/docs/main/model-relationships) | Partial | Four common associations, nested preloading and filters work. `PreloadLimit` caps the whole child query. Gaps include per-parent limits, through and polymorphic relations, relationship predicates, conditional aggregates and attach/detach/sync with pivot attributes. | [orm/query.go](../orm/query.go#L961) |
| [Model factories](https://laravel.com/go/docs/main/factories) | Partial | States, overrides and shared sequences exist. `Factory.CreateMany` inserts in a loop. Atomic relationship graphs, parent and pivot construction, recycling and creation callbacks are missing. | [orm/factory.go](../orm/factory.go#L96) |

### Security

| Laravel for Go | Status | Forest behavior and remaining work | Forest source |
| --- | --- | --- | --- |
| [Authentication](https://laravel.com/go/docs/main/authentication) | Partial | Passport strategies, local authentication, JWT, OIDC, cookie login and [refresh revocation](../auth/refresh.go) exist. Integrated remember-me cookies, intended-page redirects and browser device management are missing. | [auth/passport.go](../auth/passport.go) |
| [Authorization](https://laravel.com/go/docs/main/authorization) | Covered | Roles, scopes, policy guards and conditional allow/deny rules cover both route checks and resource-specific authorization. Supply a concrete resource for ownership checks. | [auth/authz.go](../auth/authz.go#L275) |
| [Email verification](https://laravel.com/go/docs/main/verification) | Example | TimberDesk sends signed verification links and updates the user. A reusable verification service, verified-user middleware, resend rules and testing helpers would remove that work from each app. | [examples/timberdesk/modules.go](../examples/timberdesk/modules.go#L133) |
| [Encryption](https://laravel.com/go/docs/main/encryption) | Partial | The cipher supports authenticated encryption and fallback keys. Transparent encrypted model fields and a re-encryption command are missing. | [auth/crypto.go](../auth/crypto.go#L31) |
| [Hashing](https://laravel.com/go/docs/main/hashing) | Partial | Forest hashes and verifies passwords with PBKDF2 and fixes the work factor for new hashes. Laravel exposes a bcrypt cost setting and a rehash check. The useful gap is the policy and upgrade API. | [auth/auth.go](../auth/auth.go#L228) |
| [Resetting passwords](https://laravel.com/go/docs/main/passwords) | Example | The OAuth demo emails a temporary signed link and also returns it in JSON. It lacks a one-use token store, uniform account responses and built-in resend limits. Keep this endpoint demo-only. | [examples/19_social_oauth_hub/app.go](../examples/19_social_oauth_hub/app.go#L367) |
| [Social login](https://laravel.com/go/docs/main/social-login) | Partial | OAuth2 with PKCE and Google, GitHub and Discord presets exist. Microsoft configuration, explicit account-linking guidance and provider-specific test helpers would close gaps. | [auth/oauth2.go](../auth/oauth2.go#L323) |

### Communication

| Laravel for Go | Status | Forest behavior and remaining work | Forest source |
| --- | --- | --- | --- |
| [Mail](https://laravel.com/go/docs/main/mail) | Partial | SMTP, Resend, attachments, templates, a fake and queued mail exist. SES, named mailer failover, inline images, mail preview components and automatic post-commit delivery are missing. | [mail/mail.go](../mail/mail.go) |
| [Notifications](https://laravel.com/go/docs/main/notifications) | Partial | Mail, inbox, webhook, real-time and custom channels can run concurrently. Dispatch waits for them. Per-recipient routing, per-channel queues, post-commit delivery and notification assertions are missing. | [notify/notify.go](../notify/notify.go#L73) |
| [Slack](https://laravel.com/go/docs/main/slack) | Partial | Slack-compatible webhooks and [dead-letter alerts](../queue/dlq.go#L231) work. There is no full app integration for blocks, menus, interaction handlers and per-workspace installations. | [notify/notify.go](../notify/notify.go#L238) |
| [SMS](https://laravel.com/go/docs/main/sms) | Missing | No bundled SMS sender, Telnyx transport, sender selection or SMS fake. A custom notification channel or connector registration still needs a delivery implementation. | [notify/notify.go](../notify/notify.go#L24) |

### Utilities

| Laravel for Go | Status | Forest behavior and remaining work | Forest source |
| --- | --- | --- | --- |
| [Dates and time](https://laravel.com/go/docs/main/time) | Missing | Go time values are used throughout Forest. A shared application clock with test-time controls, relative formatting and period helpers is missing. | [schedule/schedule.go](../schedule/schedule.go#L98) |
| [Lottery](https://laravel.com/go/docs/main/lottery) | Missing | Feature rollouts are stable per subject. A new random draw per attempt with a deterministic test override is a different operation. | [flags/flags.go](../flags/flags.go#L245) |
| [Strings and numbers](https://laravel.com/go/docs/main/strings) | Missing | Forest has translations. It does not bundle an equivalent set of slug, transliteration, character-aware truncation, numeric and money helpers. These can remain standalone Go library choices. | [i18n/i18n.go](../i18n/i18n.go) |

### Testing

| Laravel for Go | Status | Forest behavior and remaining work | Forest source |
| --- | --- | --- | --- |
| [Testing](https://laravel.com/go/docs/main/testing) | Partial | [Module overrides](../testing/testing.go), HTTP and cookie assertions, GraphQL, WebSocket, SSE, AI replay and MCP tests exist. Gaps include database reset and seed-once fixtures, database assertions, application command input/output, shared clock control and more transport fakes. | [e2e/suite.go](../e2e/suite.go) |

## Capabilities to keep visible

- [Typed request handlers and the contract](content/03-http-controllers.md) let a developer move from a Go type to an OpenAPI definition. [End-to-end tests](../e2e/) also cover GraphQL, WebSocket, SSE, model replay and MCP. These capabilities serve teams building API and AI systems.
- [Optimistic writes](content/orm-data/14-optimistic-locking.md), [row security](content/orm-data/19-row-security.md), [vector indexes](content/orm-data/20-vector-search.md) and [reversible migrations](content/orm-data/16-migrations.md) are useful reasons to choose Forest’s ORM. Laravel Go also documents vector search. Its [migration guide](https://laravel.com/go/docs/main/migrations) explicitly uses forward-only changes.
- [AI and MCP](content/10-ai-workflows-mcp.md), [database and lake compatibility](content/20-compatibility.md) and [standalone applications](../standalone.go) deserve their own evaluation criteria. The absence of a sidebar entry in another manual cannot prove a competing package lacks a feature.

## Teaching existing capabilities

A team can use the current APIs for [cookie authentication and CSRF](content/06-security-auth.md), [two cache tiers](content/batteries-ecosystem/02-cache.md), [dependent jobs](content/ai-workflows-mcp/53-queues.md), [partitioned workers and failure alerts](content/ai-workflows-mcp/54-workers.md), and [overlap prevention](content/ai-workflows-mcp/56-scheduling.md). Those topics belong in existing guides. Each example should explain the scope of its guarantee, especially when a process is replaced or two services share a store.

The [broader documentation review](framework-docs-review.md) records the manual and site checks. Forest’s framework and example Go modules also passed their race-enabled test suites locally. A separate Redis emulator check verified tag eviction after cache backfill, release of a waiting job and routing to a shard. A local HTTP receiver recorded the dead-letter alert. These checks do not validate external cloud transports, hosted AI services or compatibility with a running Laravel binary.
