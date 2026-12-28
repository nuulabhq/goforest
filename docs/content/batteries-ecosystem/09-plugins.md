# Build a Forest plugin

Give two park services the same visitor lookup. Write the Go handler once, choose which callers may use it and ship the client types alongside the service.

## Create the first release

Install Go 1.26 or later and the [Forest v0.9.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli). The CLI generates a standalone module that depends on the published Forest Go module. Keep this terminal open for the [registry walkthrough](/docs/batteries-ecosystem/plugin-registry).

```bash
export LAB="$(mktemp -d)"
cd "$LAB"

forest plugin new acme/trails \
  --features rest,sdk,ai,mcp,graphql --database sqlite --dry-run
forest plugin new acme/trails \
  --features rest,sdk,ai,mcp,graphql --database sqlite
forest plugin scan --from trails --strict
(cd trails && go mod tidy)
forest plugin doctor trails
forest plugin test trails
```

The preview lists the files. The second command creates a standalone Go module in `trails/`. The test calls `lookup` with `{"name":"Timber"}` and expects `{"message":"Hello, Timber!"}`. No model provider, running database or API key is needed.

Run `forest plugin new` without a name for the interactive wizard. For a small internal service, `--features service` produces a Go binding and test without any public endpoint. Without a feature selection, the CLI includes REST, SDK, AI and MCP support. Adding GraphQL also selects a database. Choose `sqlite`, `postgres` or `mysql` to match the host.

For a third-party package, follow [Scan plugins and packages](/docs/batteries-ecosystem/plugin-security) before running Go commands. The plugin test command builds a reviewed snapshot offline. Run `go mod tidy` first on your own trusted module so Go has the dependencies cached. For local SDK development, supply `--forest-dir /path/to/goforest` to both `plugin new` and `plugin test`.

## Find the owner of each change

| When you need to change something | Start here |
| --- | --- |
| Stable ID, version, required settings or exposed actions | `forest.plugin.json` |
| Input validation and the lookup itself | `plugin.go` and `plugin_test.go` |
| Browser calls or a new frontend adapter | Generated `sdk/actions.ts` and `sdk/actions.json` |
| Models, relationships, access rules or tables | `blueprint.json` |
| Pending SQL and its source snapshots | `migrations/001.sql` and `migrations/history.json` |
| Database routes and typed model queries | Generated `database_gen.go` and `sdk/forest.schema.json` |

Use a stable `publisher/name` identifier. Routes, tool names and the database namespace depend on it. In `config`, list required environment variable **names**. Read their values through the host's [configuration](/docs/batteries-ecosystem/configuration) at startup. Review every distributed file before publishing.

## Bind one action to several callers

Open `trails/forest.plugin.json`. The `lookup` action declares a string input called `name`, a string output called `message`, a REST path and opt-ins for each client. The server validates the wire shape and checks the Go binding against these fields. Use `string`, `boolean`, `integer` or `number`. For an optional value where omission differs from zero, use a pointer with `omitempty` and set `optional` to true. Encode identifiers beyond JavaScript's safe integer range as strings.

The generated `New` function in `plugin.go` already binds the greeting. The following standalone alternative shows the same contract with a directory lookup supplied by the host. A host can pass nil for either tool registry to keep that interface private.

```go
package example

import (
	"context"
	"errors"
	"strings"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/plugin"
	"github.com/nuulabhq/goforest/tools"
)

type Visitor struct {
	Name string `json:"name"`
}

type Greeting struct {
	Message string `json:"message"`
}

func (v Visitor) Validate() error {
	if strings.TrimSpace(v.Name) == "" || len(v.Name) > 120 {
		return errors.New("provide a visitor name of 1 to 120 bytes")
	}
	return nil
}

func VisitorModule(contract []byte, policy plugin.Options,
	find func(context.Context, Visitor) (Greeting, error),
	agents *tools.Registry, server *mcp.Server,
) (*forest.Module, error) {
	p, err := plugin.Load(contract, policy)
	if err != nil {
		return nil, err
	}
	if err := plugin.Bind(p, "lookup", find); err != nil {
		return nil, err
	}
	if agents != nil {
		if err := p.RegisterAI(agents); err != nil {
			return nil, err
		}
	}
	if server != nil {
		if err := p.RegisterMCP(server); err != nil {
			return nil, err
		}
	}
	return p.Module()
}
```

Pass the contents of `forest.plugin.json` as `contract`. Add the returned module to `forest.New` once. Pass the populated registry to an [agent](/docs/ai-workflows-mcp/agents) or serve the [application MCP server](/docs/ai-workflows-mcp/mcp-server). A tool caller sees `acme__trails__lookup`. The same action accepts a JSON POST at `/api/plugins/acme/trails/lookup` on the API starter. The starter supplies the first `/api`.

A missing Go field causes a binding error at startup. An extra request field fails with HTTP 400. Use `Content-Type: application/json` and keep the object within 1 MiB. For private operations, set `permission` even when `read_only` is true.

## Require approval for writes

Suppose the next action closes a trail. Declare `read_only: false` and a permission such as `trails.close`. For a mutation exposed to AI or MCP, also set `approval: true`. The host supplies `plugin.Options.Authorize` and `plugin.Options.Approve`. A missing required callback or a returned error stops the invocation before the handler runs.

Check the authenticated caller, tenant and resource in the host. Bind approval to that caller, the plugin ID, action and exact arguments in `plugin.Invocation`. Consume it once. Reject expired or changed requests. A name or role sent by a model cannot establish the caller's identity.

This test exercises the shared call path without giving an agent access to a real trail.

```go
package example_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nuulabhq/goforest/plugin"
)

func TestClosureNeedsApproval(t *testing.T) {
	contract := []byte(`{
		"schema_version":1, "id":"acme/trails", "version":"v0.1.0",
		"forest":"v0.8.0", "description":"Trail management",
		"features":["service","ai"], "actions":[{
			"name":"closeTrail", "description":"Close one trail",
			"input":{"slug":{"type":"string"}}, "output":{},
			"ai":true, "read_only":false, "permission":"trails.close", "approval":true
		}]
	}`)
	p, err := plugin.Load(contract, plugin.Options{
		Authorize: func(context.Context, plugin.Invocation) error {
			return nil // This test simulates a ranger who has permission.
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	type Trail struct {
		Slug string `json:"slug"`
	}
	called := false
	err = plugin.Bind(p, "closeTrail", func(context.Context, Trail) (struct{}, error) {
		called = true
		return struct{}{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Call(t.Context(), "closeTrail", []byte(`{"slug":"cedar"}`))
	if !errors.Is(err, plugin.ErrApprovalRequired) || called {
		t.Fatalf("handler called = %v, error = %v", called, err)
	}
}
```

## Generate a database and its endpoints

The sample blueprint connects a collection to its items. Examine the foreign key, the `items` relation and the policy's list of readable fields. In `trails/blueprint.json`, merge this entry into `models.Item.fields`, keeping the other fields.

```json
{ "distance_km": { "type": "float", "nullable": true } }
```

Include `distance_km` in `models.Item.policy.fields` for clients to see it and in `models.Item.policy.writable` for editors to set it. Then preview the new migration and regenerate the model contract.

```bash
forest plugin sync trails --dry-run
forest plugin sync trails
forest plugin doctor trails
forest plugin test trails
```

The preview shows an `ALTER TABLE` adding the nullable column in `migrations/002.sql`. Review the SQL and commit it with the updated blueprint, history and generated files. Previously issued migrations must stay intact. If a proposed change would discard data, stop and plan a separate migration. Use [blueprint policies](/docs/cli-deployment/generated-apis) to review any newly visible field.

The host owns the connection pool. In its migration command, import the installed package as `trails` and use a matching `*sql.DB`. These calls show pending SQL without running it.

```go
runner, err := trails.Migrator(db)
if err != nil {
	return err
}
statements, err := runner.DryRun(ctx)
if err != nil {
	return err
}
for _, statement := range statements {
	fmt.Println(statement)
}
```

After reviewing the plan and preparing a backup, apply with `_, err = runner.Up(ctx)` in the migration command. In application startup, mount the database routes separately with `trails.DatabaseModule(db, api.Options{Authenticate: authenticate})`. Check the returned error before adding the module. Import `api` from `github.com/nuulabhq/goforest/blueprint/api`. The callback returns a verified `api.Principal` with an ID and roles. The example grants reads to `reader` and `editor`, and writes to `editor`. Anonymous callers have neither role.

On the API starter, REST collection paths begin at `/api/plugins/acme/trails/api/` followed by the table name from the blueprint. GraphQL listens at `/api/plugins/acme/trails/graphql`. Use `/api/plugins/acme/trails` as the model client's base URL. Keep the namespaced table names Forest generated, including the publisher-specific prefix.

After mounting the module, authenticate as a reader and request the new field through the relationship.

```graphql
query TrailDistances {
  listCollection {
    name
    items { name distance_km }
  }
}
```

An empty database returns an empty list. If the query fails with an unknown field, check the policy's field list, run `forest plugin doctor trails` and confirm the host is running the updated release.

## Connect optional integrations

| Wizard option | What the host connects |
| --- | --- |
| `command` | Register `trails.Command` with the [starter console](/docs/cli-deployment/application-commands) |
| `webhook` | Mount `trails.WebhookModule(secret, dedupe)` with a signing secret and shared delivery store |
| `job` | Register `trails.HandleJob` for `trails.JobType` and enqueue the job from `trails.NewJob` |
| `workflow` | Register `trails.Workflow()` and run `acme/trails.lookup` with a visitor name |

For a working example of all four, inspect `forest plugin inspect forest/dispatch --source`. Continue with [publishing, installing and calling the plugin](/docs/batteries-ecosystem/plugin-registry).

## Connect a client

Use [the client contracts](/docs/batteries-ecosystem/plugin-clients) to bind the lookup to a frontend, share the active SDK session or write a native adapter without a UI dependency.
