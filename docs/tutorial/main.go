package main

import (
	"log"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/nosql"
)

type Trail struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	KM   int    `json:"km"`
}

func newApp() *forest.App {
	app := forest.New(nil, forest.WithOpenAPI(forest.OpenAPIConfig{Title: "Trail log"}))
	trails := nosql.NewCollection[Trail](nosql.NewMemoryStore(), "trails")

	app.Router().GET("/trails", forest.HandleNoBody(func(c *forest.Ctx) ([]Trail, error) {
		return trails.Find(c.Context(), nosql.Query{SortBy: "id"})
	})).Summary("List trails")

	addTrailRoutes(app.Router(), trails)
	return app
}

func main() {
	if err := newApp().Listen("127.0.0.1:8080"); err != nil {
		log.Fatal(err)
	}
}
