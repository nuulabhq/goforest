package main

import (
	"errors"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/nosql"
)

type SaveTrail struct {
	ID   string `path:"id" json:"-" validate:"required,min=2"`
	Name string `json:"name" validate:"required,min=3"`
	KM   int    `json:"km" validate:"required,min=1"`
}

type LookupTrail struct {
	ID string `path:"id" validate:"required,min=2"`
}

func addTrailRoutes(r *forest.Router, trails *nosql.Collection[Trail]) {
	r.PUT("/trails/:id", forest.Handle(func(c *forest.Ctx, req SaveTrail) (Trail, error) {
		trail := Trail{ID: req.ID, Name: req.Name, KM: req.KM}
		return trail, trails.Put(c.Context(), req.ID, trail)
	})).Summary("Save a trail").
		Response(400, "Invalid JSON").
		Response(422, "Invalid trail")

	r.GET("/trails/:id", forest.Handle(func(c *forest.Ctx, req LookupTrail) (Trail, error) {
		trail, err := trails.Get(c.Context(), req.ID)
		if errors.Is(err, nosql.ErrNotFound) {
			return Trail{}, forest.NotFound("trail %s not found", req.ID)
		}
		return trail, err
	})).Summary("Look up a trail").
		Response(404, "Trail not found").
		Response(422, "Invalid trail ID")
}
