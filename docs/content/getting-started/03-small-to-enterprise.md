# Grow a trail service from one route to multiple teams

Start with a tested HTTP service, move its data into SQLite and exercise a background worker. Then put tenant checks, migration rehearsal and recovery tests around the same service before handing it to multiple teams.

## Start with a working vertical slice

Install the [v0.7.0 CLI](/docs/getting-started#scaffold-a-new-application). Choose SQLite up front to keep the example self-contained. Use a new directory and leave `DATABASE_URL` unset so the starter uses its local database.

```bash
forest new ranger --module example.com/ranger --database sqlite --verify
cd ranger
forest doctor --json
forest routes
go run . migrate dry-run
go run . migrate up
go run . seed
go run .
```

In a second terminal, check readiness, a typed path parameter and a paginated database result.

```bash
curl -i http://localhost:8080/ready
curl -i http://localhost:8080/api/greetings/Cedar
curl -i 'http://localhost:8080/api/trails?page=1&per_page=2'
```

Expect a successful readiness response, a greeting containing Cedar and two of the three seeded trails. A missing table means the server and migration command disagree about the database or the first migration has yet to run. Stop the server before making the changes below.

Open `modules/greeting/greeting.go`. The controller binds a name into `GreetReq` and calls a service. Request `/api/greetings/X` and check the validation failure. Add both requests to `api_test.go` using its existing in-process test pattern. The [HTTP guide](/docs/http-controllers) explains where binding and guards run.

## Add a second feature without splitting the process

```bash
forest g module permits --dry-run
forest g module permits
forest context --agents
go test -race ./...
go run . queue work --once
```

Inspect the registration in `main.go` and move permit rules into the generated service. The sample worker processes a greeting in memory. To exercise cross-process delivery, set `FOREST_REDIS_ADDR` to a disposable Redis service in both terminals, enqueue with `go run . queue push --name Cedar` and run the worker again. A memory queue is private to one process.

## Establish the tenant boundary

The starter has public routes. Before putting real customer records in it, require authenticated identity, derive the active tenant from verified membership and use that tenant in each database query. Include it in uniqueness constraints, cache keys and job payloads. A worker must recheck authorization before applying a delayed change.

Write a pair of tests for every read and write. Create permits for two tenants, reuse the same local permit ID, then read and mutate the second tenant’s permit with the first tenant’s session. Assert the response, both stored values and the audit history. A rejected request must leave state unchanged. See [security and authentication](/docs/security-auth) and [module visibility](/docs/architecture-di).

## Move to a shared database

Keep the original SQLite app as a fast local test. Follow the [database commands](/docs/cli-deployment/database-commands) and generate a separate PostgreSQL starter in a scratch directory to compare its driver and connection setup. Changing the URL alone cannot change the compiled driver. Add forward-compatible schema changes first, backfill in batches and remove obsolete columns only after the old service has drained.

| Failure to rehearse | Evidence to collect |
| --- | --- |
| Two deploys attempt the same migration | One applied version and one history entry |
| A worker stops after a provider accepts a request | The next worker reconciles the original idempotency key before retrying |
| A database role loses write access | Readiness reports dependency failure if its configured check requires that access. Migration inspection remains read-only on v0.6.0. |
| An agent tries to deploy a different build | The server rejects the revision before contacting the provider |

## Prepare the release

Run `forest doctor --json` and `go test -race ./...` against the final code. Use [observability](/docs/observability-benchmarks) to compare p95 latency, errors and allocations with the prior build. [Preview the deployment](/docs/cli-deployment/cloud-deployments), pin the reviewed revision and verify the same readiness and trail requests after rollout. Keep a tested rollback path and a backup taken before the migration.
