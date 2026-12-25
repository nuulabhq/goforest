# Test controllers and HTTP sessions

Check a controller with a replacement provider, then run the same HTTP contract through independent browser-like sessions on a local or deployed service.

## Decide which behavior to exercise

Imagine a trail guide that highlights a featured route. Visitors can save the featured trail as a preference for their next page view. A single endpoint test can verify what the controller sends back, including a `Set-Cookie` response header. A second request over a real connection tells you whether the client actually received and returned that cookie.

Forest includes two test packages. The `testing` directory declares its Go package name as `foresttest`. Its request builder invokes the application through Go's in-memory HTTP recorder. [e2e.Start](/reference/e2e#Start) binds an available loopback port and supplies a client with a cookie jar. Each test can have its own application and data.

## Check an application through its public routes

Suppose your guide has a `POST /guide/pick` endpoint that saves a preference and a `GET /guide/pick` endpoint that reads it. Put the checks in a helper that works with any [Suite](/reference/e2e#Suite). Run it on a freshly bootstrapped local app during development, then on an isolated deployed test instance when the gateway or cookies change.

```go
package example

import (
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
)

func CheckPreference(t testing.TB, api *e2e.Suite) {
	t.Helper()
	const path = "/guide/pick"
	first, second := api.Clone(), api.Clone()
	first.Get(path).Do().ExpectStatus(404)
	var id string
	first.Post(path).Do().ExpectOK().
		ExpectHeaderContains("Set-Cookie", "pick=").
		CaptureJSONPath("$.id", &id)
	if id == "" {
		t.Fatal("pick returned no identifier")
	}
	first.Get(path).Do().ExpectOK().ExpectJSONPath("$.id", id)
	second.Get(path).Do().ExpectStatus(404)
}

func CheckLocal(t testing.TB, app *forest.App) {
	t.Helper()
	api := e2e.Start(t, app, e2e.WithTimeout(3*time.Second))
	CheckPreference(t, api)
}
```

If the helper lives alongside your tests, call `CheckLocal(t, newApp())` from a Go test. To check the same public contract over a test deployment, supply its base URL explicitly. The example below skips the remote case when the URL is absent.

```go
func TestDeployedPreference(t *testing.T) {
	base := os.Getenv("TEST_GUIDE_URL")
	if base == "" {
		t.Skip("set TEST_GUIDE_URL to an isolated test deployment")
	}
	CheckPreference(t, e2e.Remote(t, base, e2e.WithTimeout(5*time.Second)))
}
```

This check writes a preference. Use a disposable account and an isolated destination. An expected `404` for the second visitor catches shared state even if every success response looks correct. If your deployment enforces secure cookies, run this check against its HTTPS endpoint. The local suite uses plain HTTP.

For fast iteration on one controller, override its repository in `foresttest.New` before creating any clients. The recorder will show the outgoing cookie header without needing a listener. The full example at the end exercises both layers.

## Diagnose an ignored override

The controller constructor asks for `Directory`. The concrete value supplied to it is a `FixedTrail`. Using `foresttest.OverrideValue(app, FixedTrail("pine"))` lets Go infer the concrete type, which registers a different key in the container. The call in the test uses the explicit interface type so it replaces the exact dependency the controller requests.

Apply overrides before `Start` or the first request. Once the controller exists it already holds the directory supplied during construction. If the fake still appears unused, check whether the controller creates a client internally and bypasses injection. [Provider registration](/docs/architecture-di/providers) shows how to move construction into a provider.

## Keep clients independent

[Suite.Clone](/reference/e2e#Suite.Clone) uses the same server, copies default headers and creates a fresh cookie jar. That makes it useful for testing a second visitor after the first has stored a preference. It also means a cloned suite can carry a default Authorization header. Build an anonymous base suite first and derive authenticated clients from that base.

`CaptureJSONPath` decodes the selected value into the supplied pointer. Checking the expected ID first keeps the test from accepting a consistently wrong value in both responses. Avoid capturing the entire payload when only one field connects the two steps.

Try replacing `first.Clone()` with `first`. The final expectation should fail because both variables now refer to one client and one cookie jar.

## Move to an existing server

Use `e2e.StartHandler(t, handler)` to exercise an existing `http.Handler`, including a mux that mounts Forest under another path. Bootstrap any Forest application you own and register its cleanup yourself in that case. For a running test deployment, use `e2e.Remote(t, baseURL)`. The remote suite leaves the server running after the test.

If a remote check fails, inspect the final URL, redirects and cookie path before changing the controller. For work that completes after the initial HTTP response, use [scenarios and polling](/docs/testing-e2e/scenarios) to verify the eventual result.

## Exercise both boundaries

Save as `featured_test.go` and run `go test -v -count=1 featured_test.go`. All data comes from a local fixture. The first test replaces the directory that supplies the featured ID. The second uses the original directory and two independent sessions.

```go
package example_test

import (
	"net/http"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
	foresttest "github.com/nuulabhq/goforest/testing"
)

type Directory interface {
	Featured() string
}

type FixedTrail string

func (id FixedTrail) Featured() string { return string(id) }

type Guide struct{ trails Directory }

func (Guide) Prefix() string { return "/guide" }

func (g Guide) Routes(r *forest.Router) {
	r.POST("/pick", func(c *forest.Ctx) error {
		id := g.trails.Featured()
		c.SetCookie(&http.Cookie{Name: "pick", Value: id, Path: "/guide"})
		return c.OK(map[string]string{"id": id})
	})
	r.GET("/pick", func(c *forest.Ctx) error {
		cookie, err := c.Cookie("pick")
		if err != nil {
			return forest.NotFound("no saved pick")
		}
		return c.OK(map[string]string{"id": cookie.Value})
	})
}

func feature() *forest.Module {
	return forest.NewModule("guide").
		Providers(forest.Value[Directory](FixedTrail("cedar"))).
		Controllers(func(d Directory) *Guide { return &Guide{trails: d} })
}

func TestInjectedPick(t *testing.T) {
	app := foresttest.New(t, []*forest.Module{feature()})
	foresttest.OverrideValue[Directory](app, FixedTrail("pine"))
	app.Start()

	var got struct {
		ID string `json:"id"`
	}
	app.Post("/guide/pick").Do().ExpectStatus(200).
		ExpectHeaderContains("Set-Cookie", "pick=pine").
		DecodeJSON(&got)
	if got.ID != "pine" {
		t.Fatalf("expected the override, got %q", got.ID)
	}
}

func TestVisitorSessions(t *testing.T) {
	app := forest.New([]*forest.Module{feature()})
	first := e2e.Start(t, app)
	const path = "/guide/pick"

	first.Get(path).Do().ExpectStatus(404)
	var saved string
	first.Post(path).Do().ExpectOK().
		ExpectJSONPath("$.id", "cedar").CaptureJSONPath("$.id", &saved)
	first.Get(path).Do().ExpectOK().ExpectJSONPath("$.id", saved)

	second := first.Clone()
	second.Get(path).Do().ExpectStatus(404)
}
```

Both tests should pass. Change the cookie's `Path` to `"/account"`. The recorder still sees the correct ID in the header, but the first visitor's next GET should fail with 404. The client respects the path restriction. Restore `"/guide"` before continuing.
