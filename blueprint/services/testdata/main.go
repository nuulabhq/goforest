// Loopback protocol fixture for sdks/tests/services.test.mjs.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/api"
	"github.com/nuulabhq/goforest/blueprint/dbconn"
	"github.com/nuulabhq/goforest/blueprint/services"
)

func main() {
	doc, err := blueprint.Decode([]byte(`rest: true
models:
  Task:
    fields: {tenant_id: string, label: string}
    tenant: tenant_id
    policy:
      read: [staff]
      fields: [id, label]
      write: [staff]
      writable: [label]
`))
	if err != nil {
		panic(err)
	}
	db, err := dbconn.Open("sqlite", ":memory:")
	if err != nil {
		panic(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TABLE tasks(id INTEGER PRIMARY KEY, label TEXT NOT NULL, tenant_id TEXT NOT NULL)"); err != nil {
		panic(err)
	}
	s, err := services.New(services.Options{Document: *doc,
		Password: func(_ context.Context, email, password string) (services.User, error) {
			if password != "fixture-password" {
				return services.User{}, errors.New("denied")
			}
			return services.User{ID: email, Email: email, TenantID: "demo", Roles: []string{"staff"}}, nil
		},
		Resolve: func(_ context.Context, u services.User, tenant string) (services.User, error) {
			if tenant != "demo" && tenant != "other" {
				return services.User{}, errors.New("forbidden")
			}
			u.TenantID = tenant
			return u, nil
		},
		AuthorizeChannel: func(_ context.Context, p api.Principal, room, action string) error {
			if p.ID == "" || room != "chat" {
				return errors.New("denied")
			}
			return nil
		},
	})
	if err != nil {
		panic(err)
	}
	defer s.Close()
	server, err := api.New(db, *doc, api.Options{Authenticate: s.Authenticate, AfterCommit: s.AfterCommit})
	if err != nil {
		panic(err)
	}
	app := forest.New(nil)
	if err := s.Register(app.Router()); err != nil {
		panic(err)
	}
	server.Register(app.Router())
	srv := httptest.NewServer(app)
	fmt.Println(srv.URL)
	_, _ = io.Copy(io.Discard, os.Stdin)
	s.Close()
	srv.Close()
}
