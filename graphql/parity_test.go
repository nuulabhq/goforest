package graphql_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
	"github.com/nuulabhq/goforest/graphql"
	foresttest "github.com/nuulabhq/goforest/testing"
)

type Money struct {
	Cents int
}

type Role string

const (
	RoleAdmin  Role = "ADMIN"
	RoleMember Role = "MEMBER"
)

type recordingPlugin struct {
	graphql.BasePlugin
	hooks []string
}

func (p *recordingPlugin) OnRequest(_ *forest.Ctx, _ *graphql.Request) error {
	p.hooks = append(p.hooks, "request")
	return nil
}
func (p *recordingPlugin) OnParse(_ *forest.Ctx, _ *graphql.Document) {
	p.hooks = append(p.hooks, "parse")
}
func (p *recordingPlugin) OnValidate(_ *forest.Ctx, _ *graphql.OperationDef, _ *graphql.Error) {
	p.hooks = append(p.hooks, "validate")
}
func (p *recordingPlugin) OnExecute(_ *forest.Ctx, _ *graphql.OperationDef) {
	p.hooks = append(p.hooks, "execute")
}
func (p *recordingPlugin) WillSendResponse(_ *forest.Ctx, _ *graphql.Response) {
	p.hooks = append(p.hooks, "response")
}

func TestScalarsEnumsInterfacesUnionsDirectivesMiddlewareAndPlugins(t *testing.T) {
	type Product struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Price Money  `json:"price"`
		Role  Role   `json:"role"`
	}
	type Video struct {
		ID       string `json:"id"`
		Title    string `json:"title"`
		Duration int    `json:"duration"`
	}
	type RoleArgs struct {
		Role Role `json:"role" validate:"required"`
	}

	schema := graphql.NewSchema()

	// 1. Custom Scalar
	graphql.RegisterScalar(schema, graphql.ScalarConfig[Money]{
		Name:        "Money",
		Description: "Formatted USD currency string",
		Serialize: func(m Money) (any, error) {
			return fmt.Sprintf("$%.2f", float64(m.Cents)/100.0), nil
		},
	})

	// 2. Enum
	graphql.RegisterEnumType(schema, "Role", []Role{RoleAdmin, RoleMember}, "User role")

	// 3. Interface & Union
	graphql.RegisterInterface(schema, "Node", []graphql.InterfaceField{{Name: "id", Type: "ID!"}}, Product{}, Video{})
	graphql.RegisterUnion(schema, "SearchResult", Product{}, Video{})

	// 4. Custom Directive (@upper)
	schema.RegisterDirective("upper", func(_ *forest.Ctx, _ map[string]any, next func() (any, error)) (any, error) {
		v, err := next()
		if err != nil {
			return nil, err
		}
		if s, ok := v.(string); ok {
			return strings.ToUpper(s), nil
		}
		return v, nil
	})

	// 5. Field Middleware (appends "!" to Product.name when not uppercased or wraps any field)
	var mwCalled bool
	schema.UseFieldMiddleware(func(ctx *forest.Ctx, info graphql.FieldInfo, next func() (any, error)) (any, error) {
		if info.ParentType == "Product" && info.FieldName == "name" {
			mwCalled = true
		}
		return next()
	})

	// 6. Lifecycle Plugins (TimingPlugin + custom recordingPlugin)
	recPlugin := &recordingPlugin{}
	schema.UsePlugins(graphql.TimingPlugin{}, recPlugin)

	graphql.Query(schema, "productsByRole", func(_ *forest.Ctx, args RoleArgs) ([]Product, error) {
		return []Product{{ID: "p1", Name: "Flannel Axe", Price: Money{Cents: 2499}, Role: args.Role}}, nil
	})

	graphql.Query(schema, "search", func(_ *forest.Ctx, _ graphql.NoArgs) ([]any, error) {
		return []any{
			Product{ID: "p1", Name: "Pine Saw", Price: Money{Cents: 1500}, Role: RoleMember},
			Video{ID: "v1", Title: "Forest Tour", Duration: 180},
		}, nil
	})

	ta := foresttest.New(t, []*forest.Module{
		graphql.Module(graphql.ModuleOptions{Schema: schema, UseHTTPStatusCodes: true}),
	})

	// Verify SDL contains Scalar, Enum, Interface, implements, Union, and Custom Directive
	sdl := schema.SDL()
	for _, want := range []string{
		"scalar Money",
		"directive @upper on FIELD",
		"enum Role {",
		"interface Node {",
		"union SearchResult = Product | Video",
		"type Product implements Node {",
	} {
		if !strings.Contains(sdl, want) {
			t.Fatalf("expected %q in SDL:\n%s", want, sdl)
		}
	}

	// Execute query exercising Custom Scalar, Enum arg, @upper directive, FieldMiddleware, and Plugins
	var resp graphql.Response
	ta.Post("/graphql").JSON(graphql.Request{
		Query: `{ productsByRole(role: ADMIN) { id name @upper price role } }`,
	}).Do().ExpectStatus(http.StatusOK).DecodeJSON(&resp)

	if len(resp.Errors) > 0 {
		t.Fatalf("unexpected GraphQL errors: %+v", resp.Errors)
	}
	prods := resp.Data.(map[string]any)["productsByRole"].([]any)
	p0 := prods[0].(map[string]any)
	if p0["name"] != "FLANNEL AXE" || p0["price"] != "$24.99" || p0["role"] != "ADMIN" {
		t.Fatalf("unexpected product resolution: %+v", p0)
	}
	if !mwCalled {
		t.Fatalf("expected FieldMiddleware to run on Product.name")
	}
	if resp.Extensions == nil || resp.Extensions["timing"] == nil {
		t.Fatalf("expected TimingPlugin response extensions, got %+v", resp.Extensions)
	}
	if got := strings.Join(recPlugin.hooks, ","); got != "request,parse,validate,execute,response" {
		t.Fatalf("unexpected plugin hook order: %s", got)
	}

	// Invalid enum value is rejected with 400
	ta.Post("/graphql").JSON(graphql.Request{
		Query: `{ productsByRole(role: SUPER_UNKNOWN) { id } }`,
	}).Do().ExpectStatus(http.StatusBadRequest).ExpectBodyContains("invalid value")

	// Polymorphic Union query with inline fragments
	var unionResp graphql.Response
	ta.Post("/graphql").JSON(graphql.Request{
		Query: `{ search { __typename ... on Product { id name price } ... on Video { id title duration } } }`,
	}).Do().ExpectStatus(http.StatusOK).DecodeJSON(&unionResp)
	if len(unionResp.Errors) > 0 {
		t.Fatalf("union query errors: %+v", unionResp.Errors)
	}
	items := unionResp.Data.(map[string]any)["search"].([]any)
	if len(items) != 2 {
		t.Fatalf("expected 2 union items, got %d", len(items))
	}
	if items[0].(map[string]any)["__typename"] != "Product" || items[0].(map[string]any)["price"] != "$15.00" {
		t.Fatalf("unexpected union item 0: %+v", items[0])
	}
	if items[1].(map[string]any)["__typename"] != "Video" || items[1].(map[string]any)["title"] != "Forest Tour" {
		t.Fatalf("unexpected union item 1: %+v", items[1])
	}
}

func TestSubscriptionsOverGraphQLWSAndSSE(t *testing.T) {
	type TickEvent struct {
		Seq  int    `json:"seq"`
		Text string `json:"text"`
	}
	type TickArgs struct {
		Prefix string `json:"prefix"`
	}

	schema := graphql.NewSchema()
	graphql.Subscription(schema, "ticks", func(_ *forest.Ctx, args TickArgs) (<-chan TickEvent, error) {
		ch := make(chan TickEvent, 2)
		pfx := args.Prefix
		if pfx == "" {
			pfx = "tick"
		}
		ch <- TickEvent{Seq: 1, Text: pfx + "-one"}
		ch <- TickEvent{Seq: 2, Text: pfx + "-two"}
		close(ch)
		return ch, nil
	})

	app := forest.New([]*forest.Module{
		graphql.Module(graphql.ModuleOptions{Schema: schema}),
	})
	suite := e2e.Start(t, app)

	// 1. Live graphql-ws WebSocket Subscription over real TCP
	ws := suite.WebSocket("/graphql")
	ws.SendJSON(map[string]any{"type": "connection_init"})
	var ack map[string]any
	ws.ExpectJSON(&ack, 2*time.Second)
	if ack["type"] != "connection_ack" {
		t.Fatalf("expected connection_ack, got %+v", ack)
	}

	ws.SendJSON(map[string]any{
		"id":   "sub-1",
		"type": "subscribe",
		"payload": map[string]any{
			"query": `subscription { ticks(prefix: "ws") { seq text } }`,
		},
	})

	var msg1, msg2, done map[string]any
	ws.ExpectJSON(&msg1, 2*time.Second)
	ws.ExpectJSON(&msg2, 2*time.Second)
	ws.ExpectJSON(&done, 2*time.Second)

	if msg1["type"] != "next" || msg1["id"] != "sub-1" {
		t.Fatalf("unexpected ws msg1: %+v", msg1)
	}
	tick1 := msg1["payload"].(map[string]any)["data"].(map[string]any)["ticks"].(map[string]any)
	tick2 := msg2["payload"].(map[string]any)["data"].(map[string]any)["ticks"].(map[string]any)
	if tick1["text"] != "ws-one" || tick2["text"] != "ws-two" {
		t.Fatalf("unexpected ws subscription ticks: %+v / %+v", tick1, tick2)
	}
	if done["type"] != "complete" {
		t.Fatalf("expected complete frame, got %+v", done)
	}

	// 2. Live graphql-sse Subscription over real TCP
	sse := suite.SSE(`/graphql?query=subscription+%7B+ticks(prefix%3A+%22sse%22)+%7B+seq+text+%7D+%7D`)
	ev1 := sse.ExpectEvent("next", 2*time.Second)
	if !strings.Contains(ev1.Data, `"sse-one"`) {
		t.Fatalf("unexpected SSE event 1: %+v", ev1)
	}
	ev2 := sse.ExpectEvent("next", 2*time.Second)
	if !strings.Contains(ev2.Data, `"sse-two"`) {
		t.Fatalf("unexpected SSE event 2: %+v", ev2)
	}
	sse.ExpectEvent("complete", 2*time.Second)
}

func TestApolloFederationSubgraphServiceAndEntities(t *testing.T) {
	type FedUser struct {
		ID    string `json:"id"`
		Email string `json:"email"`
	}
	type FedUserRef struct {
		ID string `json:"id"`
	}

	schema := graphql.NewSchema()
	graphql.EntityResolver(schema, "id", func(_ *forest.Ctx, ref FedUserRef) (FedUser, error) {
		return FedUser{ID: ref.ID, Email: ref.ID + "@forest.dev"}, nil
	})

	ta := foresttest.New(t, []*forest.Module{
		graphql.Module(graphql.ModuleOptions{Schema: schema, Federation: true}),
	})

	// 1. _service { sdl } returns Federation v2 SDL with @link and @key(fields: "id")
	var svcResp graphql.Response
	ta.Post("/graphql").JSON(graphql.Request{
		Query: `{ _service { sdl } }`,
	}).Do().ExpectStatus(http.StatusOK).DecodeJSON(&svcResp)
	if len(svcResp.Errors) > 0 {
		t.Fatalf("_service errors: %+v", svcResp.Errors)
	}
	fedSDL := svcResp.Data.(map[string]any)["_service"].(map[string]any)["sdl"].(string)
	if !strings.Contains(fedSDL, `@link(url: "https://specs.apollo.dev/federation/v2.0"`) ||
		!strings.Contains(fedSDL, `type FedUser @key(fields: "id")`) {
		t.Fatalf("unexpected Federation SDL:\n%s", fedSDL)
	}

	// 2. _entities(representations: [...]) resolves references cleanly via inline fragments
	var entResp graphql.Response
	ta.Post("/graphql").JSON(graphql.Request{
		Query: `query($reps: [_Any!]!) { _entities(representations: $reps) { ... on FedUser { __typename id email } } }`,
		Variables: map[string]any{
			"reps": []map[string]any{
				{"__typename": "FedUser", "id": "usr_1"},
				{"__typename": "FedUser", "id": "usr_2"},
			},
		},
	}).Do().ExpectStatus(http.StatusOK).DecodeJSON(&entResp)
	if len(entResp.Errors) > 0 {
		t.Fatalf("_entities errors: %+v", entResp.Errors)
	}
	ents := entResp.Data.(map[string]any)["_entities"].([]any)
	if len(ents) != 2 || ents[0].(map[string]any)["email"] != "usr_1@forest.dev" || ents[1].(map[string]any)["email"] != "usr_2@forest.dev" {
		t.Fatalf("unexpected _entities result: %+v", ents)
	}
}
