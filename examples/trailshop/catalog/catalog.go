// Package catalog owns the shop's prices and the public product endpoint.
package catalog

import "github.com/nuulabhq/goforest"

// Prices is the lookup that other features can request. Prices are in US cents.
type Prices interface {
	UnitPrice(sku string) (int, bool)
}

type priceList map[string]int

func (list priceList) UnitPrice(sku string) (int, bool) {
	cents, found := list[sku]
	return cents, found
}

func newController(prices Prices) forest.Controller {
	return forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/:sku", func(c *forest.Ctx) error {
			sku := c.Param("sku")
			cents, ok := prices.UnitPrice(sku)
			if !ok {
				return forest.NotFound("unknown product")
			}
			return c.OK(map[string]any{"sku": sku, "cents": cents})
		})
	})
}

// Module exposes the read-only interface while keeping the price list private.
func Module() *forest.Module {
	return forest.NewModule("catalog").Prefix("/products").
		Providers(forest.Value[Prices](priceList{"mug": 1200})).
		Exports(forest.TypeOf[Prices]()).
		Controllers(newController)
}
