package fastengine_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/fastengine"
)

func contractConn(t *testing.T, app *forest.App, fast bool) net.Conn {
	t.Helper()
	t.Cleanup(func() { app.Close(nil) })
	if err := app.Bootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}

	var server forest.HTTPServer = &http.Server{Handler: app}
	if fast {
		s, err := fastengine.New().NewServer(forest.HTTPServerConfig{Handler: app, ReadHeaderTimeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		server = s
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				t.Error(err)
			}
		case <-ctx.Done():
			t.Error("server did not stop")
		}
	})
	conn, err := net.DialTimeout("tcp", ln.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestHTTPContract(t *testing.T) {
	for _, engine := range []string{"net/http", "fastengine"} {
		t.Run(engine, func(t *testing.T) {
			app := forest.New(nil, forest.WithHealthCheck(false))
			seen := make(chan context.Context, 1)
			r := app.Router()
			r.GET("/trails/:id", func(c *forest.Ctx) error {
				req := c.Request()
				seen <- c.Context()
				c.SetCookie(&http.Cookie{Name: "id", Value: "123", Path: "/", HttpOnly: true})
				c.SetCookie(&http.Cookie{Name: "theme", Value: "night"})
				c.AddHeader("X-Tag", "one")
				c.AddHeader("X-Tag", "two")
				return c.Text(200, strings.Join([]string{
					req.Host, req.Header.Get("Host"), req.URL.EscapedPath(), req.URL.RawQuery,
					c.Param("id"), req.PathValue("id"), c.Query("q"), c.Cookies()["session"],
				}, "|"))
			})
			r.POST("/orders", func(c *forest.Ctx) error {
				var in struct{ SKU string }
				if err := c.BindJSONStrict(&in); err != nil {
					return err
				}
				return c.Created(in.SKU)
			}).Guards(forest.HeaderGuard("Authorization", func(token string) bool { return token == "Bearer test" }))
			r.GET("/ping", func(c *forest.Ctx) error { return c.Text(200, "pong") })
			r.DELETE("/orders", func(c *forest.Ctx) error { return c.NoContent() })
			r.POST("/form", func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, r.PostFormValue("name"))
			})

			// Keep one physical connection. A stray HEAD body would corrupt the next response.
			conn := contractConn(t, app, engine == "fastengine")
			reader := bufio.NewReader(conn)
			check := func(method, path, body string, headers http.Header, code int, want string) http.Header {
				t.Helper()
				req, err := http.NewRequest(method, "http://Forest.test:8080"+path, strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header = headers
				if err := req.Write(conn); err != nil {
					t.Fatal(err)
				}
				resp, err := http.ReadResponse(reader, req)
				if err != nil {
					t.Fatalf("%s %s: %v", method, path, err)
				}
				defer resp.Body.Close()
				got, err := io.ReadAll(resp.Body)
				if err != nil || resp.StatusCode != code || (code < 400 && string(got) != want) {
					t.Fatalf("%s %s: got %d %q (%v), want %d %q", method, path, resp.StatusCode, got, err, code, want)
				}
				return resp.Header
			}
			h := check("GET", "/trails/a%2Bb?q=a+b%26c", "", http.Header{"Cookie": {"session=cedar"}}, 200,
				"Forest.test:8080||/trails/a%2Bb|q=a+b%26c|a+b|a+b|a b&c|cedar")
			if !slices.Equal(h.Values("X-Tag"), []string{"one", "two"}) ||
				!slices.Equal(h.Values("Set-Cookie"), []string{"id=123; Path=/; HttpOnly", "theme=night"}) {
				t.Fatalf("lost multi-value headers: %v", h)
			}
			reqCtx := <-seen
			select {
			case <-reqCtx.Done():
			case <-time.After(time.Second):
				t.Fatal("request context still live after handler returned")
			}
			auth := http.Header{"Authorization": {"Bearer test"}, "Content-Type": {"application/json"}}
			check("POST", "/orders", `{"sku":"maple"}`, auth, 201, "\"maple\"\n")
			check("POST", "/orders", `{} {}`, auth, 400, "")
			check("POST", "/orders", `{}`, nil, 401, "")
			auth.Add("Authorization", "Bearer test")
			check("POST", "/orders", `{}`, auth, 401, "")
			if h := check("HEAD", "/ping", "", nil, 200, ""); h.Get("Content-Length") != "4" {
				t.Fatalf("HEAD lost GET representation length: %v", h)
			}
			check("DELETE", "/orders", "", nil, 204, "")
			check("POST", "/form?name=ignored", "name=red+pine", http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, 200, "red pine")
			if h := check("GET", "/ping", "", nil, 200, "pong"); h.Get("Set-Cookie") != "" || h.Get("X-Tag") != "" {
				t.Fatalf("response headers leaked between requests: %v", h)
			}
		})
	}
}
