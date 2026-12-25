package main

import (
	"log"

	"github.com/nuulabhq/goforest"
)

type Directory struct{ Names []string }

func newDirectory() *Directory {
	return &Directory{Names: []string{"Fern", "Pine"}}
}

type Trails struct{ directory *Directory }

func newTrails(directory *Directory) *Trails {
	return &Trails{directory: directory}
}

type TrailList struct {
	Names []string `json:"names"`
}

func (c *Trails) Routes(r *forest.Router) {
	r.GET("/trails", forest.HandleNoBody(func(_ *forest.Ctx) (TrailList, error) {
		return TrailList{Names: c.directory.Names}, nil
	}))
}

func trailsModule() *forest.Module {
	return forest.NewModule("trails").
		Providers(forest.Provider(newDirectory)).
		Controllers(newTrails)
}

func newApp() *forest.App {
	return forest.New([]*forest.Module{trailsModule()},
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{Title: "Trail directory"}))
}

func main() {
	if err := newApp().Listen("127.0.0.1:8080"); err != nil {
		log.Fatal(err)
	}
}
