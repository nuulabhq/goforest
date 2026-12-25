package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"strconv"
	"strings"
)

func doctorLiteral(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil && len(s) < 1024
}

func joinDoctorPath(a, b string) string {
	return "/" + strings.Trim(strings.TrimRight(a, "/")+"/"+strings.TrimLeft(b, "/"), "/")
}

func doctorVersions(args []ast.Expr) (string, bool) {
	var versions []string
	for _, arg := range args {
		v, ok := doctorLiteral(arg)
		if !ok {
			return "", false
		}
		if v = strings.TrimSpace(v); v != "" {
			versions = append(versions, v)
		}
	}
	return strings.Join(versions, ","), true
}

// Like the Forest router, use one slot for a parameter segment regardless of
// its name. Never print path literals from a project in an agent response.
func doctorRouteKey(route string) string {
	parts := strings.Split(strings.Trim(route, "/"), "/")
	for i, part := range parts {
		if strings.HasPrefix(part, "*") {
			parts[i] = "*"
			parts = parts[:i+1]
			break
		}
		if len(part) > 1 && part[0] == ':' || len(part) > 2 && part[0] == '{' && part[len(part)-1] == '}' {
			parts[i] = ":"
		}
	}
	return strings.Join(parts, "/")
}

func (s *doctorScan) checkRoutes(root *doctorFile, call *ast.CallExpr, active []doctorFunction) {
	global := ""
	for _, opt := range call.Args[1:] {
		if c, ok := opt.(*ast.CallExpr); ok && root.symbol(c.Fun) == frameworkPath+".WithGlobalPrefix" && len(c.Args) == 1 {
			var literal bool
			global, literal = doctorLiteral(c.Args[0])
			if !literal {
				return
			}
		}
	}
	seen := map[string]token.Position{}
	for _, fn := range active {
		prefix, skip, known := "", false, true
		var controllers []ast.Expr
		ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := c.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch sel.Sel.Name {
			case "SkipGlobalPrefix":
				skip = true
			case "Prefix":
				if len(c.Args) == 1 {
					prefix, known = doctorLiteral(c.Args[0])
				}
			case "Controllers":
				controllers = append(controllers, c.Args...)
			}
			return true
		})
		if !known {
			continue
		}
		if !skip {
			prefix = joinDoctorPath(global, prefix)
		}
		for _, arg := range controllers {
			var typ string
			if c, ok := s.constructor(fn.file, arg); ok {
				typ = c.result()
			} else {
				typ = s.valueType(fn, arg)
			}
			typ = strings.TrimPrefix(typ, "*")
			routes, ok := s.functions[typ+".Routes"]
			if !ok {
				continue
			}
			base := prefix
			if pref, ok := s.functions[typ+".Prefix"]; ok {
				if len(pref.decl.Body.List) != 1 {
					continue
				}
				ret, ok := pref.decl.Body.List[0].(*ast.ReturnStmt)
				if !ok || len(ret.Results) != 1 {
					continue
				}
				val, ok := doctorLiteral(ret.Results[0])
				if !ok {
					continue
				}
				base = joinDoctorPath(base, val)
			}
			s.scanRoutes(routes, base, seen)
		}
	}
	for _, f := range s.files {
		if f.pkg != s.project.Module {
			continue
		}
		for _, d := range f.tree.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil && fn.Recv == nil {
				s.scanRoutes(doctorFunction{f, fn}, global, seen)
			}
		}
	}
}

type doctorRouter struct{ prefix, version string }

// Limit collision checks to unconditional literal routes on known routers.
// Dynamic paths, conditional branches and unresolvable versions are skipped.
func (s *doctorScan) scanRoutes(fn doctorFunction, base string, seen map[string]token.Position) {
	routers := map[string]doctorRouter{}
	for _, p := range fn.decl.Type.Params.List {
		if fn.file.symbol(p.Type) == "*"+frameworkPath+".Router" && fn.decl.Recv != nil {
			for _, id := range p.Names {
				routers[id.Name] = doctorRouter{prefix: base}
			}
		}
	}
	s.scanRouterBody(fn, base, seen, routers, true)
}

func (s *doctorScan) scanRouterBody(fn doctorFunction, base string, seen map[string]token.Position, routers map[string]doctorRouter, followHelpers bool) {
	var resolve func(ast.Expr) (doctorRouter, bool)
	resolve = func(expr ast.Expr) (doctorRouter, bool) {
		if id, ok := expr.(*ast.Ident); ok {
			r, found := routers[id.Name]
			return r, found
		}
		c, ok := expr.(*ast.CallExpr)
		if !ok {
			return doctorRouter{}, false
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok {
			return doctorRouter{}, false
		}
		if sel.Sel.Name == "Router" && len(c.Args) == 0 {
			return doctorRouter{prefix: base}, true
		}
		r, ok := resolve(sel.X)
		if !ok {
			return doctorRouter{}, false
		}
		switch sel.Sel.Name {
		case "Group":
			if len(c.Args) == 0 {
				return doctorRouter{}, false
			}
			v, known := doctorLiteral(c.Args[0])
			if !known {
				return doctorRouter{}, false
			}
			r.prefix = joinDoctorPath(r.prefix, v)
		case "Use", "Guards", "Pipes", "Interceptors", "Filters", "Tags":
			// These fluent methods preserve the group's path and version.
		case "Version":
			r.version, ok = doctorVersions(c.Args)
		default:
			return doctorRouter{}, false
		}
		return r, ok
	}
	record := func(r doctorRouter, method, route string, node ast.Node) {
		pos := s.position(node)
		key := method + " " + doctorRouteKey(joinDoctorPath(r.prefix, route)) + " " + r.version
		if prev, exists := seen[key]; exists && prev != pos {
			s.report.add("warning", "route.collision", pos.Filename, pos.Line, "Two route declarations resolve to the same handler slot.", fmt.Sprintf("%s matches the route at %s:%d with the same version.", method, prev.Filename, prev.Line), "Change the path or version, or remove the duplicate registration.", "forest routes")
		}
		seen[key] = pos
	}
	for _, stmt := range fn.decl.Body.List {
		var expr ast.Expr
		switch x := stmt.(type) {
		case *ast.AssignStmt:
			if len(x.Lhs) != 1 || len(x.Rhs) != 1 {
				continue
			}
			if id, ok := x.Lhs[0].(*ast.Ident); ok {
				if r, ok := resolve(x.Rhs[0]); ok {
					routers[id.Name] = r
				} else {
					delete(routers, id.Name)
				}
			}
			expr = x.Rhs[0]
		case *ast.ExprStmt:
			expr = x.X
		default:
			continue
		}
		// Follow one direct call to a typed registration helper. Preserve its
		// actual group and version rather than assuming every helper is mounted.
		if c, ok := expr.(*ast.CallExpr); ok && followHelpers {
			helper, found := s.functions[fn.file.symbol(c.Fun)]
			if found && helper.decl.Recv == nil && helper.decl.Type.Params.NumFields() == len(c.Args) {
				args := map[string]doctorRouter{}
				i := 0
				for _, param := range helper.decl.Type.Params.List {
					if helper.file.symbol(param.Type) == "*"+frameworkPath+".Router" {
						for j, name := range param.Names {
							if r, ok := resolve(c.Args[i+j]); ok {
								args[name.Name] = r
							}
						}
					}
					i += max(1, len(param.Names))
				}
				if len(args) > 0 {
					s.scanRouterBody(helper, base, seen, args, false)
				}
			}
		}
		var version string
		setVersion := false
		for {
			c, ok := expr.(*ast.CallExpr)
			if !ok {
				break
			}
			sel, ok := c.Fun.(*ast.SelectorExpr)
			if !ok {
				break
			}
			expr = sel.X
			method := sel.Sel.Name
			args := c.Args
			if method == "Add" && len(args) == 3 {
				if verb, known := doctorLiteral(args[0]); known {
					method, args = strings.ToUpper(verb), args[1:]
				}
			}
			switch method {
			case "Resource", "TenantResource":
				if fn.file.symbol(c.Fun) == frameworkPath+"."+method && len(args) > 0 {
					if r, known := resolve(args[0]); known {
						for _, entry := range literalResourceRoutes(method, args) {
							record(r, entry.method, entry.path, entry.handler)
						}
					}
				}
				continue
			case "Version", "Versions":
				version, ok = doctorVersions(args)
				if !ok {
					if id, isID := sel.X.(*ast.Ident); isID {
						delete(routers, id.Name)
					}
					expr = nil
					continue
				}
				setVersion = true
				if id, ok := sel.X.(*ast.Ident); ok {
					if r, exists := routers[id.Name]; exists {
						r.version = version
						routers[id.Name] = r
					}
				}
				continue
			case "GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS":
			default:
				continue
			}
			r, ok := resolve(sel.X)
			if !ok || len(args) != 2 {
				break
			}
			v, ok := doctorLiteral(args[0])
			if !ok {
				break
			}
			if setVersion {
				r.version = version
			}
			record(r, method, v, c)
			break
		}
	}
}
