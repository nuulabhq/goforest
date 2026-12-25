// Package orders quotes an order without changing stock or charging a card.
package orders

import (
	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/examples/trailshop/catalog"
)

type quoteRequest struct {
	SKU      string `path:"sku"`
	Quantity int    `query:"quantity" validate:"required,min=1,max=100"`
}

type quote struct {
	TotalCents int `json:"total_cents"`
}

func newController(prices catalog.Prices) forest.Controller {
	return forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/quote/:sku", forest.Handle(func(_ *forest.Ctx, req quoteRequest) (quote, error) {
			cents, ok := prices.UnitPrice(req.SKU)
			if !ok {
				return quote{}, forest.NotFound("unknown product")
			}
			return quote{TotalCents: cents * req.Quantity}, nil
		}))
	})
}

// Module imports the specific instance chosen by the application.
func Module(products *forest.Module) *forest.Module {
	return forest.NewModule("orders").Prefix("/orders").
		Imports(products).
		Controllers(newController)
}
