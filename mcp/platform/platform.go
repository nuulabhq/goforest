// Package platform assembles Forest's MCP stack in one call:
//
//	tool hub ── providers: forest (REST API), custom (user-defined tools),
//	            local Forest registries, and any number of upstream MCP servers
//	code mode ── sandboxed JavaScript over the hub
//	MCP server ── gateway (search / describe / call_tools / run_code) or direct
//
// Both `forest mcp serve` (stdio) and the Forest HTTP server (/mcp, /api/tools,
// /api/mcp) use it, so every surface sees the same tools.
package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/mcp/codemode"
	"github.com/nuulabhq/goforest/mcp/customtools"
	"github.com/nuulabhq/goforest/mcp/foresttools"
	"github.com/nuulabhq/goforest/mcp/toolhub"
	"github.com/nuulabhq/goforest/tools"
)

// Mode selects how tools are presented to MCP clients.
type Mode string

const (
	// ModeGateway exposes search_tools, describe_tools, call_tools (and
	// run_code). Best for large catalogs: constant schema cost, parallel calls.
	ModeGateway Mode = "gateway"
	// ModeDirect exposes every hub tool as its own MCP tool.
	ModeDirect Mode = "direct"
)

// Config describes the stack.
type Config struct {
	// Forest configures the "forest" provider (the platform's REST API). Leave
	// BaseURL empty and set Disabled to omit it.
	Forest          foresttools.Config
	DisableForest   bool
	Registries      map[string]*tools.Registry // extra providers from Forest registries
	Upstreams       []mcp.ServerConfig         // MCP servers to aggregate at startup
	UpstreamsFile   string                     // persist upstreams added at runtime (e.g. ".forest/mcp.json")
	CustomTools     *customtools.Store         // nil disables custom tools
	CustomOptions   customtools.Options
	Mode            Mode // default ModeGateway
	DisableCode     bool // disable run_code and script tools
	ManageTools     bool // add MCP tools for creating/updating/deleting custom tools
	AllowScriptMgmt bool // let models create script tools (requires ManageTools)
	// ConnectInBackground connects upstreams asynchronously so a slow or dead
	// server can't delay startup; failures go to OnUpstreamError.
	ConnectInBackground bool
	OnUpstreamError     func(name string, err error)
	Limits              toolhub.Limits
	CodeOptions         codemode.Options
	Name, Version       string
}

// Platform is a running stack.
type Platform struct {
	Hub     *toolhub.Hub
	Runtime *codemode.Runtime // nil when code mode is disabled
	Custom  *customtools.Provider

	cfg       Config
	mu        sync.Mutex
	upstreams map[string]*mcp.Client
}

// New builds the hub and connects configured upstreams. Upstream connection
// failures are returned joined but don't stop the stack from starting.
func New(ctx context.Context, cfg Config) (*Platform, error) {
	if cfg.Mode == "" {
		cfg.Mode = ModeGateway
	}
	p := &Platform{Hub: toolhub.New(toolhub.WithLimits(cfg.Limits)), cfg: cfg, upstreams: map[string]*mcp.Client{}}

	if !cfg.DisableForest {
		if err := p.Hub.Add(foresttools.New(cfg.Forest)); err != nil {
			return nil, err
		}
	}
	names := make([]string, 0, len(cfg.Registries))
	for n := range cfg.Registries {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := p.Hub.Add(toolhub.RegistryProvider(n, cfg.Registries[n])); err != nil {
			return nil, err
		}
	}
	if !cfg.DisableCode {
		p.Runtime = codemode.New(p.Hub, cfg.CodeOptions)
	}
	if cfg.CustomTools != nil {
		p.Custom = customtools.NewProvider(cfg.CustomTools, cfg.CustomOptions)
		if p.Runtime != nil {
			p.Custom.SetScriptRunner(p.Runtime)
		}
		if err := p.Hub.Add(p.Custom); err != nil {
			return nil, err
		}
	}

	upstreams := append([]mcp.ServerConfig(nil), cfg.Upstreams...)
	if cfg.UpstreamsFile != "" {
		saved, err := loadUpstreams(cfg.UpstreamsFile)
		if err != nil {
			return nil, err
		}
		upstreams = append(upstreams, saved...)
	}
	if cfg.ConnectInBackground {
		go func() {
			for _, u := range upstreams {
				if err := p.connect(context.WithoutCancel(ctx), u); err != nil && cfg.OnUpstreamError != nil {
					cfg.OnUpstreamError(u.Name, err)
				}
			}
		}()
		return p, nil
	}
	var errs []error
	for _, u := range upstreams {
		if err := p.connect(ctx, u); err != nil {
			errs = append(errs, err)
			if cfg.OnUpstreamError != nil {
				cfg.OnUpstreamError(u.Name, err)
			}
		}
	}
	return p, errors.Join(errs...)
}

// Runner returns the code-mode runner, or nil when disabled.
func (p *Platform) Runner() toolhub.Runner {
	if p.Runtime == nil {
		return nil
	}
	return p.Runtime
}

// NewMCPServer builds an MCP server over the hub in the configured mode.
func (p *Platform) NewMCPServer(ctx context.Context) (*mcp.Server, error) {
	name, version := p.cfg.Name, p.cfg.Version
	if name == "" {
		name = "forest"
	}
	var s *mcp.Server
	switch p.cfg.Mode {
	case ModeDirect:
		s = mcp.NewServer(name, version, &mcp.ServerOptions{Instructions: "Forest platform tools. Tool names are <source>.<tool>."})
		if err := s.AddHubTools(ctx, p.Hub); err != nil {
			return nil, err
		}
	case ModeGateway:
		s = mcp.NewGatewayServer(p.Hub, p.Runner(), &mcp.GatewayOptions{Name: name, Version: version,
			ExtraInstructions: "Sources: " + fmt.Sprint(p.Hub.Providers()) + ". The forest source controls this Forest server (agents, AI, workflows, queues, connectors, workspace)."})
	default:
		return nil, fmt.Errorf("platform: unknown mode %q", p.cfg.Mode)
	}
	if p.Custom != nil && p.cfg.ManageTools {
		customtools.AddManagementTools(s, p.Custom, customtools.ManagementOptions{
			AllowScripts: p.cfg.AllowScriptMgmt && p.Runtime != nil,
		})
	}
	return s, nil
}

/* ───────────────────────── upstream MCP servers ───────────────────────── */

// UpstreamStatus describes a connected upstream server.
type UpstreamStatus struct {
	Config    mcp.ServerConfig `json:"config"`
	Connected bool             `json:"connected"`
	Server    string           `json:"server,omitempty"`
	Tools     int              `json:"tools"`
	Error     string           `json:"error,omitempty"`
}

// Upstreams lists connected upstream servers (secrets redacted).
func (p *Platform) Upstreams(ctx context.Context) []UpstreamStatus {
	p.mu.Lock()
	clients := make([]*mcp.Client, 0, len(p.upstreams))
	for _, c := range p.upstreams {
		clients = append(clients, c)
	}
	p.mu.Unlock()
	sort.Slice(clients, func(i, j int) bool { return clients[i].Name() < clients[j].Name() })
	out := make([]UpstreamStatus, 0, len(clients))
	for _, c := range clients {
		st := UpstreamStatus{Config: c.Config().Redacted(), Connected: true}
		if info := c.ServerInfo(); info != nil {
			st.Server = info.Name + " " + info.Version
		}
		if list, err := c.ListTools(ctx, false); err != nil {
			st.Error = err.Error()
		} else {
			st.Tools = len(list)
		}
		out = append(out, st)
	}
	return out
}

// AddUpstream connects an MCP server, adds its tools to the hub and persists
// it when an UpstreamsFile is configured.
func (p *Platform) AddUpstream(ctx context.Context, cfg mcp.ServerConfig) error {
	if err := p.connect(ctx, cfg); err != nil {
		return err
	}
	if err := p.saveUpstreams(); err != nil {
		p.RemoveUpstream(cfg.Name)
		return err
	}
	return nil
}

// RemoveUpstream disconnects an MCP server and removes its tools.
func (p *Platform) RemoveUpstream(name string) bool {
	p.mu.Lock()
	c, ok := p.upstreams[name]
	delete(p.upstreams, name)
	p.mu.Unlock()
	if !ok {
		return false
	}
	p.Hub.Remove(name)
	_ = c.Close()
	_ = p.saveUpstreams()
	return true
}

func (p *Platform) connect(ctx context.Context, cfg mcp.ServerConfig) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	p.mu.Lock()
	_, exists := p.upstreams[cfg.Name]
	p.mu.Unlock()
	if exists || contains(p.Hub.Providers(), cfg.Name) {
		return fmt.Errorf("platform: a tool source named %q already exists", cfg.Name)
	}
	c, err := mcp.Connect(ctx, cfg)
	if err != nil {
		return err
	}
	if err := p.Hub.Add(c.Provider()); err != nil {
		_ = c.Close()
		return err
	}
	p.mu.Lock()
	p.upstreams[cfg.Name] = c
	p.mu.Unlock()
	return nil
}

// Close disconnects every upstream server.
func (p *Platform) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var errs []error
	for name, c := range p.upstreams {
		errs = append(errs, c.Close())
		delete(p.upstreams, name)
	}
	return errors.Join(errs...)
}

func (p *Platform) saveUpstreams() error {
	if p.cfg.UpstreamsFile == "" {
		return nil
	}
	p.mu.Lock()
	configs := make([]mcp.ServerConfig, 0, len(p.upstreams))
	static := map[string]bool{}
	for _, u := range p.cfg.Upstreams {
		static[u.Name] = true
	}
	for name, c := range p.upstreams {
		if !static[name] { // configured in code: don't duplicate into the file
			configs = append(configs, c.Config())
		}
	}
	p.mu.Unlock()
	sort.Slice(configs, func(i, j int) bool { return configs[i].Name < configs[j].Name })
	data, err := json.MarshalIndent(map[string]any{"servers": configs}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p.cfg.UpstreamsFile), 0o755); err != nil {
		return err
	}
	tmp := p.cfg.UpstreamsFile + ".tmp"
	// 0600: configs may hold API keys in env/headers.
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.cfg.UpstreamsFile)
}

func loadUpstreams(path string) ([]mcp.ServerConfig, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Accept both {"servers": [...]} and the Claude-style {"mcpServers": {"name": {...}}}.
	var file struct {
		Servers    []mcp.ServerConfig          `json:"servers"`
		MCPServers map[string]mcp.ServerConfig `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("platform: %s is corrupt: %w", path, err)
	}
	out := file.Servers
	for name, c := range file.MCPServers {
		c.Name = name
		out = append(out, c)
	}
	return out, nil
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
