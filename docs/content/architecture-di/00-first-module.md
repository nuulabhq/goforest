# When to add your first module

Start with one product route. When orders also need prices, give the catalog ownership of that decision and let orders ask it for a price. Both features still run in one Go application.

## Start with one handler

Suppose you sell a camp mug for $12. Your only client needs the price in cents. A single route can do the job.

```go
package shop

import "github.com/nuulabhq/goforest"

func Single() *forest.App {
	app := forest.New(nil)
	app.Router().GET("/products/:sku", func(c *forest.Ctx) error {
		if c.Param("sku") != "mug" {
			return forest.NotFound("unknown product")
		}
		return c.OK(map[string]any{"sku": "mug", "cents": 1200})
	})
	return app
}
```

The `nil` in `forest.New(nil)` means the app starts with **no Forest modules**. You can keep adding routes directly. You still have a Go module, the project described by `go.mod`.

Run this version of [TrailShop](/examples/trailshop) from the root of the Forest checkout. Its example project points to the local framework, so you can try both versions of the service without changing any files.

```bash
cd examples
go run ./trailshop
```

In a second terminal, request the mug and a product you don't sell.

```bash
curl -sS http://127.0.0.1:8080/products/mug
# {"cents":1200,"sku":"mug"}

curl -i http://127.0.0.1:8080/products/tent
# HTTP 404
```

## Decide where a feature belongs

Now a customer wants a quote for three mugs. Copying `1200` into a second handler would let the catalog show a sale while the quote still uses the old price. The first step can be as small as extracting a shared Go function.

A **Forest module** groups the code that sets up one feature. It tells Forest which services the feature provides, which other services it needs and which controllers register its HTTP routes. Choose a module when that setup deserves a single owner.

| If you need to… | Start with… |
| --- | --- |
| Return one value or add another simple route | `app.Router()` and an ordinary handler |
| Reuse a calculation or a query | A Go function, type or package |
| Wire several routes to the same dependencies, apply guards or close a resource on shutdown | A Forest module that owns those responsibilities |
| Share a service with another feature | An exported provider and a direct module import |
| Deploy and operate one feature independently | A separate process, with explicit communication and failure handling |

Adding a module creates no network traffic. The application calls ordinary Go methods. One `go build ./trailshop` produces one binary containing both features.

## Give each feature a job

In [the example source](/examples/trailshop), compare `single()` with `modular()`. The second version has three places to look.

```text
trailshop/
├── main.go               chooses which modules to start
├── catalog/catalog.go    owns the prices and product route
├── orders/orders.go      validates quantities and calculates quotes
└── main_test.go          checks both versions through HTTP
```

A Go package controls which identifiers other packages can refer to. A Forest module describes how to build and connect objects at runtime. Putting each feature in its own package is a convention. You can start with two modules in a single Go file.

```mermaid
flowchart TD
    P["GET /products/mug"] --> C["Catalog controller"]
    Q["GET /orders/quote/mug?quantity=3"] --> O["Orders controller"]
    C --> A["catalog.Prices"]
    O -->|"Imports catalog"| A
    A --> S["Private price list · 1200 cents"]
```

### Let the catalog provide a price

Open [catalog/catalog.go](/examples/trailshop?file=catalog%2Fcatalog.go). The `Prices` interface exposes one operation. Its private implementation is a read-only map.

```go
type Prices interface {
	UnitPrice(sku string) (int, bool)
}

func Module() *forest.Module {
	return forest.NewModule("catalog").Prefix("/products").
		Providers(forest.Value[Prices](priceList{"mug": 1200})).
		Exports(forest.TypeOf[Prices]()).
		Controllers(newController)
}
```

- A **provider** tells Forest how to get a value by type. Here the value already exists, so `forest.Value[Prices]` registers it under the interface type.
- An **export** names the provider another module can ask for. The catalog keeps `priceList` private.
- A **controller** registers routes. Its constructor takes `Prices`, and the module prefix combines with `/:sku` to keep the original URL.

### Let orders request the same price

Open [orders/orders.go](/examples/trailshop?file=orders%2Forders.go). The Go import makes the name `catalog.Prices` available. The Forest import declares which module supplies that dependency.

```go
func Module(products *forest.Module) *forest.Module {
	return forest.NewModule("orders").Prefix("/orders").
		Imports(products).
		Controllers(newController)
}
```

The orders constructor accepts `prices catalog.Prices`. Forest finds that type and passes the registered value to the constructor. This is **dependency injection**. The quote handler calls `prices.UnitPrice(req.SKU)`, then multiplies by a validated quantity. It has no reason to know whether prices come from a map or a database.

### Connect them once

In [main.go](/examples/trailshop?file=main.go), the orders module imports the catalog, so only orders needs to appear in the list of roots. Forest follows the import, initializes the catalog first and registers both controllers.

```go
products := catalog.Module()
checkout := orders.Module(products)
return forest.New([]*forest.Module{checkout}, forest.WithStrictModules(true))
```

The example uses **Forest v0.6.0** to check dependencies. With **v0.5.0**, omit `forest.WithStrictModules(true)` and use the default shared container. In shared mode the graph still sets initialization order, but Forest does not enforce export visibility. For multiple consumers, build the catalog once and pass the same module pointer to each one.

## Run the second version

Stop the first process with Ctrl+C. In the same `examples` directory, run the modular version.

```bash
go run ./trailshop -modules
```

Send both requests. The existing client still sees the same product. The new endpoint returns the quote in cents.

```bash
curl -sS http://127.0.0.1:8080/products/mug
# {"cents":1200,"sku":"mug"}

curl -sS 'http://127.0.0.1:8080/orders/quote/mug?quantity=3'
# {"total_cents":3600}

curl -i 'http://127.0.0.1:8080/orders/quote/mug?quantity=0'
# HTTP 422
```

A quantity must be an integer from 1 to 100. An empty value such as `?quantity=` fails integer parsing with 400. Omitting the required parameter altogether or supplying zero fails validation with 422. Quoting an unknown product returns 404.

## Prove that the modules share a decision

Stop the service. Run the [four tests](/examples/trailshop?file=main_test.go) from `examples`. They send requests in memory.

```bash
go test -race -v ./trailshop
```

| Test | What it proves |
| --- | --- |
| `TestProductContract` | Both versions return the same JSON and status for existing and missing products. |
| `TestQuote` | A valid quantity produces a total. Unknown products and invalid quantities fail. |
| `TestReplacePrices` | A single test override changes the mug price to 900 cents and the three-mug quote to 2700 cents. |
| `TestMissingImport` | Starting both as siblings without the direct import fails with `ErrStrictModuleScope` in strict mode. |

If you hit that startup error, check the constructor's exact Go type, the catalog's export and the orders import. Keep [authorization](/docs/security-auth) on the HTTP request. Provider visibility controls application wiring and cannot decide which customers may view an order.

Continue with [module ownership and visibility](/docs/architecture-di/modules) to share a directory across two consumers, or [generate a feature](/docs/cli-deployment/generate-a-feature) in your own project.
