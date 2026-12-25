# Move one route from Chi, Gin, Echo or Fiber

Keep your current server, middleware and clients. Replace one route with a Forest handler, check its behavior and move the next route only when the first one passes.

## Build the new handler

Take a public endpoint such as `GET /trails/cedar`. Before changing it, save the expected status, body and headers for an existing trail and a missing one. For a protected endpoint, include an unauthenticated request and an authorized request for a different tenant.

In the application, add Forest with `go get github.com/nuulabhq/goforest@v0.6.0`. Save the code below in `trails.go`. Adjust the package name to match your project. This example uses an in-memory result so you can try the route before connecting your existing service.

```go
package trails

import "github.com/nuulabhq/goforest"

func New() *forest.App {
	app := forest.New(nil, forest.WithHealthCheck(false))
	app.Router().GET("/trails/:id", func(c *forest.Ctx) error {
		id := c.Param("id")
		if id != "cedar" {
			return forest.NotFound("trail not found")
		}
		return c.OK(map[string]string{"id": id, "name": "Cedar Loop"})
	})
	return app
}
```

Create `next := trails.New()` **once** while building your server. If you're already in package `trails`, use `next := New()`. An app implements `http.Handler`. Your existing server still owns the listener. Disabling Forest's automatic health routes leaves your existing probes alone.

Replace the old registration with the line for your router. Register it in the same middleware group and keep the full request path visible to Forest. For example, if the outer group adds `/api` to `/trails/:id`, Forest must match `/api/trails/:id`. Add `forest.WithGlobalPrefix("/api")` in `New` or change the Forest pattern. Using both would double the prefix.

## Chi

Chi's [Get](https://pkg.go.dev/github.com/go-chi/chi/v5@v5.5.0#Mux.Get) takes an HTTP handler function. Use the method value directly. Keep the braces on Chi's route and use `c.Param("id")` inside Forest.

```go
router.Get("/trails/{id}", next.ServeHTTP)
```

For a handler that already takes `http.ResponseWriter` and `*http.Request`, you can move it directly into Forest with `app.Router().GET("/trails/:id", http.HandlerFunc(showTrail))`. On v0.6.0, read the matched value with `r.PathValue("id")`. On v0.5.0, use a Forest callback and pass `c.Param("id")` into the service. Calls to `chi.URLParam` depend on Chi's request context.

## Gin

[Gin's WrapH](https://pkg.go.dev/github.com/gin-gonic/gin@v1.12.0#WrapH) converts the Forest app to a Gin handler. Keep Gin's existing `router.Use` setup.

```go
router.GET("/trails/:id", gin.WrapH(next))
```

Move business logic that accepts `*gin.Context` into a function taking ordinary Go values. A value set with Gin's `c.Set` is local to Gin. Explicitly transfer authenticated identity through the Go request context or verify it inside Forest before reading protected data.

## Echo

Use [Echo's WrapHandler](https://pkg.go.dev/github.com/labstack/echo/v5@v5.5.0#WrapHandler) with `github.com/labstack/echo/v5` and leave the other Echo handlers unchanged.

```go
router.GET("/trails/:id", echo.WrapHandler(next))
```

Forest writes its own error response for this handler. Compare failed requests with your Echo error envelope. If clients expect a different shape, use a [Forest exception filter](/docs/architecture-di/request-pipeline) before switching traffic.

## Fiber

With Fiber v3, import `github.com/gofiber/fiber/v3/middleware/adaptor`. The [HTTPHandler adapter](https://docs.gofiber.io/middleware/adaptor/) translates between Fiber's request handling and `net/http`.

```go
router.Get("/trails/:id", adaptor.HTTPHandler(next))
```

Keep the conversion at the route boundary. Extract the service call from any existing `fiber.Ctx` handler and pass it the parameters it uses. Test streaming, deadlines and client disconnects separately if the endpoint relies on them. The example below checks ordinary JSON responses.

## Check the result on the running server

Start your existing server and substitute its port. The outer router must pass the incoming path to Forest.

```bash
curl -i http://127.0.0.1:8080/trails/cedar
# HTTP 200
# {"id":"cedar","name":"Cedar Loop"}

curl -i http://127.0.0.1:8080/trails/pine
# HTTP 404
# {"code":"not_found","message":"trail not found","status":404}
```

If Cedar returns 404, check the path after any prefix rewriting. If you see a duplicate-route error, remove the previous registration before adding the adapter. Test your original health endpoint and a neighboring route to catch accidental changes to the rest of the server.

## Keep the contract through the switch

Save this test next to `trails.go` as `trails_test.go` and run `go test -race ./...`. It tests the Forest route in isolation. Reuse the assertions against the outer router in the host's test suite, especially for headers, cookies and access control.

```go
package trails

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTrails(t *testing.T) {
	app := New()
	defer app.Close(context.Background())
	checkTrails(t, app)
}

func checkTrails(t *testing.T, handler http.Handler) {
	t.Helper()
	for _, tc := range []struct {
		id string
		status int
	}{
		{"cedar", 200},
		{"pine", 404},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("GET", "/trails/"+tc.id, nil))
		if rec.Code != tc.status {
			t.Fatalf("%s returned %d, want %d", tc.id, rec.Code, tc.status)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if tc.status == 200 && (body["id"] != tc.id || body["name"] != "Cedar Loop") {
			t.Fatalf("unexpected trail: %v", body)
		}
		if tc.status == 404 && body["code"] != "not_found" {
			t.Fatalf("unexpected error: %v", body)
		}
	}
}
```

To exercise all four adapters from a Forest checkout, run `node docs/tests/router-migration.mjs`. The script uses temporary Go modules, so those router dependencies stay out of your application.

If your new routes use startup and shutdown hooks, call `next.Bootstrap(ctx)` before serving and handle the error. Call `next.Close(ctx)` after the outer server drains. See [lifecycle hooks](/docs/architecture-di/lifecycle) and [moving a feature into a module](/docs/architecture-di/first-module).
