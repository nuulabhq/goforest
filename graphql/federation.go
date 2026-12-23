package graphql

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/nuulabhq/goforest"
)

// FederationService is returned by the Apollo Federation `_service` query.
type FederationService struct {
	SDL string `json:"sdl"`
}

type entityResolverDef struct {
	typeName  string
	keyFields string
	goType    reflect.Type
	resolve   func(ctx *forest.Ctx, rep map[string]any) (any, error)
}

// EnableFederation enables Apollo Federation v2 Subgraph support on this Schema,
// exposing `_service { sdl }` and `_entities(representations: [_Any!]!): [_Entity]!`.
func (s *Schema) EnableFederation() *Schema {
	s.mu.Lock()
	s.federationEnabled = true
	s.mu.Unlock()

	Query(s, "_service", func(_ *forest.Ctx, _ NoArgs) (FederationService, error) {
		return FederationService{SDL: s.FederatedSDL()}, nil
	}, WithDescription("Apollo Federation subgraph service metadata"))

	type entitiesArgs struct {
		Representations []map[string]any `json:"representations" validate:"required"`
	}
	Query(s, "_entities", func(ctx *forest.Ctx, args entitiesArgs) ([]any, error) {
		out := make([]any, len(args.Representations))
		for i, rep := range args.Representations {
			tn, _ := rep["__typename"].(string)
			s.mu.RLock()
			er, ok := s.entityResolvers[tn]
			s.mu.RUnlock()
			if !ok {
				return nil, fmt.Errorf("graphql/federation: no EntityResolver registered for __typename %q", tn)
			}
			ent, err := er.resolve(ctx, rep)
			if err != nil {
				return nil, err
			}
			out[i] = ent
		}
		return out, nil
	}, WithDescription("Apollo Federation subgraph entity reference resolver"))

	return s
}

// EntityResolver registers an Apollo Federation `@key` reference resolver for Entity
// (NestJS @ResolveReference() equivalent).
//
// Example:
//
//	graphql.EntityResolver(schema, "id", func(ctx *forest.Ctx, ref UserRef) (User, error) {
//	    return userRepo.FindByID(ctx.Context(), ref.ID)
//	})
func EntityResolver[Ref any, Entity any](
	s *Schema,
	keyFields string,
	fn func(ctx *forest.Ctx, ref Ref) (Entity, error),
) {
	entType := derefType(reflect.TypeOf((*Entity)(nil)).Elem())
	typeName := entType.Name()
	def := &entityResolverDef{
		typeName:  typeName,
		keyFields: keyFields,
		goType:    entType,
		resolve: func(ctx *forest.Ctx, rep map[string]any) (any, error) {
			raw, err := json.Marshal(rep)
			if err != nil {
				return nil, err
			}
			var ref Ref
			if err := json.Unmarshal(raw, &ref); err != nil {
				return nil, fmt.Errorf("graphql/federation: decode %s reference: %w", typeName, err)
			}
			return fn(ctx, ref)
		},
	}
	s.mu.Lock()
	s.entityResolvers[typeName] = def
	if !s.federationEnabled {
		s.mu.Unlock()
		s.EnableFederation()
		return
	}
	s.mu.Unlock()
}

// FederatedSDL renders an Apollo Federation v2 Subgraph SDL with @link and @key directives.
func (s *Schema) FederatedSDL() string {
	base := s.SDL()
	var b strings.Builder
	b.WriteString("extend schema @link(url: \"https://specs.apollo.dev/federation/v2.0\", import: [\"@key\"])\n\n")
	b.WriteString("scalar _Any\n\n")
	b.WriteString(base)
	return b.String()
}
