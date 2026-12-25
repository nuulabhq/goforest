package main

import (
	"testing"

	"github.com/nuulabhq/goforest/e2e"
)

func TestTrailLog(t *testing.T) {
	api := e2e.Start(t, newApp())
	const path = "/trails/cedar"

	api.Get("/trails").Do().ExpectOK().ExpectJSONLen("$", 0)
	api.Get(path).Do().ExpectStatus(404).ExpectJSONPath("$.code", "not_found")

	api.Put(path).JSON(map[string]any{"name": "Cedar Loop", "km": 4}).
		Do().ExpectOK().ExpectJSONPath("$.id", "cedar")
	api.Put(path).JSON(map[string]any{"name": "C", "km": 4}).
		Do().ExpectStatus(422).ExpectJSONPath("$.details[0].field", "name")

	api.Get(path).Do().ExpectOK().ExpectJSONPath("$.name", "Cedar Loop")
	api.Get("/trails").Do().ExpectOK().ExpectJSONLen("$", 1).ExpectJSONPath("$[0].km", 4)
}
