package main

import (
	"testing"

	foresttest "github.com/nuulabhq/goforest/testing"
)

func TestShelves(t *testing.T) {
	foresttest.TestResource(t, newRouter(),
		foresttest.ResourceCase{Method: "POST", Path: "/books", Body: `{"title":" A ","owner":1}`, Status: 400},
		foresttest.ResourceCase{Method: "POST", Path: "/books", Body: `{"title":" A ","title":"B"}`, Status: 400},
		foresttest.ResourceCase{Method: "POST", Path: "/books", Body: `{"title":" "}`, Status: 400},
		foresttest.ResourceCase{Method: "POST", Path: "/books", Body: `{"title":" A "}`, Status: 201, Contains: `"title":"A"`},
		foresttest.ResourceCase{Method: "GET", Path: "/books/1", Status: 200, Contains: `"id":1`},
		foresttest.ResourceCase{Method: "GET", Path: "/books/2", Status: 404},
		foresttest.ResourceCase{Method: "GET", Path: "/books?per_page=1", Status: 200, Contains: `"total":1`},
	)
}
