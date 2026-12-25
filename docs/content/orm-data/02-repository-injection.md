# Inject a repository into an HTTP service

Connect a park lookup endpoint to a typed repository, translate missing rows into HTTP responses and control database ownership during shutdown.

## Assemble a feature one dependency at a time

The API needs `GET /parks/:id`. Start with the model used by the database and a response type containing only the public fields. Keep the HTTP adapter thin. An internal worker can reuse the lookup method without constructing a request.

The example expects an existing PostgreSQL table named `parks` with an integer `id` and a text `name`. [Connect a SQL database](/docs/databases-datalakes-nosql/connections) first or supply an existing engine. Model registration and schema creation are separate choices.

## Wire the application

```go
package example

import (
	"context"
	"errors"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/orm"
)

type Park struct {
	ID   int64 `orm:"primaryKey"`
	Name string
}

type ParkCard struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type Parks struct{ repo *orm.Repository[Park] }

func NewParks(repo *orm.Repository[Park]) *Parks {
	return &Parks{repo: repo}
}

func (s *Parks) Lookup(ctx context.Context, id int64) (ParkCard, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return ParkCard{}, err
	}
	return ParkCard{ID: row.ID, Name: row.Name}, nil
}

func ParkRoutes(service *Parks) forest.ControllerFunc {
	return func(r *forest.Router) {
		r.GET("/parks/:id", func(c *forest.Ctx) error {
			id, err := c.ParamInt("id")
			if err != nil || id < 1 {
				return forest.BadRequest("invalid park ID")
			}
			card, err := service.Lookup(c.Context(), int64(id))
			if errors.Is(err, orm.ErrNotFound) {
				return forest.NotFound("unknown park")
			}
			if err != nil {
				return err
			}
			return c.OK(card)
		})
	}
}

func ParkApp(engine *orm.Engine) *forest.App {
	return forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		forest.NewModule("parks").
			Providers(orm.ForFeature[Park](), forest.Provider(NewParks)).
			Controllers(ParkRoutes),
	})
}
```

[Module](/reference/orm#Module) registers an engine that is available across the application. [ForFeature](/reference/orm#ForFeature) creates the provider for the precise type `*orm.Repository[Park]`. Forest passes that type to `NewParks` and uses the service to construct `ParkRoutes`.

A malformed ID fails with HTTP 400 before issuing SQL. A valid ID without a matching row becomes a 404. A successful read returns a JSON card such as `{"id":7,"name":"Cedar"}`. Other errors propagate to Forest's exception handling. Mapping every error to 404 would hide a broken connection from service monitoring.

## Reuse the service in a worker

For a batch job that already owns an engine, construct the repository directly. This uses the same lookup and response mapping as the controller.

```go
parks := NewParks(orm.NewRepository[Park](engine))
card, err := parks.Lookup(ctx, 7)
if err != nil { return err }
fmt.Println(card.Name)
```

The worker owns its engine's lifetime. In the application example, closing the app triggers the ORM module's destroy hook and closes the supplied engine. Sharing it with another component that outlives the app requires a deliberate ownership plan.

## Route one feature to another database

A reporting database may refresh overnight. To make its staleness explicit, use a separate read model and name the connection. Replace the single ORM module with [ConnectionsModule](/reference/orm#ConnectionsModule) and a feature provider chosen by name.

```go
databases := orm.ConnectionsModule(map[string]*orm.Engine{
    "primary":primary,
    "reporting":reporting,
})
reports := forest.NewModule("reports").Providers(
    orm.ForFeatureNamed[ParkSummary]("reporting"),
)
```

Here `ParkSummary` is your model for the reporting view. The registry exposes `default` as the unnamed engine if present, otherwise `primary`. [ForFeatureNamed](/reference/orm#ForFeatureNamed) looks up its connection during resolution. A misspelled connection name produces an error. Two providers of the same `*orm.Repository[Park]` have identical Go types. Use a separate model or distinct wrapper types when both sources are needed by one service.

## Diagnose initialization problems

When Forest cannot resolve a repository, compare the constructor's generic type to `ForFeature`, including the pointer position. Register `ForFeature[Park]()` for `*orm.Repository[Park]`. If the engine provider is missing, check whether `orm.Module()` was supplied a configured engine or can resolve `*db.DB`. For a missing table after startup, verify the selected schema and run the [migration plan](/docs/orm-data/migrations).

```bash
go test ./orm -run 'TestForestDIForFeatureAndTracingIntegration|TestManyToManyPreloadAndNamedConnectionsDI' -v
```
