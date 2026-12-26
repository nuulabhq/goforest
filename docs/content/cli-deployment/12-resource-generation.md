# Generate a tenant-scoped CRUD API

Build an orders module with five HTTP operations, strict request decoding, numbered pages and an in-process test. Prove that two tenants can both have order 1 without seeing or changing each other's data.

## Preview the orders module

Install the [v0.7.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli) and start in a directory where `shop` does not exist. The generated application uses the same Forest release as the CLI.

```bash
forest new shop --module example.org/shop
cd shop
go mod tidy
go list -m github.com/nuulabhq/goforest
forest generate resource Order --tenant --pagination --validation --tests --dry-run
```

Look for `github.com/nuulabhq/goforest v0.7.0` in the module listing. The preview leaves the project unchanged.

```text
  In-memory CRUD at /tenants/:tenant/orders. order.Module() denies all requests until you use order.WithTenant(verifiedTenant).
  WOULD CREATE modules/order/order_resource.go
  WOULD CREATE modules/order/order_resource_test.go
  WOULD REGISTER main.go
```

Use `--dir internal/features` to change the parent directory. Add `--no-register` to leave the application root unchanged. When the v0.7.0 CLI finds one unambiguous `forest.New(nil)` constructor, it imports the generated package and changes the first argument to `[]*forest.Module{order.Module()}`. Confirm `WOULD REGISTER main.go` in the preview. See [manual registration](/docs/getting-started/project-layout#connect-the-feature) for custom layouts.

## Generate and test

```bash
forest generate resource Order --tenant --pagination --validation --tests
go mod tidy
forest routes --dir modules/order
go test -race ./modules/order
```

Look for five routes and a passing `TestOrderResource`. The starter adds the global prefix `/api` at runtime. The scanner shows the paths inside the module.

| Flag | Behavior | Omit it to get |
| --- | --- | --- |
| `--tenant` | Require a verified tenant, check the path before decoding and maintain a separate in-memory store per tenant. | A public collection at `/orders`. Add authorization before deployment. |
| `--pagination` | Sort by ID and return `items`, `total`, `page`, `per_page`, `total_pages`, `has_next` and `has_prev`. | An array sorted by ID. |
| `--validation` | Require a nonblank `name` up to 120 characters. | Optional name. Both variants trim whitespace and use strict JSON decoding. |
| `--tests` | Generate request and response checks for the selected features. | Just the implementation file. |

These options apply to `generate resource`. Use [generate module](/docs/cli-deployment/generate-a-feature) for a service and a controller without the CRUD example.

## Check access before wiring authentication

Start the app with `go run .`. From another terminal try a read and a malformed write.

```bash
curl -i http://localhost:8080/api/tenants/north/orders
curl -i http://localhost:8080/api/tenants/north/orders \
  -H 'Content-Type: application/json' -d '{'
```

**Both requests should return HTTP 401.** The automatically registered `order.Module()` denies access. The credentials in `order_resource_test.go` only exist inside its test app.

To enable access, have your authentication guard establish a principal and use a verified tenant claim or a server-side membership lookup. For example, if your [JWT service](/docs/security-auth/jwt-guard) issues a trusted `tenant_id` in `Claims.Meta`, add this function to the app and import `github.com/nuulabhq/goforest/auth`.

```go
func verifiedTenant(c *forest.Ctx) (string, error) {
    p, ok := auth.PrincipalFromCtx(c)
    if !ok || p == nil || p.Subject == "" {
        return "", forest.Unauthorized("sign in first")
    }
    tenant, _ := p.Meta["tenant_id"].(string)
    if tenant == "" {
        return "", forest.Forbidden("tenant membership required")
    }
    return tenant, nil
}
```

Replace `order.Module()` in the root module list with the following entry. Supply the configured `*auth.JWT` as `tokens`. This example requires a management scope for every operation.

```go
order.WithTenant(verifiedTenant).Guards(
    auth.JWTGuard(tokens),
    auth.ScopesGuard("orders:manage"),
),
```

The default starter has no identity provider. The optional JWT starter issues a subject for its demonstration account. Your issuer must also establish tenant membership and scopes. Never derive membership from the requested path or a client-supplied tenant header. See [action and ownership checks](/docs/security-auth/authorization) for finer permissions.

## Check the HTTP contract

With a credential authorized for `north`, create an order and read the first page. Use a local test credential in `TOKEN`. Keep it out of version control and MCP arguments.

```bash
url=http://localhost:8080/api/tenants/north/orders
curl -i "$url" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"name":"Oak"}'
curl -i "$url?page=1&per_page=10" -H "Authorization: Bearer $TOKEN"
```

Expect HTTP 201 and `{"id":1,"name":"Oak"}` for the first creation in a fresh store. The list returns HTTP 200 with one item. Use `GET /1` and `PUT /1` relative to this collection to read and replace that item. `DELETE /1` returns 204, then the same read returns 404.

Try the following cases or review the corresponding checks in `order_resource_test.go`.

| Request | Expected outcome |
| --- | --- |
| POST with `{"id":1,"name":"Oak"}` | 400. The server assigns IDs and the input type accepts only `name`. |
| GET with `?per_page=101` | 400. The limit is 100. |
| GET with a page beyond the last record | 200 with an empty `items` array. |
| Use a north credential on the south path | 404 before the handler reads the body. |
| Delete order 1 in north, then read order 1 in south using a south credential | South's order remains available if it was created there. |

For durable storage, replace the generated store with a repository. Scope every lookup, count, update and delete by tenant. Use a composite unique key on tenant and ID when IDs are tenant-local. Apply [database pagination](/docs/orm-data/pagination) after the tenant filter. Keep the generated isolation tests when changing storage.

## Let an agent preview the same change

Call `forest_generate_plan` on a fresh project with the following arguments. Review `files`, `registration`, `guidance` and any `warning`. With [write access](/docs/cli-deployment/agent-cli) enabled, send the same arguments to `forest_generate` to apply the plan. Running tests separately requires a trusted execution connection.

```json
{
  "project": ".",
  "kind": "resource",
  "name": "Order",
  "tenant": true,
  "pagination": true,
  "validation": true,
  "tests": true
}
```

Generation refuses to overwrite an existing module or test file. If the version check fails, inspect `go.mod`. It accepts Forest v0.6.0 or later, or a local replacement for development. The preview never opens a replacement destination. Verify that the selected checkout includes the resource APIs by running the generated tests. Remove machine-specific replacements before publishing your app and pin a release that includes the helpers.
