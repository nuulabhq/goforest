package fastengine_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
)

type parityLine struct {
	SKU      string  `json:"sku" validate:"required,min=3"`
	Quantity int     `json:"quantity" validate:"min=1,max=10"`
	Price    float64 `json:"price"`
}

type parityOrder struct {
	Note  string       `json:"note"`
	Lines []parityLine `json:"lines" validate:"required,max=3"`
}

func parityApp() *forest.App {
	app := forest.New(nil, forest.WithHealthCheck(false), forest.WithLogger(slog.New(slog.DiscardHandler)))
	r := app.Router()
	dump := func(c *forest.Ctx) error {
		first := []any{
			c.Method(), c.Path(), c.RoutePath(), c.Param("id"), c.Query("q"), c.QueryDefault("none", "fallback"), c.ClientIP(), c.BearerToken(),
			c.Header("x-one"), c.Header("X-Many"), c.Header("Host"), c.Header("X-Missing"), c.Header("X:One"), c.RequestID(),
		}
		req := c.Request()
		if c.Request() != req {
			return errors.New("built two requests")
		}
		header := req.Header.Clone()
		return c.JSON(200, map[string]any{
			"before": first, "header": header, "host": req.Host, "uri": req.RequestURI, "path": req.URL.Path, "query": req.URL.Query(),
			"value": req.PathValue("id"), "cookies": c.Cookies(), "length": req.ContentLength, "proto": req.Proto, "close": req.Close,
			"after": []any{c.Method(), c.Path(), c.Param("id"), c.Query("q"), c.Header("x-one")},
		})
	}
	r.GET("/dump/:id", dump)
	r.DELETE("/dump/:id", dump)
	r.OPTIONS("/dump/:id", dump)
	r.POST("/orders", forest.HandleJSON(func(c *forest.Ctx, in parityOrder) (any, error) { return in, nil }))
	r.POST("/bind", func(c *forest.Ctx) error {
		var a, b map[string]any
		first := c.BindJSON(&a)
		second := c.BindJSON(&b)
		return c.JSON(200, []any{a, fmt.Sprint(first), b, fmt.Sprint(second)})
	})
	r.PUT("/strict", func(c *forest.Ctx) error {
		var in parityOrder
		if err := c.BindJSONStrict(&in); err != nil {
			return err
		}
		return c.JSON(200, in)
	})
	r.POST("/std", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %v %d %s", body, err, r.ContentLength, r.Header.Get("Content-Type"))
	})
	r.POST("/limited", func(c *forest.Ctx) error {
		body, err := io.ReadAll(c.Request().Body)
		return c.JSON(200, []any{string(body), err != nil})
	}).Use(forest.BodyLimit(8))
	r.POST("/captured", func(c *forest.Ctx) error {
		var in any
		err := c.BindJSON(&in)
		return c.JSON(200, []any{string(c.RawBody()), in, err == nil})
	}).Use(forest.RawBody())
	r.GET("/headers", func(c *forest.Ctx) error {
		c.SetHeader("x-lower", "1")
		c.SetHeader("X-Twice", "first")
		c.SetHeader("X-Twice", "second")
		c.AddHeader("X-List", "a")
		c.AddHeader("x-list", " b ")
		c.SetHeader("X-Split", "a\r\nX-Injected: yes")
		c.SetHeader("X Bad", "1")
		c.SetHeader("X-Latin", "\xe9")
		if c.Query("map") != "" {
			c.Response().Header().Set("X-Map", "1")
			c.SetHeader("X-Twice", "third")
		}
		if c.Query("type") != "" {
			c.SetHeader("Content-Type", "application/problem+json")
		}
		c.SetCookie(&http.Cookie{Name: "a", Value: "b"})
		err := c.JSON(202, "ok")
		c.SetHeader("X-Late", "1")
		return err
	})
	r.GET("/plain", func(c *forest.Ctx) error {
		c.SetHeader("X-One", "1")
		c.SetHeader("X-Two", "2")
		c.SetHeader("X-One", "3")
		return c.JSON(200, []string{"<a>", c.Response().Header().Get("X-One")})
	})
	r.GET("/twice", func(c *forest.Ctx) error {
		if err := c.Text(200, "one"); err != nil {
			return err
		}
		_, err := io.WriteString(c.Response(), " two")
		return err
	})
	r.GET("/seen", func(c *forest.Ctx) error {
		err := c.JSON(200, 1)
		if got := c.Response().Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
			t := fmt.Sprintf("lost type %q", got)
			_, err = io.WriteString(c.Response(), t)
		}
		return err
	})
	r.GET("/empty", func(c *forest.Ctx) error { return c.NoContent() })
	r.GET("/none", func(c *forest.Ctx) error { return nil })
	r.GET("/unmodified", func(c *forest.Ctx) error { return c.Status(304) })
	r.GET("/type", func(c *forest.Ctx) error { return c.Bytes(200, "text/x\r\nX-Injected: yes", []byte("x")) })
	r.GET("/sniffed", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "<html><body>hi") })
	r.GET("/html", func(c *forest.Ctx) error { return c.HTML(200, "<b>é</b>") })
	r.GET("/large", func(c *forest.Ctx) error { return c.Text(200, strings.Repeat("forest ", 40_000)) })
	r.GET("/moved", func(c *forest.Ctx) error { return c.Redirect(302, "/plain?a=b") })
	r.GET("/fails", func(c *forest.Ctx) error { return forest.NotFound("no %s", "tree") })
	r.GET("/unsupported", func(c *forest.Ctx) error { return c.JSON(200, map[string]any{"f": func() {}}) })
	r.GET("/timeout", func(c *forest.Ctx) error {
		<-c.Context().Done()
		return c.JSON(503, c.Context().Err().Error())
	}).Use(func(next forest.HandlerFunc) forest.HandlerFunc {
		return func(c *forest.Ctx) error {
			ctx, cancel := contextWithTimeout(c, 5*time.Millisecond)
			defer cancel()
			c.WithContext(ctx)
			return next(c)
		}
	})
	r.GET("/wrapped", func(c *forest.Ctx) error { return c.JSON(200, strings.Repeat("a", 5000)) }).Use(forest.Compress())
	r.GET("/secured", func(c *forest.Ctx) error { return c.JSON(200, "ok") }).Use(forest.Helmet(), forest.SecurityHeaders(), forest.CORS(forest.CORSConfig{}))
	return app
}

type reply struct {
	status int
	header []string
	body   string
}

func readReply(t *testing.T, r *bufio.Reader, message string) reply {
	t.Helper()
	method, _, _ := strings.Cut(message, " ")
	res, err := http.ReadResponse(r, &http.Request{Method: method})
	if err != nil {
		t.Fatalf("%q: %v", message, err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("%q: %v", message, err)
	}
	if _, err := http.ParseTime(res.Header.Get("Date")); err != nil {
		t.Errorf("%q: %v", message, err)
	}
	res.Header.Del("Date")
	// Buffering lets the engine send a length where net/http must chunk.
	res.Header.Del("Content-Length")
	out := reply{status: res.StatusCode, body: string(body)}
	for name, values := range res.Header {
		out.header = append(out.header, name+": "+strings.Join(values, " | "))
	}
	slices.Sort(out.header)
	return out
}

func TestEnginesAgree(t *testing.T) {
	const host = " HTTP/1.1\r\nHost: Forest.test:80\r\n"
	post := func(line, body string) string {
		return fmt.Sprintf("%s%sContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", line, host, len(body), body)
	}
	chunked := func(line, body string) string {
		return fmt.Sprintf("%s%sTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n\r\n", line, host, len(body), body)
	}
	var messages []string
	for _, target := range []string{"/dump/42", "/dump/a.b~c?q=a+b%26c&q=2&bad=%zz&;x=1", "/dump/a%2Fb?q=%C3%A9", "/dump/x?", "/dump/", "/dump//", "/missing?q=1", "/dump/42/"} {
		messages = append(messages, "GET "+target+host+"\r\n",
			"DELETE "+target+host+"x-one:  a b \r\nX-Many: 1\r\nx-many: 2\r\nAuthorization: bearer  tok \r\nX-Forwarded-For: 1.2.3.4, 5.6.7.8\r\nX-Request-ID: r-1\r\nCookie: a=b; c=\"d\"\r\nCookie: e=f\r\nX-Empty:\r\n\r\n")
	}
	messages = append(messages, "OPTIONS /dump/1"+host+"\r\n", "HEAD /dump/1"+host+"\r\n", "POST /dump/1"+host+"Content-Length: 0\r\n\r\n")
	for _, path := range []string{"/headers", "/headers?map=1", "/headers?type=1", "/plain", "/twice", "/seen", "/empty", "/none", "/unmodified", "/type",
		"/sniffed", "/html", "/large", "/moved", "/fails", "/unsupported", "/timeout", "/secured"} {
		messages = append(messages, "GET "+path+host+"Accept-Encoding: gzip\r\nOrigin: http://a.test\r\n\r\n", "HEAD "+path+host+"\r\n")
	}
	messages = append(messages, "GET /wrapped"+host+"\r\n", "GET /wrapped"+host+"Accept-Encoding: gzip\r\n\r\n")
	for _, body := range []string{
		"", "{}", "null", "[]", " { } ", `{"note":"é é \n","lines":[{"sku":"abc","quantity":2,"price":10.25}]}`, `{"lines":[{"sku":"a","quantity":0},{"sku":"","quantity":11}]}`,
		`{"NOTE":"x","lines":[{"sku":"abc","quantity":1}],"lines":[{"sku":"xyz","quantity":3}]}`, `{"lines":"x"}`, `{"lines":[{"quantity":1.5}]}`, `{"note":1}`, `{} {}`, `{}x`, `{"a":`,
		`{"a":1e400}`, "{\"a\":\"\xff\"}", `{"a":{"b":[1,2.50,-0,true,null,"<&>"]}}`, strings.Repeat("[", 200), `{"a":"` + strings.Repeat("z", 30_000) + `"}`,
	} {
		for _, line := range []string{"POST /orders", "POST /bind", "PUT /strict", "POST /std", "POST /limited", "POST /captured"} {
			messages = append(messages, post(line, body), chunked(line, "x"+body))
		}
	}

	replies := map[string][]reply{}
	for _, engine := range []string{"net/http", "fastengine"} {
		conn := contractConn(t, parityApp(), engine == "fastengine")
		conn.SetDeadline(time.Now().Add(60 * time.Second))
		reader := bufio.NewReaderSize(conn, 64<<10)
		for i, m := range messages {
			// Vary where the message is split. Most arrive whole.
			for part := range strings.SplitSeq(m, "\x00") {
				cut := (i * 37) % (len(part) + 1)
				if i%3 != 0 {
					cut = len(part)
				}
				io.WriteString(conn, part[:cut])
				if cut < len(part) {
					time.Sleep(time.Millisecond)
					io.WriteString(conn, part[cut:])
				}
			}
			replies[engine] = append(replies[engine], readReply(t, reader, m))
		}
		// Then everything in one pipeline, with replies in order.
		var wg sync.WaitGroup
		wg.Go(func() { io.WriteString(conn, strings.Join(messages, "")) })
		for _, m := range messages {
			replies[engine] = append(replies[engine], readReply(t, reader, m))
		}
		wg.Wait()
	}
	for i, want := range replies["net/http"] {
		got := replies["fastengine"][i]
		if got.status != want.status || got.body != want.body || !slices.Equal(got.header, want.header) {
			t.Errorf("%.200q (pipelined %t)\n got %d %q %.600q\nwant %d %q %.600q", messages[i%len(messages)], i >= len(messages),
				got.status, got.header, got.body, want.status, want.header, want.body)
		}
	}
}

func contextWithTimeout(c *forest.Ctx, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(c.Context(), d)
}
