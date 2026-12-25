# Choose a frontend, authentication and deployment

Build a small trail directory with SQLite and a Vue greeting form. Sign in as its local operator, check the protected endpoint and package the application for Docker.

## Start with net/http

With the v0.6.0 CLI, use the third wizard option or create the smallest starter directly.

```bash
forest new cedar --starter minimal --module example.org/cedar --verify
cd cedar
go run .
```

Open `http://localhost:8080/hello`. You should see `Hello, Forest!`. The starter has one application file, a `newRouter() http.Handler` function and an in-process test. Register an existing `http.HandlerFunc` directly on `app.Router()`. Exercise it through `httptest.NewRecorder`. The CLI refuses database, authentication, frontend and Docker flags in this mode so a requested security feature cannot be silently dropped. Use `--starter api` for the modular application below.

### Try an unreleased library

Run `forest new ../cedar-next --starter minimal --forest-dir "$PWD" --verify` from a trusted Forest checkout. This writes a local replacement into the new go.mod and tests the app against those sources. The development CLI normally selects the last published dependency. A stable CLI selects its own library version. Replace machine-specific paths with a published module version before sharing a project. See the [task context guide](/docs/cli-deployment/task-context) for explicit API selection.

## Create a working service

Use the [v0.6.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli). A v0.5.0 CLI only accepts the project name and Go module path.

```bash
forest new trail-guide --module example.org/team/trail-guide \
  --database sqlite --orm forest --auth jwt --frontend vue --docker
cd trail-guide
go mod tidy
(cd web && pnpm install && pnpm build)
go test ./...
forest migrate
forest seed
go run .
```

Open [the greeting page](http://localhost:8080/) and submit a name. The Vue component calls `GET /api/greetings/:name`. Visit [page two of the trails](http://localhost:8080/api/trails?page=2&per_page=2) for the third seeded row, Pine Ridge. Use `PORT=9090 go run .` if 8080 is occupied. Set the same port in the examples below.

The [database commands guide](/docs/cli-deployment/database-commands) covers PostgreSQL, MySQL, direct `database/sql` queries and migrations. To return a page of results, see [pagination](/docs/orm-data/pagination).

## Select the frontend

Already have a frontend? Use the default HTTP API and [connect your own client](/docs/http-controllers/frontends). The [logo directory](/docs#frontends) links to examples for other frameworks.

| Flag | Files to edit | What starts the page |
| --- | --- | --- |
| `--frontend none` | Your API modules | The server exposes the API and documentation. This is the default. |
| `--frontend html` | `web/index.html` and `web/assets/site.css` | A Go template receives the name on a GET and escapes it in the response. |
| `--frontend vue` | `web/src/vue.js` and `web/src/request.js` | Vue handles the form and renders the greeting from the API. |
| `--frontend react` | `web/src/react.jsx` and `web/src/request.js` | React mounts on the greeting form and displays the JSON result. |

Each web option adds `website.go`. The website module skips the global prefix so the form lives at `/` while JSON routes stay under `/api`. Vue and React use esbuild to bundle their application code into `web/assets/app.js`. Go embeds the page, stylesheet and optional bundle into the executable.

After changing a component, run `(cd web && pnpm build)` and restart the Go application. Without the bundle, the page uses the server-rendered form. Check the browser network panel for `/app.js` if you expected a client-side update and saw a page reload. The HTML choice needs only Go.

## Verify a JWT login

The JWT starter creates local credentials in `.env`. Each new project gets a different password and signing key. The file is excluded from Git and the Docker build context. Use a separate set of deployment credentials. The example has one configured account and no signup or recovery endpoints.

In a second terminal, start in the project directory. The following commands use `jq` to build the JSON request and extract the access token. Load only the file generated for this new project.

```bash
base=http://127.0.0.1:8080
curl -i "$base/api/me"
(
  set -a
  . ./.env
  set +a
  token=$(jq -n '{user: env.LOGIN_USER, password: env.LOGIN_PASSWORD}' |
    curl -fsS -H 'Content-Type: application/json' --data-binary @- "$base/api/login" |
    jq -er '.access_token')
  curl -fsS -H "Authorization: Bearer $token" "$base/api/me"
)
```

The first request returns 401. A successful login issues a token with HTTP 201. The authenticated request returns `{"subject":"timber"}`. An invalid password returns 401. Access tokens expire after 15 minutes. The [JWT guard guide](/docs/security-auth/jwt-guard) shows how to protect more routes and check scopes.

```mermaid
sequenceDiagram
    participant B as Client
    participant L as POST /api/login
    participant M as GET /api/me
    B->>M: No credentials
    M-->>B: 401
    B->>L: User and password
    L-->>B: 201 with access_token
    B->>M: Authorization Bearer token
    M-->>B: 200 with subject
```

The starter protects `/api/me`. Greetings, trails, health checks and API documentation remain public. To add real user accounts, replace the operator lookup in `auth.go` with your user repository. Review [authentication strategies](/docs/security-auth/passport) and [authorization](/docs/security-auth/authorization) before accepting external traffic.

## Use an API key instead

Choose `forest new trail-client --auth api-key` for a service client. Run `go mod tidy` and `go run .` in that directory after stopping the other server. This variant creates `API_KEY` in its own `.env` and accepts an `X-API-Key` header on `/api/me`. It omits the password login route.

```bash
(
  . ./.env
  curl -fsS -H "X-API-Key: $API_KEY" http://127.0.0.1:8080/api/me
)
```

Expect `{"subject":"api-key"}`. For either auth choice, environment variables take precedence over the credential file. The executable reads `PORT`, `DATABASE_URL` and queue settings from the process environment. Export those separately when running outside Compose.

## Run the generated Compose service

Return to the first project and stop its local server. The `--docker` flag adds a Dockerfile for the application, a `.dockerignore` and `compose.yaml`. Run `go mod tidy` before building so Docker can copy the dependency checksums.

```bash
docker compose config --quiet
docker compose build
docker compose run --rm app migrate
docker compose run --rm app seed
docker compose up
```

The SQLite service uses its own named volume mounted at `/data`. The seed command populates this volume separately from the host database. Compose binds the HTTP port to loopback. For PostgreSQL and MySQL, set `DATABASE_URL` to an address reachable from inside the container. Run migrations against a new development database before trying the sample seeder.

The build compiles Vue or React in a separate Node stage, then copies the assets into the Go build. The final image runs the application binary as a non-root user. Run `docker compose down` to remove the service and keep its database volume. See [deploy a service](/docs/cli-deployment/deploy-a-service) for the release checklist.
