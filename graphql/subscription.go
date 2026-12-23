package graphql

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"

	"github.com/nuulabhq/goforest"
)

type subscriptionDef struct {
	fieldDef
	subscribe func(ctx *forest.Ctx, rawArgs map[string]any) (<-chan any, error)
}

// Subscription registers a typed real-time GraphQL Subscription (NestJS @Subscription() style).
// Events emitted on the returned channel are automatically projected through the
// client's GraphQL selection set (supporting aliases, fragments, directives, and FieldResolvers)
// and streamed over either graphql-ws WebSockets or graphql-sse Server-Sent Events!
func Subscription[Args any, Evt any](
	s *Schema,
	name string,
	fn func(ctx *forest.Ctx, args Args) (<-chan Evt, error),
	opts ...FieldOption,
) {
	argsT := derefType(reflect.TypeOf((*Args)(nil)).Elem())
	resT := reflect.TypeOf((*Evt)(nil)).Elem()
	fd := fieldDef{
		name:     name,
		argsType: argsT,
		args:     extractArgDefs(argsT),
		resType:  resT,
	}
	for _, o := range opts {
		if o != nil {
			o(&fd)
		}
	}
	sd := &subscriptionDef{
		fieldDef: fd,
		subscribe: func(ctx *forest.Ctx, rawArgs map[string]any) (<-chan any, error) {
			if err := validateEnumArgs(s, argsT, rawArgs); err != nil {
				return nil, forest.BadRequest("%v", err)
			}
			var args Args
			if err := bindGraphQLArgs(rawArgs, &args); err != nil {
				return nil, err
			}
			if err := forest.Validate(&args); err != nil {
				return nil, err
			}
			typedCh, err := fn(ctx, args)
			if err != nil {
				return nil, err
			}
			out := make(chan any, 16)
			go func() {
				defer close(out)
				reqCtx := ctx.Context()
				for {
					select {
					case <-reqCtx.Done():
						return
					case evt, ok := <-typedCh:
						if !ok {
							return
						}
						select {
						case out <- evt:
						case <-reqCtx.Done():
							return
						}
					}
				}
			}()
			return out, nil
		},
	}
	s.mu.Lock()
	s.subscriptions[name] = sd
	s.mu.Unlock()
}

// Subscribe parses and starts a real-time GraphQL subscription, returning a
// channel of projected GraphQL *Response messages until the source closes or ctx is cancelled.
func (s *Schema) Subscribe(ctx *forest.Ctx, req Request) (<-chan *Response, error) {
	if strings.TrimSpace(req.Query) == "" {
		return nil, fmt.Errorf("graphql: subscription query is required")
	}
	doc, err := Parse(req.Query)
	if err != nil {
		return nil, err
	}
	op, err := selectOperation(doc, req.OperationName)
	if err != nil {
		return nil, err
	}
	if op.Type != "subscription" {
		return nil, fmt.Errorf("graphql: expected subscription operation, got %q", op.Type)
	}

	vars := mergeVariables(op, req.Variables)
	if secErr := s.validateOperation(doc, op, vars); secErr != nil {
		return nil, secErr
	}

	ex := &executor{schema: s, doc: doc, vars: vars, ctx: ctx}
	fields := ex.collectFields("Subscription", op.Selections)
	if len(fields) != 1 {
		return nil, fmt.Errorf("graphql: subscription operation must select exactly 1 root field")
	}
	rootField := fields[0]
	respKey := rootField.Name
	if rootField.Alias != "" {
		respKey = rootField.Alias
	}

	s.mu.RLock()
	sd, ok := s.subscriptions[rootField.Name]
	s.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("graphql: unknown subscription field %q", rootField.Name)
	}
	if err := ex.checkGuards(sd.guards); err != nil {
		return nil, err
	}

	args := ex.evalArgs(rootField.Arguments)
	srcCh, err := sd.subscribe(ctx, args)
	if err != nil {
		return nil, err
	}

	out := make(chan *Response, 16)
	go func() {
		defer close(out)
		for evt := range srcCh {
			evtExec := &executor{schema: s, doc: doc, vars: vars, ctx: ctx}
			projected := evtExec.resolveValue(evt, gqlTypeName(evt), rootField.Selections, []any{respKey})
			out <- &Response{
				Data:          map[string]any{respKey: projected},
				Errors:        evtExec.errors,
				OperationType: "subscription",
				HTTPStatus:    http.StatusOK,
			}
		}
	}()
	return out, nil
}

/* ───────────────────────── graphql-ws WebSocket Protocol ───────────────────────── */

type gqlWSMessage struct {
	ID      string          `json:"id,omitempty"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// serveGraphQLWS implements the modern graphql-ws subprotocol over Forest's pure-Go WebSocket.
func (c *gqlController) serveGraphQLWS(ctx *forest.Ctx) error {
	ws, err := ctx.UpgradeWebSocket()
	if err != nil {
		return err
	}
	defer ws.Close()

	var (
		mu     sync.Mutex
		active = make(map[string]func())
	)
	cancelAll := func() {
		mu.Lock()
		for id, cancel := range active {
			cancel()
			delete(active, id)
		}
		mu.Unlock()
	}
	defer cancelAll()

	for {
		_, raw, err := ws.ReadMessage()
		if err != nil {
			return nil
		}
		var msg gqlWSMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}

		switch msg.Type {
		case "connection_init":
			_ = ws.WriteJSON(gqlWSMessage{Type: "connection_ack"})

		case "ping":
			_ = ws.WriteJSON(gqlWSMessage{Type: "pong"})

		case "subscribe":
			var req Request
			if err := json.Unmarshal(msg.Payload, &req); err != nil {
				b, _ := json.Marshal([]*Error{{Message: err.Error()}})
				_ = ws.WriteJSON(gqlWSMessage{ID: msg.ID, Type: "error", Payload: b})
				continue
			}

			// Support both subscriptions and single queries/mutations over graphql-ws
			doc, pErr := Parse(req.Query)
			if pErr != nil {
				b, _ := json.Marshal([]*Error{{Message: pErr.Error()}})
				_ = ws.WriteJSON(gqlWSMessage{ID: msg.ID, Type: "error", Payload: b})
				continue
			}
			op, oErr := selectOperation(doc, req.OperationName)
			if oErr != nil {
				b, _ := json.Marshal([]*Error{{Message: oErr.Error()}})
				_ = ws.WriteJSON(gqlWSMessage{ID: msg.ID, Type: "error", Payload: b})
				continue
			}

			if op.Type != "subscription" {
				resp := c.schema.Execute(ctx, req)
				b, _ := json.Marshal(resp)
				_ = ws.WriteJSON(gqlWSMessage{ID: msg.ID, Type: "next", Payload: b})
				_ = ws.WriteJSON(gqlWSMessage{ID: msg.ID, Type: "complete"})
				continue
			}

			subCh, sErr := c.schema.Subscribe(ctx, req)
			if sErr != nil {
				b, _ := json.Marshal([]*Error{{Message: sErr.Error()}})
				_ = ws.WriteJSON(gqlWSMessage{ID: msg.ID, Type: "error", Payload: b})
				continue
			}

			stopCh := make(chan struct{})
			var once sync.Once
			stop := func() { once.Do(func() { close(stopCh) }) }
			mu.Lock()
			active[msg.ID] = stop
			mu.Unlock()

			subID := msg.ID
			go func() {
				defer func() {
					mu.Lock()
					delete(active, subID)
					mu.Unlock()
				}()
				for {
					select {
					case <-stopCh:
						return
					case resp, ok := <-subCh:
						if !ok {
							_ = ws.WriteJSON(gqlWSMessage{ID: subID, Type: "complete"})
							return
						}
						b, _ := json.Marshal(resp)
						if err := ws.WriteJSON(gqlWSMessage{ID: subID, Type: "next", Payload: b}); err != nil {
							return
						}
					}
				}
			}()

		case "complete":
			mu.Lock()
			if cancel, ok := active[msg.ID]; ok {
				cancel()
				delete(active, msg.ID)
			}
			mu.Unlock()
		}
	}
}

/* ───────────────────────── graphql-sse Server-Sent Events ───────────────────────── */

func (c *gqlController) serveGraphQLSSE(ctx *forest.Ctx, req Request) error {
	subCh, err := c.schema.Subscribe(ctx, req)
	if err != nil {
		return forest.BadRequest("%v", err)
	}
	sse, err := ctx.SSE()
	if err != nil {
		return err
	}
	for resp := range subCh {
		if err := sse.SendJSON("next", resp); err != nil {
			return nil
		}
	}
	_ = sse.Send("complete", "")
	return nil
}
