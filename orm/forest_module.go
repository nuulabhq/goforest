package orm

import (
	"context"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/db"
)

// ModuleOptions configures the Forest ORM Module.
type ModuleOptions struct {
	// Engine is a pre-configured ORM Engine (takes precedence if non-nil).
	Engine *Engine
	// Models are automatically migrated on OnModuleInit when AutoMigrate is true.
	Models      []any
	AutoMigrate bool
	// Options are passed when constructing an Engine from *db.DB in DI.
	Options []EngineOption
}

// Module creates a global Forest ORMModule providing *orm.Engine.
// If opt.Engine is nil, it resolves *db.DB from Forest's DI container and wraps it
// with PostgresDialect automatically.
func Module(opts ...ModuleOptions) *forest.Module {
	var opt ModuleOptions
	if len(opts) > 0 {
		opt = opts[0]
	}

	var owned *Engine
	return forest.NewModule("orm").
		Global().
		Providers(forest.Factory(func(c *forest.Container) (*Engine, error) {
			if opt.Engine != nil {
				return opt.Engine, nil
			}
			database, err := forest.Resolve[*db.DB](c)
			if err != nil {
				return nil, err
			}
			owned = NewPGX(database, opt.Options...)
			return owned, nil
		})).
		OnInit(func(ctx context.Context, c *forest.Container) error {
			if opt.AutoMigrate && len(opt.Models) > 0 {
				eng, err := forest.Resolve[*Engine](c)
				if err != nil {
					return err
				}
				return eng.AutoMigrate(ctx, opt.Models...)
			}
			return nil
		}).
		OnDestroy(func(_ context.Context, _ *forest.Container) error {
			if opt.Engine != nil {
				return opt.Engine.Close()
			}
			return nil
		})
}

// ForFeature returns a forest.ProviderDef that injects *orm.Repository[T] into
// any feature module's services and controllers (NestJS TypeOrmModule.forFeature style).
//
// Example:
//
//	usersModule := forest.NewModule("users").
//	    Providers(
//	        orm.ForFeature[User](),
//	        forest.Provider(NewUsersService), // func(repo *orm.Repository[User]) *UsersService
//	    ).
//	    Controllers(NewUsersController)
func ForFeature[T any]() forest.ProviderDef {
	return forest.Factory(func(c *forest.Container) (*Repository[T], error) {
		eng, err := forest.Resolve[*Engine](c)
		if err != nil {
			return nil, err
		}
		return NewRepository[T](eng), nil
	})
}
