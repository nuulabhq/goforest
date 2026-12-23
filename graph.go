package forest

import "time"

// AppGraph describes the live module, provider, controller, and route topology
// of a Forest application (NestJS Devtools graph equivalent).
type AppGraph struct {
	App       string           `json:"app"`
	Version   string           `json:"version"`
	UptimeSec int              `json:"uptime_seconds"`
	Modules   []ModuleNode     `json:"modules"`
	Routes    []RouteGraphNode `json:"routes"`
}

// ModuleNode represents a single Module in the dependency graph.
type ModuleNode struct {
	Name         string   `json:"name"`
	Global       bool     `json:"global"`
	Prefix       string   `json:"prefix,omitempty"`
	Imports      []string `json:"imports,omitempty"`
	Providers    []string `json:"providers,omitempty"`
	Controllers  int      `json:"controllers"`
	Middleware   int      `json:"middleware"`
	Guards       int      `json:"guards"`
	Interceptors int      `json:"interceptors"`
}

// RouteGraphNode represents a registered HTTP route in the AppGraph.
type RouteGraphNode struct {
	Method         string   `json:"method"`
	Path           string   `json:"path"`
	Version        string   `json:"version,omitempty"`
	Module         string   `json:"module,omitempty"`
	Summary        string   `json:"summary,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	Guards         int      `json:"guards"`
	HasRequestDTO  bool     `json:"has_request_dto"`
	HasResponseDTO bool     `json:"has_response_dto"`
	Deprecated     bool     `json:"deprecated,omitempty"`
}

// Graph returns the live module/DI/route introspection graph of the application.
func (a *App) Graph() *AppGraph {
	g := &AppGraph{
		App:     a.name,
		Version: a.version,
	}
	if !a.startedAt.IsZero() {
		g.UptimeSec = int(time.Since(a.startedAt).Seconds())
	}

	g.Modules = make([]ModuleNode, 0, len(a.orderedMods))
	for _, m := range a.orderedMods {
		imports := make([]string, 0, len(m.imports))
		for _, imp := range m.imports {
			if imp != nil {
				imports = append(imports, imp.name)
			}
		}
		providers := make([]string, 0, len(m.providers))
		for _, p := range m.providers {
			if p.provides != nil {
				providers = append(providers, p.provides.String())
			}
		}
		g.Modules = append(g.Modules, ModuleNode{
			Name:         m.name,
			Global:       m.global,
			Prefix:       m.prefix,
			Imports:      imports,
			Providers:    providers,
			Controllers:  len(m.controllers),
			Middleware:   len(m.pipeline.middleware),
			Guards:       len(m.pipeline.guards),
			Interceptors: len(m.pipeline.interceptors),
		})
	}

	g.Routes = make([]RouteGraphNode, 0, len(a.tree.routes))
	for _, e := range a.tree.routes {
		info := e.info
		g.Routes = append(g.Routes, RouteGraphNode{
			Method:         info.Method,
			Path:           info.Path,
			Version:        info.Version,
			Module:         info.Module,
			Summary:        info.Summary,
			Tags:           info.Tags,
			Guards:         info.GuardCount,
			HasRequestDTO:  info.ReqType != nil,
			HasResponseDTO: info.ResType != nil,
			Deprecated:     info.Deprecated,
		})
	}
	return g
}
