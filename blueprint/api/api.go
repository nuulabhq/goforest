// Package api serves a reviewed blueprint over REST and GraphQL. The two
// transports share field policies, tenant predicates and SQL operations.
package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/idempotency"
	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
)

// Principal comes from trusted application authentication. An empty ID
// identifies an anonymous caller and never grants roles or tenant access.
type Principal struct {
	ID       string
	Roles    []string
	TenantID string
}

// Event is emitted once a mutation has committed. It excludes row contents.
type Event struct {
	Action    string
	Model     string
	ID        string
	Principal Principal
}

type Options struct {
	// Authenticate returns a verified identity or the zero value for an
	// anonymous request. Returning an error rejects even public requests.
	Authenticate func(*forest.Ctx) (Principal, error)
	// Authorize can further restrict access. Arguments are action
	// (read, create, update or delete) and blueprint model name.
	Authorize   func(context.Context, Principal, string, string) error
	AfterCommit func(context.Context, Event)
	// A nil store rejects keyed mutations. Use a durable shared store across
	// instances. IdempotencyTTL bounds the retry window, default 24 hours.
	IdempotencyStore idempotency.Store
	IdempotencyTTL   time.Duration
	// MaxDepth and MaxCost bound GraphQL selections and REST includes.
	// The defaults are 6 levels and 5000 field values per operation.
	MaxDepth int
	MaxCost  int
}

// Server is an immutable schema paired with an application-owned SQL pool.
type Server struct {
	db       *sql.DB
	doc      blueprint.Document
	options  Options
	schema   *ast.Schema
	cascades map[change][]cascade
	schemaID string
}

// New validates and snapshots the document. It never creates or migrates tables.
func New(db *sql.DB, doc blueprint.Document, options Options) (*Server, error) {
	if db == nil {
		return nil, errors.New("blueprint: missing SQL database")
	}
	doc, err := prepare(doc)
	if err != nil {
		return nil, err
	}
	if options.MaxDepth <= 0 {
		options.MaxDepth = 6
	}
	if options.MaxCost <= 0 {
		options.MaxCost = 5000
	}
	if options.IdempotencyTTL <= 0 {
		options.IdempotencyTTL = 24 * time.Hour
	}
	s := &Server{doc: doc, db: db, options: options, cascades: cascadeIndex(doc), schemaID: fingerprint(doc)}
	if doc.GraphQL {
		s.schema, err = gqlparser.LoadSchema(&ast.Source{Name: "blueprint.graphql", Input: sdl(doc)})
		if err != nil {
			return nil, fmt.Errorf("blueprint GraphQL schema: %w", err)
		}
	}
	return s, nil
}

// Register mounts /api/<table> and/or /graphql on the supplied router.
// A parent router group can provide a common prefix and middleware.
func (s *Server) Register(r *forest.Router) {
	if s.doc.REST {
		s.registerREST(r)
	}
	if s.doc.GraphQL {
		r.POST("/graphql", forest.StrictJSON(s.graphql)).Summary("Execute a blueprint GraphQL operation").Response(200, "GraphQL response")
	}
}

func prepare(input blueprint.Document) (blueprint.Document, error) {
	var doc blueprint.Document
	// Normalize can add inverse relations. Isolate the caller's maps and slices
	// so future changes to the original policy cannot affect running requests.
	b, err := json.Marshal(input)
	if err == nil {
		err = json.Unmarshal(b, &doc)
	}
	if err == nil {
		err = blueprint.Normalize(&doc)
	}
	if err == nil {
		err = blueprint.Validate(&doc)
	}
	return doc, err
}

// CanRead reports whether the model exposes a collection and item endpoints.
// Callers still need a matching role and, if applicable, a tenant.
func CanRead(m blueprint.Model) bool {
	return len(m.PrimaryKey) > 0 && len(m.Policy.Fields) > 0 && len(m.Policy.Read) > 0
}

// CanWrite reports whether update and delete operations are exposed.
func CanWrite(m blueprint.Model) bool {
	return CanRead(m) && len(m.Policy.Write) > 0 && len(m.Policy.Writable) > 0
}

// CanCreate additionally requires a recoverable, server-assigned primary key
// and a source for each required column. Composite keys remain addressable
// for reads, updates and deletes.
func CanCreate(m blueprint.Model) bool {
	if !CanWrite(m) || len(m.PrimaryKey) != 1 {
		return false
	}
	id := m.PrimaryKey[0]
	pk := m.Fields[id]
	if !pk.AutoIncrement && (pk.Type != "uuid" || pk.Generated) {
		return false
	}
	for name, f := range m.Fields {
		if name != id && name != m.Tenant && !f.Generated && !f.Nullable && f.Default == "" && !slices.Contains(m.Policy.Writable, name) {
			return false
		}
	}
	return true
}

func keys[T any](m map[string]T) []string { return slices.Sorted(maps.Keys(m)) }

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type request struct {
	*Server
	ctx       context.Context
	principal Principal
	sql       queryer
	events    []Event
	client    *forest.Ctx
}

func (s *Server) start(c *forest.Ctx) (*request, error) {
	req := &request{Server: s, ctx: c.Context(), sql: s.db, client: c}
	if s.options.Authenticate != nil {
		p, err := s.options.Authenticate(c)
		var failure *forest.HTTPError
		if errors.As(err, &failure) && failure.Status == 503 {
			return nil, forest.ServiceUnavailable("authentication service unavailable")
		}
		if err != nil {
			return nil, forest.Unauthorized("authentication failed")
		}
		if strings.TrimSpace(p.ID) != "" {
			req.principal = p
		}
	}
	return req, nil
}

func (r *request) allow(name, action string) error {
	m := r.doc.Models[name]
	grants := m.Policy.Read
	if !CanRead(m) {
		return forest.Forbidden("model access denied")
	}
	if action != "read" {
		if !CanWrite(m) || action == "create" && !CanCreate(m) {
			return forest.Forbidden("mutation denied")
		}
		grants = m.Policy.Write
	}
	public := action == "read" && m.Tenant == "" && slices.Contains(grants, "public")
	if !public {
		if r.principal.ID == "" {
			return forest.Unauthorized("authentication required")
		}
		if !slices.ContainsFunc(grants, func(role string) bool {
			return role != "" && role != "public" && slices.Contains(r.principal.Roles, role)
		}) {
			return forest.Forbidden("role denied")
		}
	}
	if m.Tenant != "" && r.principal.TenantID == "" {
		return forest.Forbidden("tenant required")
	}
	if r.options.Authorize != nil && r.options.Authorize(r.ctx, r.principal, action, name) != nil {
		return forest.Forbidden("access denied")
	}
	return nil
}

// A GraphQL mutation may include multiple fields. Run all of them and their
// selections in the same transaction. Failed reads also roll back the write.
func (r *request) transaction(fn func() error) error {
	tx, err := r.db.BeginTx(r.ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r.sql = tx
	if err := fn(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if r.options.AfterCommit != nil {
		for _, event := range r.events {
			r.options.AfterCommit(r.ctx, event)
		}
	}
	return nil
}

func publicError(err error) *forest.HTTPError {
	var e *forest.HTTPError
	if errors.As(err, &e) {
		return e
	}
	return forest.InternalServerError("database operation failed").WithCause(err)
}
