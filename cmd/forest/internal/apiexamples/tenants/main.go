package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
)

type Member struct {
	Name   string `json:"name"`
	Studio string `json:"studio"`
}

func newApp(sessions map[string]Member) *forest.App {
	app := forest.New(nil)
	lookup := func(authorization string) (Member, bool) {
		member, ok := sessions[authorization]
		return member, ok
	}

	// A Forest guard authenticates first and sets trusted membership metadata.
	signIn := forest.GuardFunc(func(c *forest.Ctx) (bool, error) {
		values := c.Request().Header.Values("Authorization")
		if len(values) != 1 {
			return false, forest.Unauthorized("expected one credential")
		}
		member, ok := lookup(values[0])
		if !ok {
			return false, forest.Unauthorized("unknown session")
		}
		auth.SetPrincipal(c, &auth.Principal{Subject: member.Name, Meta: map[string]any{"studio_id": member.Studio}})
		return true, nil
	})
	app.Router().GET("/studios/:studio/me", forest.HandleNoBody(func(c *forest.Ctx) (Member, error) {
		p, _ := auth.PrincipalFromCtx(c)
		return Member{Name: p.Subject, Studio: c.Param("studio")}, nil
	})).Guards(signIn, auth.TenantGuard("studio", "studio_id"))

	// The equivalent net/http handler uses the route's r.PathValue("studio").
	app.Router().GET("/studios/:studio/profile", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		member, err := forest.TenantSession(r, "studio", lookup, func(m Member) string { return m.Studio })
		if err != nil {
			http.Error(w, err.Message, err.Status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(member)
	}))
	return app
}

func main() {
	token := os.Getenv("STUDIO_TOKEN")
	if token == "" {
		log.Fatal("set STUDIO_TOKEN before starting the server")
	}
	sessions := map[string]Member{"Bearer " + token: {Name: "Jo", Studio: "ink"}}
	if err := newApp(sessions).Listen("127.0.0.1:8080"); err != nil {
		log.Fatal(err)
	}
}
