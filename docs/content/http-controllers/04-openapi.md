# Publish and test OpenAPI

Generate an API document from a typed trail endpoint, check that path and body fields appear in the right places, and compare the published response with a real request.

## Define the contract from a client’s perspective

A client creating a note needs to know which URL identifies the trail, which fields to send as JSON and how to handle an invalid note. The Go handler alone answers part of that question. Its request type describes the inputs, and its result describes a successful response. Add a summary, a useful description and the failure statuses a client can act on.

[WithOpenAPI](/reference/forest#WithOpenAPI) mounts the OpenAPI 3.1 document at `/openapi.json` and an interactive explorer at `/docs` by default. These routes stay at the application root. The application prefix still applies to your own endpoints.

## Publish a note operation

Install the explorer and JSON document when constructing the application. Give the operation a description that explains where its inputs come from, and include errors a caller can address.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest"
)

type AddTrailNote struct {
	Trail string `path:"trail" json:"-" validate:"required"`
	Text  string `json:"text" validate:"required,min=3,max=140"`
}
type TrailNote struct {
	Trail string `json:"trail"`
	Text  string `json:"text"`
}

func NotesAPI(save func(context.Context, AddTrailNote) (TrailNote, error)) *forest.App {
	app := forest.New(nil, forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title: "Trail notes", Version: "1.0", SpecPath: "/openapi.json", DocsPath: "/docs",
		}))
	app.Router().POST("/trails/:trail/notes", forest.Handle(
		func(c *forest.Ctx, req AddTrailNote) (TrailNote, error) {
			return save(c.Context(), req)
		},
	)).Summary("Add a trail note").Tags("notes").
		Description("Use the trail ID from the list endpoint and supply the note text in JSON.").
		Response(400, "Malformed JSON").Response(422, "Invalid note")
	return app
}
```

Pass `service.SaveNote` to `NotesAPI`, start your app and visit `/docs`. In the notes operation enter `cedar` in the path field. The JSON editor should offer a `text` property. The path ID has `json:"-"` so callers provide it only in the URL. A successful POST returns `201` and the stored note.

You can review the operation without opening the explorer. With `jq` available, fetch the JSON directly.

```bash
curl -fsS http://127.0.0.1:8080/openapi.json |
  jq '.paths["/api/trails/{trail}/notes"].post | {parameters, requestBody, responses}'
```

Look at the operation's response codes before generating a client. An endpoint can return a useful error even when a generated client has no typed representation for its body. Keep an integration check for that body alongside the specification.

## Inspect the important sections

| JSON location | What to verify |
| --- | --- |
| `info` | Title and contract version. The OpenAPI format version lives separately in `openapi`. |
| `paths` | Final path after global prefixes and URI version expansion, with braces around parameters |
| `parameters` | Path, header and query fields with their names and required flags |
| `requestBody` | Media type and reference to the input schema |
| `components.schemas` | Property names, required lists and constraints such as length and allowed values |
| `responses` | Expected success status and descriptions for additional errors |

Keep input and output types distinct. The generator uses the Go type name for a named component. If two packages both expose a type called `CreateRequest`, give the public request types distinct names and inspect their generated references. A custom `Validate` method cannot infer a description of the relationship between two fields. Explain cross-field rules in the operation description.

## Check metadata against runtime behavior

[RouteBuilder.Response](/reference/forest#RouteBuilder.Response) documents an extra status. It does not change the success status the handler sends. When you manually write a response, verify the concrete body and status against the generated operation.

The same distinction applies to `Security`. A declared security scheme describes what a client should supply. Attach a guard to enforce the actual policy and include a failing request in the test. Guarded operations can receive a default bearer scheme, so check the resulting document if the service uses another mechanism.

## Share a reviewable artifact

After `app.Init(ctx)` succeeds, [App.OpenAPISpec](/reference/forest#App.OpenAPISpec) returns the assembled specification. You can serialize it during a build or fetch the public path from a running test deployment. Compare removed paths, new required fields and narrower accepted ranges before merging a change.

The interactive explorer makes real requests. Aim it at a test deployment when demonstrating mutations. For another runnable example, start [the trail log](/docs/learn) and inspect the `PUT /trails/{id}` request and its `422` response.

## Test the document and the actual operation

Save this as `contract_test.go` and run `go test -v contract_test.go`. The suite checks the public JSON representation of the document through the same HTTP server the client uses.

```go
package example_test

import (
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
)

type AddTrailNote struct {
	Trail string `path:"trail" json:"-" validate:"required"`
	Text  string `json:"text" validate:"required,min=3,max=140"`
}

type TrailNote struct {
	Trail string `json:"trail"`
	Text  string `json:"text"`
}

func TestNoteContract(t *testing.T) {
	app := forest.New(nil,
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{Title: "Trail notes", Version: "1.0"}),
	)
	app.Router().POST("/trails/:trail/notes", forest.Handle(
		func(c *forest.Ctx, req AddTrailNote) (TrailNote, error) {
			return TrailNote{Trail: req.Trail, Text: req.Text}, nil
		},
	)).Summary("Add a trail note").
		Tags("notes").
		Response(400, "Malformed JSON").
		Response(422, "Invalid note")

	api := e2e.Start(t, app)
	const op = "$.paths./api/trails/{trail}/notes.post"
	const schema = "$.components.schemas.AddTrailNote"
	api.Get("/openapi.json").Do().ExpectOK().
		ExpectJSONPath("$.openapi", "3.1.0").
		ExpectJSONPath("$.info.title", "Trail notes").
		ExpectJSONPath(op+".parameters[0].in", "path").
		ExpectJSONPath(op+".parameters[0].name", "trail").
		ExpectJSONExists(op+".responses.201").
		ExpectJSONPath(op+".responses.422.description", "Invalid note").
		ExpectJSONLen(schema+".properties", 1).
		ExpectJSONPath(schema+".properties.text.minLength", 3)

	const path = "/api/trails/cedar/notes"
	api.Post(path).JSON(map[string]string{"text": "Dry ground"}).Do().
		ExpectCreated().ExpectJSONPath("$.trail", "cedar")
	api.Post(path).JSON(map[string]string{"text": "?"}).Do().
		ExpectStatus(422).ExpectJSONPath("$.details[0].rule", "min")
}
```

The handler echoes the accepted note. Add your repository call there if the route needs to persist it. The test still checks the contract separately from persistence.

Change `min=3` to `min=5`. The schema assertion should fail even though both example requests still return the same statuses. This catches a breaking change that ordinary happy-path tests could miss.

For an initial smoke test, [Suite.AssertOpenAPIValid](/reference/e2e#Suite.AssertOpenAPIValid) checks the endpoint, the `3.1.0` version and the presence of a paths object. Add explicit operation and component checks like those above for each contract your clients depend on.
