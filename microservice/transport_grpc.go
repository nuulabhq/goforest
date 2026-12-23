package microservice

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/encoding"
)

const (
	grpcServiceName = "forest.microservice.v1.Bus"
	grpcSendMethod  = "/" + grpcServiceName + "/Send"
	grpcEmitMethod  = "/" + grpcServiceName + "/Emit"
	grpcCodecName   = "forest_json"
)

// jsonCodec enables zero-codegen gRPC over real HTTP/2 using standard JSON envelopes.
type jsonCodec struct{}

func (jsonCodec) Marshal(v any) ([]byte, error)   { return json.Marshal(v) }
func (jsonCodec) Unmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
func (jsonCodec) Name() string                    { return grpcCodecName }

func init() {
	encoding.RegisterCodec(jsonCodec{})
}

type grpcBusService interface {
	Send(context.Context, *Envelope) (*Reply, error)
	Emit(context.Context, *Envelope) (*Reply, error)
}

type grpcBusServer struct {
	dispatch Dispatcher
}

func (g *grpcBusServer) Send(ctx context.Context, env *Envelope) (*Reply, error) {
	if env == nil {
		return &Reply{}, nil
	}
	rep := g.dispatch(ctx, *env)
	if rep == nil {
		return &Reply{ID: env.ID}, nil
	}
	return rep, nil
}

func (g *grpcBusServer) Emit(ctx context.Context, env *Envelope) (*Reply, error) {
	if env != nil {
		_ = g.dispatch(ctx, *env)
	}
	return &Reply{}, nil
}

func grpcSendHandler(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(Envelope)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(grpcBusService).Send(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: grpcSendMethod}
	handler := func(ctx context.Context, req any) (any, error) {
		return srv.(grpcBusService).Send(ctx, req.(*Envelope))
	}
	return interceptor(ctx, in, info, handler)
}

func grpcEmitHandler(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(Envelope)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(grpcBusService).Emit(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: grpcEmitMethod}
	handler := func(ctx context.Context, req any) (any, error) {
		return srv.(grpcBusService).Emit(ctx, req.(*Envelope))
	}
	return interceptor(ctx, in, info, handler)
}

var grpcBusServiceDesc = grpc.ServiceDesc{
	ServiceName: grpcServiceName,
	HandlerType: (*grpcBusService)(nil),
	Methods: []grpc.MethodDesc{
		{MethodName: "Send", Handler: grpcSendHandler},
		{MethodName: "Emit", Handler: grpcEmitHandler},
	},
	Streams:  []grpc.StreamDesc{},
	Metadata: "forest/microservice/v1/bus.proto",
}

/* ───────────────────────── gRPC Server Transport ───────────────────────── */

// GRPCServerTransport serves Forest microservice patterns over real HTTP/2 gRPC
// without requiring a separate protoc codegen pipeline.
type GRPCServerTransport struct {
	addr     string
	opts     []grpc.ServerOption
	mu       sync.Mutex
	ln       net.Listener
	grpcSrv  *grpc.Server
}

// NewGRPCServer creates a gRPC ServerTransport listening on addr (e.g. ":9090" or "127.0.0.1:0").
func NewGRPCServer(addr string, opts ...grpc.ServerOption) *GRPCServerTransport {
	return &GRPCServerTransport{addr: addr, opts: opts}
}

func (g *GRPCServerTransport) Name() string { return "grpc" }

// Addr returns the bound listen address (useful with ":0").
func (g *GRPCServerTransport) Addr() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ln != nil {
		return g.ln.Addr().String()
	}
	return g.addr
}

func (g *GRPCServerTransport) Serve(_ context.Context, dispatch Dispatcher) error {
	ln, err := net.Listen("tcp", g.addr)
	if err != nil {
		return fmt.Errorf("microservice/grpc: listen %s: %w", g.addr, err)
	}
	srv := grpc.NewServer(g.opts...)
	srv.RegisterService(&grpcBusServiceDesc, &grpcBusServer{dispatch: dispatch})

	g.mu.Lock()
	g.ln = ln
	g.grpcSrv = srv
	g.mu.Unlock()

	go func() { _ = srv.Serve(ln) }()
	return nil
}

func (g *GRPCServerTransport) Close(ctx context.Context) error {
	g.mu.Lock()
	srv := g.grpcSrv
	g.grpcSrv = nil
	g.mu.Unlock()

	if srv == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		srv.GracefulStop()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		srv.Stop()
		return ctx.Err()
	}
}

/* ───────────────────────── gRPC Client Transport ───────────────────────── */

// GRPCClientTransport connects to a remote GRPCServerTransport over HTTP/2 gRPC.
type GRPCClientTransport struct {
	conn *grpc.ClientConn
}

// NewGRPCClient dials a Forest gRPC microservice server at target (e.g. "127.0.0.1:9090").
// Defaults to insecure transport credentials unless custom DialOptions are supplied.
func NewGRPCClient(target string, opts ...grpc.DialOption) (*GRPCClientTransport, error) {
	dialOpts := []grpc.DialOption{
		grpc.WithDefaultCallOptions(grpc.CallContentSubtype(grpcCodecName)),
	}
	if len(opts) == 0 {
		dialOpts = append(dialOpts, grpc.WithTransportCredentials(insecure.NewCredentials()))
	} else {
		dialOpts = append(dialOpts, opts...)
	}
	conn, err := grpc.NewClient(target, dialOpts...)
	if err != nil {
		return nil, fmt.Errorf("microservice/grpc: dial %s: %w", target, err)
	}
	return &GRPCClientTransport{conn: conn}, nil
}

func (c *GRPCClientTransport) Name() string { return "grpc" }

func (c *GRPCClientTransport) Send(ctx context.Context, env Envelope) (*Reply, error) {
	out := new(Reply)
	if err := c.conn.Invoke(ctx, grpcSendMethod, &env, out, grpc.CallContentSubtype(grpcCodecName)); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *GRPCClientTransport) Emit(ctx context.Context, env Envelope) error {
	out := new(Reply)
	return c.conn.Invoke(ctx, grpcEmitMethod, &env, out, grpc.CallContentSubtype(grpcCodecName))
}

func (c *GRPCClientTransport) Close() error {
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}
