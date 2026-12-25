# Follow a ticket across tenants

Use TimberDesk to test the same ticket through HTTP, a WebSocket notification, a cached read and a conflicting update.

## Create a ticket as one tenant and read it as another

Run the example with a clean SQLite database and storage directory. Start at the repository root with `DATABASE_URL` unset so the sample uses its local default.

```bash
work=$(mktemp -d)
(cd examples && go build -o "$work/desk" ./timberdesk)
(cd "$work" && unset DATABASE_URL && PORT=127.0.0.1:8080 ./desk)
```

In another terminal, create two local test accounts. These commands need `curl` with `--json` support and `jq`. Each registration returns a token for that account's tenant. Keep the values separate for the rest of the exercise.

```bash
api=http://127.0.0.1:8080/api/v1
alice=$(curl -fsS "$api/auth/register" --json '{"tenant_name":"Acme Corp","tenant_slug":"acme","name":"Alice Admin","email":"alice@acme.test","password":"LocalExample!763"}' | jq -er .access_token)
bob=$(curl -fsS "$api/auth/register" --json '{"tenant_name":"Globex Inc","tenant_slug":"globex","name":"Bob Ops","email":"bob@globex.test","password":"LocalExample!987"}' | jq -er .access_token)
```

Create one ticket and warm Alice's read path before Bob tries the same URL. Hold the URL and HTTP method constant. Only the caller changes.

```bash
id=$(curl -fsS "$api/tickets" -H "Authorization: Bearer $alice" --json '{"title":"Database unavailable","body":"The primary returned 503","priority":"high","tags":["db"]}' | jq -er .id)
curl -i "$api/tickets/$id" -H "Authorization: Bearer $alice"
curl -i "$api/tickets/$id" -H "Authorization: Bearer $bob"
curl -i "$api/tickets/$id" -H "Authorization: Bearer $alice"
```

Expect 200, 404 and 200. A 401 points to a missing or invalid token. A 200 for Bob means the isolation check failed. Inspect the tenant predicate and the cache key before adding another feature. Stop the local process with **Ctrl+C**.

## Run the scenario with two independent clients

Open [TimberDesk](/examples/timberdesk) and select `app_e2e_test.go`. The test creates an isolated SQLite database and temporary storage, starts a live HTTP server and registers Acme and Globex. Follow the two clients, Alice and Bob, throughout the file. Each represents a different tenant.

```bash
cd examples
go test -count=1 -v ./timberdesk -run '^TestTimberDeskFullRealWorldE2E$'
```

Expect the named test to pass. The final load-test line includes rates and latency measured on the machine running it. Use the earlier assertions to understand behavior before comparing timings.

## Follow the notification path

Alice connects a WebSocket before creating a ticket. The test first asks to join Globex's presence room and expects an error. It then joins Acme's room and checks for a presence event. The join acknowledgement and presence event are separate messages. An assertion that assumed the first frame always had one particular event type would couple the test to message ordering.

Alice submits `POST /api/v1/tickets`. Keep the returned ticket ID. A successful response establishes that the command created a ticket. The rest of the test checks three independent delivery paths.

| Observation | Where to look if it fails |
| --- | --- |
| A `notification` frame contains the ticket title | WebSocket room membership, event routing and the realtime channel |
| The in-app inbox has one unread item | The notification record and recipient selection |
| The fake mailer saw the expected recipient and subject | Channel registration, template selection and the address used |

If all three are missing, inspect the command and its emitted event before debugging individual transports. If only mail is missing, start at that channel. See [events](/docs/batteries-ecosystem/events) and [WebSockets](/docs/realtime-webhooks/websockets) for smaller tests.

## Check tenant isolation after caching

Bob requests Alice's ID and receives 404. Alice adds a comment and fetches the ticket. The response contains the comment and its author. A second read has `X-Cache: HIT`. A useful extension is to repeat Bob's read immediately after Alice's cache hit.

```go
// Insert after Alice's X-Cache assertion in the example test.
bob.Get("/api/v1/tickets/" + ticketID).Do().ExpectStatus(404)
```

This probes the warm-cache path independently of the original lookup. When adapting the example, include the dimensions that change visibility in [the cache key](/docs/batteries-ecosystem/cache) or perform the access check before returning cached content.

## Handle two editors

The first patch sets the ticket to `in_progress` with version 1. It returns version 2. A second patch tries to resolve the same ticket with version 1 and receives 409. Treat that result as a conflict. Refresh the record and let the editor compare the new state with their intended change before resubmission. Automatically replacing the supplied version with the latest value would defeat the lost-update check.

For a focused regression, assert the final state after the rejected edit as well as its status code. Use the same principle in the [trail log tutorial](/docs/learn) when checking that a rejected edit leaves the previous value intact.
