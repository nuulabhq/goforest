package mcp

import (
	"github.com/nuulabhq/goforest"
)

type mcpController struct {
	server *Server
	path   string
}

func (c *mcpController) Routes(r *forest.Router) {
	p := c.path
	if p == "" {
		p = "/mcp"
	}
	h := c.server.Handler(nil)
	r.GET(p, h).Summary("MCP Streamable HTTP endpoint").Tags("MCP")
	r.POST(p, h).Summary("MCP Streamable HTTP endpoint").Tags("MCP")
	r.DELETE(p, h).Summary("MCP Streamable HTTP session close").Tags("MCP")
}

// Module mounts a Forest MCP Server on the application at endpoint (defaults to "/mcp")
// and provides *mcp.Server in the DI container.
func Module(srv *Server, endpoint ...string) *forest.Module {
	if srv == nil {
		srv = NewServer("forest", "0.1.0", nil)
	}
	path := "/mcp"
	if len(endpoint) > 0 && endpoint[0] != "" {
		path = endpoint[0]
	}
	return forest.NewModule("mcp").
		Global().
		SkipGlobalPrefix().
		Providers(forest.Value(srv)).
		Controllers(&mcpController{server: srv, path: path})
}
