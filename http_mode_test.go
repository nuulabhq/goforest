package forest_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/fastengine"
)

func testFastEngine() *fastengine.Engine {
	return &fastengine.Engine{GCPercent: -1, DisableAutoMemoryLimit: true}
}

func startModes(t *testing.T, app *forest.App, configs ...forest.ListenerConfig) []forest.ListenerInfo {
	t.Helper()
	for i := range configs {
		configs[i].Addr = "127.0.0.1:0"
	}
	h, err := app.Start(t.Context(), configs...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := h.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		if err := h.Wait(); err != nil {
			t.Error(err)
		}
	})
	return h.Listeners()
}

func modeRequest(t *testing.T, l forest.ListenerInfo, method, path string, want int) string {
	t.Helper()
	client := &http.Client{Timeout: 3 * time.Second}
	req, err := http.NewRequest(method, "http://"+l.Addr.String()+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want {
		t.Fatalf("%s %s %s: status %d, want %d, body %q, error %v", l.Engine, method, path, res.StatusCode, want, b, err)
	}
	return string(b)
}

func TestHTTPModeAutomaticAndOverrides(t *testing.T) {
	fast := testFastEngine()
	app := forest.New(nil, forest.WithHTTPMode("", fast))
	app.Router().GET("/id/:id", func(c *forest.Ctx) error { return c.Text(200, c.Param("id")) }).Buffered()
	ls := startModes(t, app, forest.ListenerConfig{}, forest.ListenerConfig{Mode: forest.HTTPDefault}, forest.ListenerConfig{EnableH2C: true}, forest.ListenerConfig{Server: &forest.ServerConfig{MaxHeaderBytes: 8192}}, forest.ListenerConfig{Mode: forest.HTTPFast})
	for i, want := range []string{"*fastengine.Engine", "net/http", "net/http", "net/http", "*fastengine.Engine"} {
		if ls[i].Engine != want || ls[i].EngineReason == "" {
			t.Fatalf("listener %d: %+v", i, ls[i])
		}
		if got := modeRequest(t, ls[i], "GET", "/id/abc", 200); got != "abc" {
			t.Fatal(got)
		}
		modeRequest(t, ls[i], "GET", "/health", 200)
	}
	if !ls[2].H2C || !app.Routes()[0].Buffered {
		t.Fatal("missing protocol or route metadata")
	}
}

func TestHTTPModeMixedListeners(t *testing.T) {
	app := forest.New(nil, forest.WithHTTPMode(forest.HTTPAuto, testFastEngine()))
	var streams, orders atomic.Int32
	app.Router().GET("/events", func(c *forest.Ctx) error {
		streams.Add(1)
		s, err := c.SSE()
		if err != nil {
			return err
		}
		return s.SendEvent(forest.SSEEvent{Data: "ready"})
	})
	app.Router().POST("/orders/:id", func(c *forest.Ctx) error {
		orders.Add(1)
		return c.Text(201, c.Param("id"))
	}).Buffered()
	app.Router().GET("/guarded", func(c *forest.Ctx) error { return c.Text(200, "denied") }).Buffered().Guards(forest.GuardFunc(func(*forest.Ctx) (bool, error) { return false, nil }))
	app.Router().GET("/*path", func(c *forest.Ctx) error { return c.Text(200, "wildcard") }).Buffered()
	ls := startModes(t, app, forest.ListenerConfig{}, forest.ListenerConfig{BufferedOnly: true}, forest.ListenerConfig{Mode: forest.HTTPDefault, BufferedOnly: true})
	if ls[0].Engine != "net/http" || !strings.Contains(ls[0].EngineReason, "/events") || ls[1].Engine != "*fastengine.Engine" || !ls[1].BufferedOnly || ls[2].Engine != "net/http" {
		t.Fatal(ls)
	}
	if got := modeRequest(t, ls[0], "GET", "/events", 200); !strings.Contains(got, "data: ready") {
		t.Fatal(got)
	}
	for _, ln := range ls[1:] {
		modeRequest(t, ln, "GET", "/events", 404)
		// Escaped request targets take the fast engine's fallback parser.
		modeRequest(t, ln, "GET", "/%65vents", 404)
		modeRequest(t, ln, "GET", "/guarded", 403)
		modeRequest(t, ln, "GET", "/public", 200)
	}
	for _, ln := range ls {
		if got := modeRequest(t, ln, "POST", "/orders/42", 201); got != "42" {
			t.Fatal(got)
		}
	}
	if orders.Load() != 3 || streams.Load() != 1 {
		t.Fatalf("orders %d, streams %d", orders.Load(), streams.Load())
	}
}

func TestHTTPModeFallbacksAndAppPrecedence(t *testing.T) {
	fast := testFastEngine()
	for _, tt := range []struct {
		name     string
		opts     []forest.Option
		listener forest.ListenerConfig
		want     string
	}{
		{"fallback", []forest.Option{forest.WithHTTPMode(forest.HTTPAuto, fast)}, forest.ListenerConfig{}, "net/http"},
		{"no driver", []forest.Option{forest.WithHTTPMode(forest.HTTPAuto, nil)}, forest.ListenerConfig{}, "net/http"},
		{"legacy pin", []forest.Option{forest.WithHTTPMode(forest.HTTPAuto, fast), forest.WithHTTPEngine(fast)}, forest.ListenerConfig{}, "*fastengine.Engine"},
		{"explicit override", []forest.Option{forest.WithHTTPMode(forest.HTTPAuto, fast)}, forest.ListenerConfig{Engine: fast}, "*fastengine.Engine"},
		{"standard override", []forest.Option{forest.WithHTTPEngine(fast)}, forest.ListenerConfig{Mode: forest.HTTPDefault}, "net/http"},
		{"pinned fast", []forest.Option{forest.WithHTTPMode(forest.HTTPFast, fast)}, forest.ListenerConfig{}, "*fastengine.Engine"},
		{"auto override", []forest.Option{forest.WithHTTPEngine(fast)}, forest.ListenerConfig{Mode: forest.HTTPAuto}, "net/http"},
		{"restricted", []forest.Option{forest.WithHTTPMode(forest.HTTPAuto, fast)}, forest.ListenerConfig{BufferedOnly: true}, "*fastengine.Engine"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			app := forest.New(nil, tt.opts...)
			app.Router().Fallback(func(c *forest.Ctx) error { return c.Text(200, "fallback") })
			ln := startModes(t, app, tt.listener)[0]
			if ln.Engine != tt.want {
				t.Fatal(ln)
			}
			want := 200
			if tt.listener.BufferedOnly {
				want = 404
			}
			modeRequest(t, ln, "GET", "/missing", want)
		})
	}
}

func TestHTTPModeErrorsAndTLS(t *testing.T) {
	for _, tt := range []struct {
		cfg  forest.ListenerConfig
		want error
	}{
		{forest.ListenerConfig{Mode: "fat"}, nil},
		{forest.ListenerConfig{Mode: forest.HTTPFast}, nil},
		{forest.ListenerConfig{Mode: forest.HTTPDefault, Engine: testFastEngine()}, nil},
		{forest.ListenerConfig{Mode: forest.HTTPFast, Engine: testFastEngine(), EnableH2C: true}, forest.ErrH2CUnsupported},
		{forest.ListenerConfig{Mode: forest.HTTPFast, Engine: testFastEngine(), Server: &forest.ServerConfig{WriteTimeout: time.Second}}, forest.ErrUnsupportedServerOption},
	} {
		app := forest.New(nil)
		tt.cfg.Addr = "127.0.0.1:0"
		if h, err := app.Start(t.Context(), tt.cfg); err == nil {
			h.Shutdown(t.Context())
			t.Fatalf("accepted %+v", tt.cfg)
		} else if tt.want != nil && !errors.Is(err, tt.want) {
			t.Fatal(err)
		}
		app.Close(nil)
	}
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	app := forest.New(nil, forest.WithHTTPMode(forest.HTTPAuto, testFastEngine()))
	ln := startModes(t, app, forest.ListenerConfig{TLSConfig: &tls.Config{Certificates: fixture.TLS.Certificates}})[0]
	if !ln.TLS || ln.Engine != "net/http" {
		t.Fatal(ln)
	}
	client := fixture.Client()
	client.Timeout = 3 * time.Second
	resp, err := client.Get("https://" + ln.Addr.String() + "/health")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
}

type modeController struct{}

func (*modeController) Routes(r *forest.Router) {
	r.GET("/reports/:id", func(c *forest.Ctx) error {
		return c.Text(200, c.Param("id"))
	}).Versions("1", "2").Buffered()
	r.GET("/live", func(c *forest.Ctx) error {
		return c.Text(200, "full app")
	}).Version("1")
}

func TestHTTPModeIncludesModuleRoutesAndVersions(t *testing.T) {
	app := forest.New([]*forest.Module{forest.NewModule("reports").Controllers(&modeController{})},
		forest.WithHTTPMode(forest.HTTPAuto, testFastEngine()),
		forest.WithVersioning(forest.VersioningConfig{Type: forest.VersionURI, Prefix: "v"}))
	app.Use(func(next forest.HandlerFunc) forest.HandlerFunc {
		return func(c *forest.Ctx) error {
			c.SetHeader("X-Middleware", "applied")
			return next(c)
		}
	})
	ls := startModes(t, app, forest.ListenerConfig{}, forest.ListenerConfig{BufferedOnly: true})
	if ls[0].Engine != "net/http" || !strings.Contains(ls[0].EngineReason, "/v1/live") || ls[1].Engine != "*fastengine.Engine" {
		t.Fatal(ls)
	}
	modeRequest(t, ls[0], "GET", "/v1/live", 200)
	modeRequest(t, ls[1], "GET", "/v1/live", 404)
	for _, l := range ls {
		for _, p := range []string{"/v1/reports/42", "/v2/reports/42"} {
			if got := modeRequest(t, l, "GET", p, 200); got != "42" {
				t.Fatal(got)
			}
		}
	}
	// Hiding a method on a restricted listener must not advertise it in Allow.
	for i, status := range []int{405, 404} {
		client := &http.Client{Timeout: 3 * time.Second}
		res, err := client.Post("http://"+ls[i].Addr.String()+"/v1/live", "text/plain", nil)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != status || res.Header.Get("X-Middleware") != "applied" || (res.Header.Get("Allow") != "") != (i == 0) {
			t.Fatalf("status %d, headers %v", res.StatusCode, res.Header)
		}
	}
}

func TestHTTPModeMissingEngineAndStandardHooks(t *testing.T) {
	var missing *fastengine.Engine
	automatic := forest.New(nil, forest.WithHTTPMode(forest.HTTPAuto, missing))
	if got := startModes(t, automatic, forest.ListenerConfig{})[0].Engine; got != "net/http" {
		t.Fatal(got)
	}
	for _, opt := range []forest.Option{forest.WithHTTPMode(forest.HTTPFast, missing), forest.WithHTTPEngine(missing)} {
		app := forest.New(nil, opt)
		if h, err := app.Start(t.Context(), forest.ListenerConfig{Addr: "127.0.0.1:0"}); err == nil {
			h.Shutdown(t.Context())
			t.Fatal("a typed nil engine should fail before binding")
		}
		app.Close(nil)
	}
	type key struct{}
	app := forest.New(nil, forest.WithHTTPMode(forest.HTTPAuto, fullConfigEngine{}),
		forest.WithServerConfig(forest.ServerConfig{BaseContext: func(net.Listener) context.Context {
			return context.WithValue(context.Background(), key{}, "preserved")
		}}))
	app.Router().GET("/value", func(c *forest.Ctx) error {
		v, _ := c.Context().Value(key{}).(string)
		return c.Text(200, v)
	}).Buffered()
	ln := startModes(t, app, forest.ListenerConfig{})[0]
	if ln.Engine != "net/http" || modeRequest(t, ln, "GET", "/value", 200) != "preserved" {
		t.Fatal(ln)
	}
}
