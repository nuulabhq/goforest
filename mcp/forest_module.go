package mcp

import (
	"github.com/nuulabhq/goforest"
)

// ModuleOptions configures mcp.ModuleWithOptions for full Forest HTTP, OAuth 2.1,
// Origin/Host protection, and Guard/Interceptor integration.
type ModuleOptions struct {
	// Server is the MCP server to mount. If nil, a default server is created.
	Server *Server
	// Path is the Streamable HTTP endpoint path (defaults to "/mcp").
	Path string
	// HTTP configures Streamable HTTP options (OAuth 2.1, BearerToken, Stateless,
	// JSONResponse, AllowedOrigins, AllowedHosts).
	HTTP *HTTPOptions
	// Guards are Forest HTTP guards applied to the MCP transport routes.
	Guards []forest.Guard
	// Interceptors are Forest HTTP interceptors applied to the MCP transport routes.
	Interceptors []forest.Interceptor
}

type mcpController struct {
	server       *Server
	path         string
	httpOpts     *HTTPOptions
	guards       []forest.Guard
	interceptors []forest.Interceptor
}

func (c *mcpController) Routes(r *forest.Router) {
	p := c.path
	if p == "" {
		p = "/mcp"
	}
	opts := HTTPOptions{Endpoint: p}
	if c.httpOpts != nil {
		opts = *c.httpOpts
		if opts.Endpoint == "" {
			opts.Endpoint = p
		}
	}

	h := c.server.Handler(&opts)
	for _, route := range []*forest.RouteBuilder{
		r.GET(p, h).Summary("MCP Streamable HTTP endpoint").Tags("MCP"),
		r.POST(p, h).Summary("MCP Streamable HTTP endpoint").Tags("MCP"),
		r.DELETE(p, h).Summary("MCP Streamable HTTP session close").Tags("MCP"),
	} {
		if len(c.guards) > 0 {
			route.Guards(c.guards...)
		}
		if len(c.interceptors) > 0 {
			route.Interceptors(c.interceptors...)
		}
	}

	if opts.OAuth != nil {
		metaHandler := ProtectedResourceMetadataHandler(*opts.OAuth)
		metaPath := MetadataPath(p)
		r.GET(metaPath, metaHandler).Summary("OAuth 2.1 Protected Resource Metadata (RFC 9728)").Tags("MCP")
		if metaPath != "/.well-known/oauth-protected-resource" {
			r.GET("/.well-known/oauth-protected-resource", metaHandler).Summary("OAuth 2.1 Protected Resource Metadata (RFC 9728)").Tags("MCP")
		}
	}
}

// Module mounts a Forest MCP Server on the application at endpoint (defaults to "/mcp")
// and provides *mcp.Server in the DI container.
func Module(srv *Server, endpoint ...string) *forest.Module {
	path := "/mcp"
	if len(endpoint) > 0 && endpoint[0] != "" {
		path = endpoint[0]
	}
	return ModuleWithOptions(ModuleOptions{
		Server: srv,
		Path:   path,
	})
}

// ModuleWithOptions mounts a Forest MCP Server with full OAuth 2.1 Protected Resource
// Metadata, Origin/Host checks, Streamable HTTP options, and Forest Guards/Interceptors.
func ModuleWithOptions(opts ModuleOptions) *forest.Module {
	srv := opts.Server
	if srv == nil {
		srv = NewServer("forest", "0.1.0", nil)
	}
	path := opts.Path
	if path == "" {
		path = "/mcp"
	}
	return forest.NewModule("mcp").
		Global().
		SkipGlobalPrefix().
		Providers(forest.Value(srv)).
		Controllers(&mcpController{
			server:       srv,
			path:         path,
			httpOpts:     opts.HTTP,
			guards:       opts.Guards,
			interceptors: opts.Interceptors,
		})
}
