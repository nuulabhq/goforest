package forest_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/fastengine"
)

type ipSnapshot struct {
	ClientIP  string `json:"client_ip"`
	PeerIP    string `json:"peer_ip"`
	Forwarded string `json:"forwarded"`
	Trusted   bool   `json:"trusted"`
	Scheme    string `json:"scheme"`
	Host      string `json:"host"`
}

func startProxyTestServer(t *testing.T, engineName string, opts ...forest.Option) (string, *forest.App) {
	t.Helper()
	allOpts := append([]forest.Option{forest.WithLogger(discardLogger()), forest.WithHealthCheck(false)}, opts...)
	if engineName == "fastengine" {
		allOpts = append(allOpts, forest.WithHTTPEngine(fastengine.New()))
	}
	app := forest.New(nil, allOpts...)
	handler := func(c *forest.Ctx) error {
		return c.OK(ipSnapshot{
			ClientIP:  c.ClientIP(),
			PeerIP:    c.PeerIP(),
			Forwarded: c.ForwardedClientIP(),
			Trusted:   c.IsTrustedProxy(),
			Scheme:    c.ClientScheme(),
			Host:      c.ClientHost(),
		})
	}
	app.Router().GET("/ip", handler)
	app.Router().POST("/ip", handler)

	h, err := app.Start(t.Context(), forest.ListenerConfig{Addr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = h.Shutdown(t.Context())
		_ = h.Wait()
	})
	return "http://" + h.Addrs()[0].String(), app
}

func fetchSnapshot(t *testing.T, client *http.Client, method, url string, headers map[string][]string, chunked bool) ipSnapshot {
	t.Helper()
	var body io.Reader
	if chunked {
		body = bytes.NewReader([]byte("x"))
	}
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	if chunked {
		// Negative ContentLength forces Transfer-Encoding: chunked, exercising
		// fastengine's fasthttpadaptor fallback path as well as buffered GETs.
		req.ContentLength = -1
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, raw)
	}
	var snap ipSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestTrustedProxyBothEngines(t *testing.T) {
	client := &http.Client{Timeout: 5 * time.Second}

	for _, engineName := range []string{"net/http", "fastengine"} {
		t.Run(engineName, func(t *testing.T) {
			modes := []struct {
				name    string
				method  string
				chunked bool
			}{
				{"direct_get", "GET", false},
				{"chunked_post", "POST", true},
			}

			t.Run("default untrusted ignores all forwarding headers", func(t *testing.T) {
				base, _ := startProxyTestServer(t, engineName)
				for _, m := range modes {
					snap := fetchSnapshot(t, client, m.method, base+"/ip", map[string][]string{
						"X-Forwarded-For":   {"198.51.100.1, 10.0.0.1"},
						"X-Real-IP":         {"198.51.100.2"},
						"Forwarded":         {`for=198.51.100.3;proto=https;host="evil.example"`},
						"X-Forwarded-Proto": {"https"},
						"X-Forwarded-Host":  {"evil.example"},
					}, m.chunked)
					if snap.ClientIP != "127.0.0.1" || snap.PeerIP != "127.0.0.1" || snap.Forwarded != "" || snap.Trusted || snap.Scheme != "http" || snap.Host == "evil.example" {
						t.Fatalf("%s untrusted peer leaked forwarded headers: %+v", m.name, snap)
					}
				}
			})

			t.Run("non-matching proxy CIDR ignores forwarding headers", func(t *testing.T) {
				base, _ := startProxyTestServer(t, engineName, forest.WithTrustedProxies("10.0.0.0/8"))
				for _, m := range modes {
					snap := fetchSnapshot(t, client, m.method, base+"/ip", map[string][]string{
						"X-Forwarded-For": {"203.0.113.10"},
						"X-Real-IP":       {"203.0.113.11"},
					}, m.chunked)
					if snap.ClientIP != "127.0.0.1" || snap.Forwarded != "" || snap.Trusted {
						t.Fatalf("%s non-matching proxy trusted peer: %+v", m.name, snap)
					}
				}
			})

			t.Run("trusted proxy walks right-to-left and blocks spoofing", func(t *testing.T) {
				base, _ := startProxyTestServer(t, engineName, forest.WithTrustedProxyConfig(forest.TrustedProxyConfig{Networks: []string{"127.0.0.0/8", "10.0.0.0/8"}, Headers: []string{"X-Forwarded-For", "X-Real-IP"}, TrustForwardedProto: true, TrustForwardedHost: true}))
				for _, m := range modes {
					// Attacker prepends 1.2.3.4; real client is 203.0.113.42; intermediate trusted LB is 10.0.0.5.
					snap := fetchSnapshot(t, client, m.method, base+"/ip", map[string][]string{
						"X-Forwarded-For":   {"1.2.3.4, 203.0.113.42, 10.0.0.5"},
						"X-Forwarded-Proto": {"https"},
						"X-Forwarded-Host":  {"api.example.com"},
					}, m.chunked)
					if snap.ClientIP != "203.0.113.42" || snap.Forwarded != "203.0.113.42" || snap.PeerIP != "127.0.0.1" || !snap.Trusted || snap.Scheme != "https" || snap.Host != "api.example.com" {
						t.Fatalf("%s wrong trusted-proxy resolution: %+v", m.name, snap)
					}

					// Multiple X-Forwarded-For header lines: attacker line first, proxy line second.
					snap2 := fetchSnapshot(t, client, m.method, base+"/ip", map[string][]string{
						"X-Forwarded-For": {"1.1.1.1", "203.0.113.99, 10.0.0.9"},
					}, m.chunked)
					if snap2.ClientIP != "203.0.113.99" || snap2.Forwarded != "203.0.113.99" {
						t.Fatalf("%s multi-header XFF wrong: %+v", m.name, snap2)
					}

					// Malformed rightmost value fails closed rather than trusting attacker value to its left.
					snapBad := fetchSnapshot(t, client, m.method, base+"/ip", map[string][]string{
						"X-Forwarded-For": {"1.1.1.1, not-an-ip"},
					}, m.chunked)
					if snapBad.ClientIP != "127.0.0.1" || snapBad.Forwarded != "" {
						t.Fatalf("%s malformed XFF should fail closed: %+v", m.name, snapBad)
					}

					// All-trusted chain resolves leftmost trusted internal caller.
					snapInternal := fetchSnapshot(t, client, m.method, base+"/ip", map[string][]string{
						"X-Forwarded-For": {"10.0.0.50, 10.0.0.1"},
					}, m.chunked)
					if snapInternal.ClientIP != "10.0.0.50" {
						t.Fatalf("%s internal chain got %+v", m.name, snapInternal)
					}

					// X-Real-IP fallback when X-Forwarded-For is absent.
					snapReal := fetchSnapshot(t, client, m.method, base+"/ip", map[string][]string{
						"X-Real-IP": {"198.51.100.77"},
					}, m.chunked)
					if snapReal.ClientIP != "198.51.100.77" || snapReal.Forwarded != "198.51.100.77" {
						t.Fatalf("%s X-Real-IP fallback got %+v", m.name, snapReal)
					}
				}
			})
		})
	}
}

func TestTrustedProxyMaxHopsAndRFC7239(t *testing.T) {
	t.Run("MaxTrustedHops bounds chain traversal", func(t *testing.T) {
		for _, tc := range []struct {
			maxHops int
			wantIP  string
		}{
			{1, "10.0.0.5"},     // Peer (hop 1) only -> accept rightmost entry without peeling further.
			{2, "203.0.113.42"}, // Peer (hop 1) + 10.0.0.5 (hop 2) -> stops at 203.0.113.42.
			{0, "203.0.113.42"}, // Unlimited consecutive trusted hops -> stops at first untrusted.
		} {
			app := forest.New(nil,
				forest.WithLogger(discardLogger()),
				forest.WithTrustedProxyConfig(forest.TrustedProxyConfig{
					Networks:       []string{"127.0.0.1", "10.0.0.0/8"},
					MaxTrustedHops: tc.maxHops,
				}),
			)
			app.Router().GET("/ip", func(c *forest.Ctx) error { return c.Text(200, c.ClientIP()) })
			req := httptest.NewRequest("GET", "/ip", nil)
			req.RemoteAddr = "127.0.0.1:4321"
			req.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.42, 10.0.0.5")
			w := httptest.NewRecorder()
			app.ServeHTTP(w, req)
			if got := w.Body.String(); got != tc.wantIP {
				t.Fatalf("maxHops=%d: got %q, want %q", tc.maxHops, got, tc.wantIP)
			}
		}
	})

	t.Run("RFC 7239 Forwarded with IPv6, proto, host and IPv4-mapped peer", func(t *testing.T) {
		prefixes, err := forest.ParseTrustedProxies("::ffff:10.0.0.0/104", "fd00::/8")
		if err != nil {
			t.Fatal(err)
		}
		app := forest.New(nil,
			forest.WithLogger(discardLogger()),
			forest.WithTrustedProxyConfig(forest.TrustedProxyConfig{
				Prefixes: prefixes, TrustForwardedHost: true, TrustForwardedProto: true,
				Headers: []string{"Forwarded"},
			}),
		)
		app.Router().GET("/info", func(c *forest.Ctx) error {
			return c.OK(ipSnapshot{
				ClientIP:  c.ClientIP(),
				PeerIP:    c.PeerIP(),
				Forwarded: c.ForwardedClientIP(),
				Trusted:   c.IsTrustedProxy(),
				Scheme:    c.ClientScheme(),
				Host:      c.ClientHost(),
			})
		})

		req := httptest.NewRequest("GET", "/info", nil)
		req.RemoteAddr = "[::ffff:10.0.0.1]:5555"
		req.Header.Set("Forwarded", `for=1.2.3.4, for="[2001:db8:cafe::17]:4711";proto=https;host="app.example.com:8443", for="[fd00::1]"`)
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		var snap ipSnapshot
		if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil {
			t.Fatal(err)
		}
		if snap.PeerIP != "10.0.0.1" || snap.ClientIP != "2001:db8:cafe::17" || snap.Forwarded != "2001:db8:cafe::17" ||
			!snap.Trusted || snap.Scheme != "https" || snap.Host != "app.example.com:8443" {
			t.Fatalf("unexpected RFC 7239 result: %+v", snap)
		}

		// Obfuscated identifier fails closed.
		req2 := httptest.NewRequest("GET", "/info", nil)
		req2.RemoteAddr = "10.0.0.1:5555"
		req2.Header.Set("Forwarded", `for=1.2.3.4, for=_hidden`)
		w2 := httptest.NewRecorder()
		app.ServeHTTP(w2, req2)
		var snap2 ipSnapshot
		_ = json.Unmarshal(w2.Body.Bytes(), &snap2)
		if snap2.ClientIP != "10.0.0.1" || snap2.Forwarded != "" {
			t.Fatalf("obfuscated Forwarded should fail closed: %+v", snap2)
		}
	})
}

func TestTrustedProxyUnixSocketBothEngines(t *testing.T) {
	for _, engineName := range []string{"net/http", "fastengine"} {
		for _, trustUnix := range []bool{false, true} {
			name := engineName + "/trust=" + map[bool]string{false: "false", true: "true"}[trustUnix]
			t.Run(name, func(t *testing.T) {
				dir := shortTempDir(t)
				sock := filepath.Join(dir, "proxy.sock")
				opts := []forest.Option{
					forest.WithLogger(discardLogger()),
					forest.WithTrustedProxyConfig(forest.TrustedProxyConfig{
						TrustUnixPeer: trustUnix, TrustForwardedProto: true,
					}),
				}
				if engineName == "fastengine" {
					opts = append(opts, forest.WithHTTPEngine(fastengine.New()))
				}
				app := forest.New(nil, opts...)
				app.Router().GET("/ip", func(c *forest.Ctx) error {
					return c.OK(ipSnapshot{
						ClientIP:  c.ClientIP(),
						PeerIP:    c.PeerIP(),
						Forwarded: c.ForwardedClientIP(),
						Trusted:   c.IsTrustedProxy(),
						Scheme:    c.ClientScheme(),
					})
				})
				h, err := app.Start(t.Context(), forest.ListenerConfig{Network: "unix", Addr: sock})
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					_ = h.Shutdown(t.Context())
					_ = h.Wait()
				}()

				snap := fetchSnapshot(t, unixHTTPClient(sock), "GET", "http://unix/ip", map[string][]string{
					"X-Forwarded-For":   {"203.0.113.88"},
					"X-Forwarded-Proto": {"https"},
				}, false)

				if snap.PeerIP != "" {
					t.Fatalf("unix peer should have empty PeerIP, got %q", snap.PeerIP)
				}
				if trustUnix {
					if !snap.Trusted || snap.ClientIP != "203.0.113.88" || snap.Forwarded != "203.0.113.88" || snap.Scheme != "https" {
						t.Fatalf("trusted unix peer got %+v", snap)
					}
				} else {
					if snap.Trusted || snap.ClientIP != "" || snap.Forwarded != "" || snap.Scheme != "http" {
						t.Fatalf("untrusted unix peer leaked forwarded headers: %+v", snap)
					}
				}
			})
		}
	}
}

func TestTrustedProxyRateLimitTrustBoundary(t *testing.T) {
	t.Run("untrusted client cannot bypass ThrottleGuard by spoofing X-Forwarded-For", func(t *testing.T) {
		app := forest.New(nil, forest.WithLogger(discardLogger()))
		app.Router().GET("/limited", func(c *forest.Ctx) error { return c.Text(200, "ok") }).
			Guards(forest.ThrottleGuard(forest.ThrottleTier{Name: "api", Limit: 2, Window: time.Minute}))

		for i, spoofed := range []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"} {
			req := httptest.NewRequest("GET", "/limited", nil)
			req.RemoteAddr = "203.0.113.5:1234"
			req.Header.Set("X-Forwarded-For", spoofed)
			w := httptest.NewRecorder()
			app.ServeHTTP(w, req)
			want := http.StatusOK
			if i == 2 {
				want = http.StatusTooManyRequests
			}
			if w.Code != want {
				t.Fatalf("req %d: got %d, want %d", i, w.Code, want)
			}
		}
	})

	t.Run("trusted proxy isolates rate-limit buckets per real client IP", func(t *testing.T) {
		app := forest.New(nil,
			forest.WithLogger(discardLogger()),
			forest.WithTrustedProxies("10.0.0.0/8"),
		)
		app.Router().GET("/limited", func(c *forest.Ctx) error { return c.Text(200, "ok") }).
			Guards(forest.ThrottleGuard(forest.ThrottleTier{Name: "api", Limit: 1, Window: time.Minute}))

		send := func(clientIP string) int {
			req := httptest.NewRequest("GET", "/limited", nil)
			req.RemoteAddr = "10.0.0.2:4444"
			req.Header.Set("X-Forwarded-For", clientIP)
			w := httptest.NewRecorder()
			app.ServeHTTP(w, req)
			return w.Code
		}
		if code := send("203.0.113.1"); code != http.StatusOK {
			t.Fatalf("client A first request: %d", code)
		}
		if code := send("203.0.113.1"); code != http.StatusTooManyRequests {
			t.Fatalf("client A second request should be throttled: %d", code)
		}
		if code := send("203.0.113.2"); code != http.StatusOK {
			t.Fatalf("client B should have its own bucket: %d", code)
		}
	})
}

func TestTrustedProxyValidationAndConcurrency(t *testing.T) {
	if _, err := forest.ParseTrustedProxies("not-an-ip"); err == nil {
		t.Fatal("expected error parsing invalid IP")
	}
	if _, err := forest.ParseTrustedProxies("10.0.0.0/99"); err == nil {
		t.Fatal("expected error parsing invalid CIDR")
	}

	for _, opt := range []forest.Option{
		forest.WithTrustedProxies("bad-cidr"),
		forest.WithTrustedProxyConfig(forest.TrustedProxyConfig{Headers: []string{"X-Unsupported"}}),
		forest.WithTrustedProxyConfig(forest.TrustedProxyConfig{MaxTrustedHops: -1}),
		forest.WithTrustedProxyConfig(forest.TrustedProxyConfig{Prefixes: []netip.Prefix{{}}}),
	} {
		app := forest.New(nil, opt)
		if err := app.Init(t.Context()); err == nil {
			t.Fatal("expected Init to fail on invalid trusted proxy configuration")
		}
		// Must also fail closed if Ctx is inspected directly.
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("X-Forwarded-For", "1.2.3.4")
		c := forest.NewCtx(httptest.NewRecorder(), req, app.Container())
		if got := c.ClientIP(); got != "127.0.0.1" {
			t.Fatalf("invalid config did not fail closed: got %q", got)
		}
	}

	// Race test: concurrent ClientIP/PeerIP/Container access on a shared Ctx.
	app := forest.New(nil, forest.WithLogger(discardLogger()), forest.WithTrustedProxies("127.0.0.1"))
	app.Router().GET("/race", func(c *forest.Ctx) error {
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				_ = c.Container()
				if ip := c.ClientIP(); ip != "203.0.113.55" {
					t.Errorf("got ClientIP %q", ip)
				}
				if peer := c.PeerIP(); peer != "127.0.0.1" {
					t.Errorf("got PeerIP %q", peer)
				}
				if !strings.HasPrefix(c.PeerAddr(), "127.0.0.1:") {
					t.Errorf("got PeerAddr %q", c.PeerAddr())
				}
			})
		}
		wg.Wait()
		return c.NoContent()
	})
	req := httptest.NewRequest("GET", "/race", nil)
	req.RemoteAddr = "127.0.0.1:9999"
	req.Header.Set("X-Forwarded-For", "203.0.113.55")
	w := httptest.NewRecorder()
	app.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("race handler returned %d", w.Code)
	}
}

func TestTrustedProxySourceAndHopLimits(t *testing.T) {
	for _, tc := range []struct {
		name        string
		headers     []string
		raw         string
		trustOrigin bool
		wantIP      string
	}{
		{"malformed quotes", []string{"Forwarded", "X-Real-IP"}, `for=192.0.2.20;proto=https;host=invalid.test;by=", for=192.0.2.1`, true, ""},
		{"duplicate", []string{"Forwarded"}, `for=192.0.2.2;For=192.0.2.3`, true, ""},
		{"hop limit", []string{"Forwarded"}, `for=192.0.2.1;proto=https;host=invalid.test,for=10.0.0.2`, true, "10.0.0.2"},
		{"empty last hop", []string{"X-Forwarded-For", "X-Real-IP"}, "192.0.2.1, ", true, ""},
		{"invalid first source", []string{"X-Forwarded-For", "X-Real-IP"}, "unknown", true, ""},
		{"address only", []string{"X-Forwarded-For"}, "192.0.2.3", false, "192.0.2.3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := forest.New(nil, forest.WithTrustedProxyConfig(forest.TrustedProxyConfig{
				Networks: []string{"10.0.0.0/8"}, Headers: tc.headers, MaxTrustedHops: 1, TrustForwardedHost: tc.trustOrigin, TrustForwardedProto: tc.trustOrigin,
			}))
			defer app.Close(t.Context())
			app.Router().GET("/", func(c *forest.Ctx) error {
				if got := c.ForwardedClientIP(); got != tc.wantIP {
					t.Errorf("forwarded IP = %q, want %q", got, tc.wantIP)
				}
				if c.ClientScheme() != "http" || c.ClientHost() != "example.com" {
					t.Errorf("unverified origin %q %q", c.ClientScheme(), c.ClientHost())
				}
				return c.NoContent()
			})
			req := httptest.NewRequest("GET", "/", nil)
			req.RemoteAddr = "10.0.0.1:80"
			req.Header.Set(tc.headers[0], tc.raw)
			req.Header.Set("X-Real-IP", "192.0.2.77")
			req.Header.Set("X-Forwarded-Proto", "https")
			req.Header.Set("X-Forwarded-Host", "invalid.test")
			w := httptest.NewRecorder()
			app.ServeHTTP(w, req)
			if w.Code != 204 {
				t.Fatal(w.Code)
			}
		})
	}
}
