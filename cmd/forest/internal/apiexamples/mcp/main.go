package main

import (
	"context"
	"errors"
	"log"

	"github.com/nuulabhq/goforest/mcp"
)

type DistanceRequest struct {
	Slug string `json:"slug" jsonschema:"Published trail name, e.g. fern"`
}

type Distance struct {
	Kilometers int `json:"kilometers"`
}

func newServer() *mcp.Server {
	srv := mcp.NewServer("directory", "1.0.0", nil)
	trails := map[string]int{"fern": 4, "pine": 7}
	mcp.AddTool(srv, "trail_distance", "Look up a published trail distance",
		func(_ context.Context, in DistanceRequest) (Distance, error) {
			km, ok := trails[in.Slug]
			if !ok {
				return Distance{}, errors.New("unknown trail")
			}
			return Distance{Kilometers: km}, nil
		}, mcp.ReadOnly(), mcp.OpenWorld(false))
	return srv
}

func main() {
	// Standard output belongs to the MCP protocol. log writes to stderr.
	if err := newServer().ServeStdio(context.Background()); err != nil {
		log.Fatal(err)
	}
}
