// TrailShop runs the same product lookup before and after extracting modules.
package main

import (
	"flag"
	"log"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/examples/trailshop/catalog"
	"github.com/nuulabhq/goforest/examples/trailshop/orders"
)

func single() *forest.App {
	app := forest.New(nil)
	app.Router().GET("/products/:sku", func(c *forest.Ctx) error {
		if c.Param("sku") != "mug" {
			return forest.NotFound("unknown product")
		}
		return c.OK(map[string]any{"sku": "mug", "cents": 1200})
	})
	return app
}

func modular() *forest.App {
	products := catalog.Module()
	checkout := orders.Module(products)
	return forest.New([]*forest.Module{checkout}, forest.WithStrictModules(true))
}

func main() {
	modules := flag.Bool("modules", false, "add order quotes and share prices with the catalog")
	flag.Parse()
	build := single
	if *modules {
		build = modular
	}
	if err := build().Listen("127.0.0.1:8080"); err != nil {
		log.Fatal(err)
	}
}
