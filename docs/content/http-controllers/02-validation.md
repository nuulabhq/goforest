# Bind and validate requests

Accept a trail reservation with a path parameter, an optional query value and a JSON body. Return useful errors for malformed input, invalid values and a rule involving two fields.

## Keep input and output distinct

A reservation request describes the desired dates. A response might include an assigned ID or approval status. Define separate Go types so a change to the returned data cannot silently expand the set of writable fields.

[Handle](/reference/forest#Handle) decodes an applicable JSON body, binds path, query and header fields, applies pipes and runs [Validate](/reference/forest#Validate). The handler runs after these checks succeed. A typed POST defaults to `201`. A PUT or GET with a response normally returns `200`.

## Accept a reservation

Use a struct for all the data required to place a booking. The booking service receives validated input and returns a receipt. A typed handler lets Forest build the OpenAPI schema and the runtime binder from the same definitions.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest"
)

type Reserve struct {
	Trail string `path:"trail" json:"-" validate:"required"`
	Party int    `query:"party" json:"-" default:"1" validate:"required,min=1,max=8"`
	Name  string `json:"name" validate:"required,min=2"`
	Start int    `json:"start" validate:"required,min=1,max=30"`
	End   int    `json:"end" validate:"required,min=1,max=31"`
}
type Receipt struct {
	BookingID string `json:"booking_id"`
}

func (r Reserve) Validate() error {
	if r.End > 0 && r.Start >= r.End {
		return forest.ValidationErrors{{
			Field: "end", Rule: "after_start", Message: "end must follow start",
		}}
	}
	return nil
}

type Book func(context.Context, Reserve) (Receipt, error)

func MountReservations(r *forest.Router, book Book) {
	r.POST("/reserve/:trail", forest.Handle(func(c *forest.Ctx, req Reserve) (Receipt, error) {
		return book(c.Context(), req)
	})).Pipes(forest.TrimStringsPipe()).
		Response(400, "Invalid request encoding").
		Response(422, "Invalid party or dates")
}
```

Call `MountReservations(app.Router(), service.Book)` during startup. The example uses day numbers in one planning period so the cross-field rule stays visible. A real booking service should also enforce availability when it commits the reservation.

```bash
curl -i -X POST 'http://127.0.0.1:8080/reserve/cedar?party=2' \
  -H 'Content-Type: application/json' \
  -d '{"name":"  Lee  ","start":8,"end":10}'
```

The service receives `Trail: "cedar"`, `Party: 2` and `Name: "Lee"`. A successful receipt yields `201`. Changing `end` to `8` produces a validation error with the rule `after_start`. Using `party=two` fails earlier during integer conversion. Neither rejection calls `book`.

## Require one JSON value

Some APIs expect a complete JSON document on every write. In Forest v0.6.0 or later, use [HandleJSON](/reference/forest#HandleJSON) when a missing body, `null`, trailing data or a failed validation rule should return `400`. Use `Handle` if the body is optional or your clients rely on `422` for validation errors.

```go
// Requires Forest after v0.5.0.
package example

import (
	"github.com/nuulabhq/goforest"
)

type Order struct {
	SKU   string `path:"sku" json:"-" validate:"required"`
	Units int    `json:"units" validate:"required,min=1,max=50"`
}

type Receipt struct {
	ID string `json:"id"`
}

func MountOrders(r *forest.Router, verify func(string) bool, save func(Order) (Receipt, error)) {
	r.Group("/orders", forest.BodyLimit(16 << 10)).
		POST("/:sku", forest.HandleJSON(func(_ *forest.Ctx, order Order) (Receipt, error) {
			return save(order)
		})).Guards(forest.HeaderGuard("X-Order-Key", verify))
}
```

Try `POST /orders/map-01`. The header guard accepts one nonblank value and passes the whole value to your verifier. The key check runs before binding, even when the body is malformed.

| Header and body | Result | Calls to `save` |
| --- | --- | ---: |
| Missing key and incomplete JSON | `401` | 0 |
| Valid key and `{"units":2}{}` | `400` | 0 |
| Valid key and `{"units":0}` | `400` with field details | 0 |
| Valid key and `{"units":2}` | `201` and the receipt on success | 1 |

For a plain Forest handler, call `c.BindJSONStrict(&input)` to decode and validate just the body. Both helpers read the entire payload, so set a [body limit](/reference/forest#BodyLimit). Both accept unknown fields under standard Go JSON rules. Use a narrow input type and keep trusted fields out of the JSON mapping.

Run `forest api forest.HandleJSON --version checkout` at the framework root for a [complete server and request test](/docs/cli-deployment/api-lookup#exercise-the-http-examples-in-a-checkout).

## Choose the right tags

| Tag | Behavior to verify |
| --- | --- |
| `path:"trail"` | Reads the named route segment. Keep its spelling consistent with the router. |
| `query:"party" default:"1"` | The default applies when the parameter is absent. An explicitly empty integer is a conversion error. |
| `header:"X-Region"` | Reads the HTTP header when present. Add a required rule if a missing value is invalid. |
| `json:"-"` | Keeps a route, query or header field out of JSON decoding. |
| `validate:"required,min=2"` | Requires a nonzero value and applies the minimum. String length is measured in runes. |

Zero values deserve explicit tests. An optional numeric field with `min=1` can skip its minimum when the value is zero. Add `required` to reject zero. For a PATCH where `false` is a meaningful value, a `*bool` distinguishes an omitted field from an explicit false. A JSON null and a missing field both produce a nil pointer with ordinary decoding.

## Make errors useful to callers

When building a client, use the status to select a response path and the field and rule names to associate errors with controls. For example, a reservation form can highlight `end` for `after_start` while leaving the existing start value untouched. Keep the message as display text. A later wording change or translated response should leave the form behavior intact. The test deliberately checks the rule name so that rephrasing the message does not force a contract change.

[TrimStringsPipe](/reference/forest#TrimStringsPipe) trims exported string fields, including fields in nested structs. It can change input where whitespace is meaningful. Scope it to the relevant routes. An invalid JSON body fails before a pipe can repair it.

Field rules recurse into nested structs and slices of structs, producing paths such as `guests[0].name`. A request's custom `Validate` method can return `forest.ValidationErrors` for client-addressable errors. An ordinary custom error becomes a failure on field `_` with rule `custom`. The validator can report both tag failures and custom errors, so check whether required inputs are present before performing cross-field comparisons.

Keep database availability and reservation conflicts in the service layer. A syntactically valid request can still conflict with another reservation. Return `forest.Conflict` for that case and document the response alongside the [generated contract](/docs/http-controllers/openapi).

Run `go test . -run TestAppModulesDIValidationAndOpenAPI` and inspect the [booking application](/examples/05_booking_platform) for a larger domain example.

## Put the boundary under test

Save this as `reservation_test.go` and run `go test -v reservation_test.go`. The example uses day numbers within one planning period so the relationship between the fields is easy to see.

```go
package example_test

import (
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
)

type Reserve struct {
	Trail string `path:"trail" json:"-" validate:"required"`
	Party int    `query:"party" json:"-" default:"1" validate:"required,min=1,max=8"`
	Name  string `json:"name" validate:"required,min=2"`
	Start int    `json:"start" validate:"required,min=1,max=30"`
	End   int    `json:"end" validate:"required,min=1,max=31"`
}

func (r Reserve) Validate() error {
	if r.End > 0 && r.Start >= r.End {
		return forest.ValidationErrors{{
			Field: "end", Rule: "after_start", Message: "end must follow start",
		}}
	}
	return nil
}

func TestReservationInput(t *testing.T) {
	app := forest.New(nil)
	app.Router().POST("/reserve/:trail", forest.Handle(
		func(c *forest.Ctx, r Reserve) (map[string]any, error) {
			return map[string]any{"trail": r.Trail, "party": r.Party, "name": r.Name}, nil
		},
	)).Pipes(forest.TrimStringsPipe())
	api := e2e.Start(t, app)

	body := map[string]any{"name": "  Ada  ", "start": 4, "end": 7}
	api.Post("/reserve/cedar").JSON(body).Do().ExpectCreated().
		ExpectJSONPath("$.trail", "cedar").
		ExpectJSONPath("$.party", 1).
		ExpectJSONPath("$.name", "Ada")
	api.Post("/reserve/cedar?party=two").JSON(body).Do().
		ExpectStatus(400).ExpectJSONPath("$.code", "bad_request")
	api.Post("/reserve/cedar?party=9").JSON(body).Do().
		ExpectStatus(422).ExpectJSONPath("$.details[0].field", "party")
	body["end"] = 3
	api.Post("/reserve/cedar").JSON(body).Do().
		ExpectStatus(422).ExpectJSONPath("$.details[0].rule", "after_start")
}
```

The first request omits `party`, so the binder uses the default. The second supplies a string where an integer is required. The third parses as an integer but exceeds the allowed range. The last request fails the rule relating the start and end dates. The distinction helps a client decide which part of its form needs correction.
