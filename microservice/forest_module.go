package microservice

import (
	"context"
	"fmt"
	"reflect"
	"sync"

	"github.com/nuulabhq/goforest"
)

// Handler is implemented by NestJS-style microservice handler structs that
// register @MessagePattern / @EventPattern handlers onto a *microservice.Server.
type Handler interface {
	Register(s *Server)
}

// ModuleOptions configures a hybrid Forest Microservice Module (equivalent to
// NestJS app.connectMicroservice()).
type ModuleOptions struct {
	// Transport is the ServerTransport to listen on (defaults to NewMemoryTransport).
	Transport ServerTransport
	// Handlers are Handler instances or constructor functions auto-wired via Forest DI.
	Handlers []any
	// Guards are server-wide microservice Guards.
	Guards []Guard
	// Interceptors are server-wide microservice Interceptors.
	Interceptors []Interceptor
	// ServerOptions customize the underlying *Server.
	ServerOptions []ServerOption
}

// Module creates a global Forest Module that wires microservice Handlers via DI,
// starts the microservice Server on OnAppBootstrap, and shuts it down gracefully
// on OnModuleDestroy — enabling Hybrid Apps (HTTP + GraphQL + Microservices in one process).
func Module(opts ...ModuleOptions) *forest.Module {
	var opt ModuleOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	tr := opt.Transport
	if tr == nil {
		tr = NewMemoryTransport()
	}

	var srv *Server
	return forest.NewModule("microservice").
		Global().
		Providers(forest.Factory(func(c *forest.Container) (*Server, error) {
			if srv != nil {
				return srv, nil
			}
			sOpts := append([]ServerOption{WithContainer(c)}, opt.ServerOptions...)
			srv = NewServer(tr, sOpts...)
			if len(opt.Guards) > 0 {
				srv.UseGuards(opt.Guards...)
			}
			if len(opt.Interceptors) > 0 {
				srv.UseInterceptors(opt.Interceptors...)
			}
			return srv, nil
		})).
		OnInit(func(_ context.Context, c *forest.Container) error {
			s, err := forest.Resolve[*Server](c)
			if err != nil {
				return err
			}
			for _, raw := range opt.Handlers {
				h, err := instantiateHandler(c, raw)
				if err != nil {
					return err
				}
				h.Register(s)
			}
			return nil
		}).
		OnBootstrap(func(ctx context.Context, c *forest.Container) error {
			s, err := forest.Resolve[*Server](c)
			if err != nil {
				return err
			}
			return s.Start(ctx)
		}).
		OnDestroy(func(ctx context.Context, c *forest.Container) error {
			s, err := forest.Resolve[*Server](c)
			if err != nil || s == nil {
				return nil
			}
			return s.Close(ctx)
		})
}

// ClientRegistry stores multiple named microservice Clients for DI injection
// (NestJS ClientsModule.register([{ name: 'ORDERS_SERVICE', ... }]) style).
type ClientRegistry struct {
	mu      sync.RWMutex
	clients map[string]*Client
}

// NewClientRegistry creates a named registry of microservice Clients.
func NewClientRegistry() *ClientRegistry {
	return &ClientRegistry{clients: make(map[string]*Client)}
}

// Register adds a named client.
func (r *ClientRegistry) Register(name string, client *Client) {
	r.mu.Lock()
	r.clients[name] = client
	r.mu.Unlock()
}

// Get returns a named client.
func (r *ClientRegistry) Get(name string) (*Client, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.clients[name]
	return c, ok
}

// MustGet returns a named client or panics.
func (r *ClientRegistry) MustGet(name string) *Client {
	c, ok := r.Get(name)
	if !ok {
		panic(fmt.Sprintf("microservice: no client registered with name %q", name))
	}
	return c
}

// Close closes every registered client.
func (r *ClientRegistry) Close() error {
	r.mu.RLock()
	list := make([]*Client, 0, len(r.clients))
	for _, c := range r.clients {
		list = append(list, c)
	}
	r.mu.RUnlock()
	var firstErr error
	for _, c := range list {
		if err := c.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ClientModule registers a default *microservice.Client globally in Forest DI
// and closes it on graceful shutdown.
func ClientModule(client *Client) *forest.Module {
	return forest.NewModule("microservice_client").
		Global().
		Providers(forest.Value(client)).
		OnDestroy(func(_ context.Context, _ *forest.Container) error {
			if client != nil {
				return client.Close()
			}
			return nil
		})
}

// ClientsModule registers multiple named Clients via *ClientRegistry in Forest DI.
func ClientsModule(clients map[string]*Client) *forest.Module {
	reg := NewClientRegistry()
	for name, c := range clients {
		reg.Register(name, c)
	}
	return forest.NewModule("microservice_clients").
		Global().
		Providers(forest.Value(reg)).
		OnDestroy(func(_ context.Context, _ *forest.Container) error {
			return reg.Close()
		})
}

func instantiateHandler(c *forest.Container, raw any) (Handler, error) {
	if h, ok := raw.(Handler); ok {
		return h, nil
	}
	rv := reflect.ValueOf(raw)
	if !rv.IsValid() || rv.Kind() != reflect.Func {
		return nil, fmt.Errorf("microservice: handler %T must implement microservice.Handler or be a constructor", raw)
	}
	ft := rv.Type()
	args := make([]reflect.Value, ft.NumIn())
	for i := 0; i < ft.NumIn(); i++ {
		paramT := ft.In(i)
		if paramT == reflect.TypeOf((*forest.Container)(nil)) {
			args[i] = reflect.ValueOf(c)
			continue
		}
		st := reflect.StructOf([]reflect.StructField{{Name: "Dep", Type: paramT, Tag: `inject:""`}})
		holder := reflect.New(st)
		if err := c.Populate(holder.Interface()); err != nil {
			return nil, fmt.Errorf("microservice: wiring handler %v arg %d (%v): %w", ft, i, paramT, err)
		}
		args[i] = holder.Elem().Field(0)
	}
	outs := rv.Call(args)
	if len(outs) == 2 && !outs[1].IsNil() {
		return nil, outs[1].Interface().(error)
	}
	h, ok := outs[0].Interface().(Handler)
	if !ok {
		return nil, fmt.Errorf("microservice: handler constructor returned %T which does not implement microservice.Handler", outs[0].Interface())
	}
	return h, nil
}
