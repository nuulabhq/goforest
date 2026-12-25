package main

import (
	"testing"

	"github.com/nuulabhq/goforest/e2e"
)

func TestReplaceAndSort(t *testing.T) {
	api := e2e.Start(t, newApp())
	api.Put("/trails/cedar").JSON(Trail{Name: "Cedar Loop", KM: 4}).Do().ExpectOK()
	api.Put("/trails/ash").JSON(Trail{Name: "Ash Falls", KM: 6}).Do().ExpectOK()
	api.Put("/trails/cedar").JSON(Trail{ID: "ash", Name: "Cedar Loop", KM: 5}).
		Do().ExpectOK().ExpectJSONPath("$.id", "cedar")

	api.Get("/trails").Do().ExpectOK().ExpectJSONLen("$", 2).
		ExpectJSONPath("$[0].id", "ash").ExpectJSONPath("$[0].km", 6).
		ExpectJSONPath("$[1].id", "cedar").ExpectJSONPath("$[1].km", 5)
}

func TestInvalidTrail(t *testing.T) {
	api := e2e.Start(t, newApp())
	api.Put("/trails/cedar").Body("application/json", []byte("{")).
		Do().ExpectStatus(400).ExpectJSONPath("$.code", "bad_request")
	api.Put("/trails/cedar").JSON(Trail{Name: "C", KM: 4}).
		Do().ExpectStatus(422).ExpectJSONPath("$.code", "validation_error").
		ExpectJSONPath("$.details[0].rule", "min").
		ExpectJSONPath("$.details[0].message", "name must be at least 3 characters")
	api.Put("/trails/cedar").JSON(Trail{Name: "Cedar Loop", KM: -1}).
		Do().ExpectStatus(422).ExpectJSONPath("$.details[0].field", "km")
	api.Get("/trails/c").Do().ExpectStatus(422).ExpectJSONPath("$.details[0].field", "id")
	api.Get("/trails").Do().ExpectOK().ExpectJSONLen("$", 0)
}

func TestTrailSpec(t *testing.T) {
	api := e2e.Start(t, newApp())
	api.Get("/docs").Do().ExpectOK().ExpectBodyContains("/openapi.json")
	const save = "$.paths./trails/{id}.put"
	const schema = "$.components.schemas.SaveTrail"
	api.Get("/openapi.json").Do().ExpectOK().
		ExpectJSONPath("$.openapi", "3.1.0").
		ExpectJSONPath("$.info.title", "Trail log").
		ExpectJSONPath(save+".parameters[0].name", "id").
		ExpectJSONPath(save+".parameters[0].in", "path").
		ExpectJSONPath(save+".requestBody.content.application/json.schema.$ref", "#/components/schemas/SaveTrail").
		ExpectJSONPath(save+".responses.422.description", "Invalid trail").
		ExpectJSONPath("$.paths./trails/{id}.get.responses.404.description", "Trail not found").
		ExpectJSONLen(schema+".properties", 2).
		ExpectJSONPath(schema+".properties.name.minLength", 3).
		ExpectJSONPath(schema+".properties.km.minimum", 1)
}
