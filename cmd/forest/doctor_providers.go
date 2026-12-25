package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"strings"
)

// Model only constructors that can be resolved to a declaration in this
// project. Forest registers providers across all active modules before
// constructing controllers. Missing external package types are not evidence
// of a wiring error because a third-party module can provide them.
type doctorConstructor struct {
	file *doctorFile
	fn   *ast.FuncType
	name string
}

func (s *doctorScan) constructor(f *doctorFile, expr ast.Expr) (doctorConstructor, bool) {
	if literal, ok := expr.(*ast.FuncLit); ok {
		return doctorConstructor{f, literal.Type, "inline constructor"}, true
	}
	if fn, ok := s.functions[f.symbol(expr)]; ok {
		return doctorConstructor{fn.file, fn.decl.Type, fn.decl.Name.Name}, true
	}
	return doctorConstructor{}, false
}

func (c doctorConstructor) result() string {
	if c.fn.Results.NumFields() < 1 {
		return ""
	}
	return c.file.symbol(c.fn.Results.List[0].Type)
}

func (s *doctorScan) valueType(fn doctorFunction, expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.CompositeLit:
		return fn.file.symbol(x.Type)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			if v := s.valueType(fn, x.X); v != "" {
				return "*" + v
			}
		}
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "new" && len(x.Args) == 1 {
			return "*" + fn.file.symbol(x.Args[0])
		}
		if c, ok := s.constructor(fn.file, x.Fun); ok {
			return c.result()
		}
	case *ast.Ident:
		for _, field := range fn.decl.Type.Params.List {
			for _, name := range field.Names {
				if x.Name == name.Name {
					return fn.file.symbol(field.Type)
				}
			}
		}
	}
	return ""
}

func (s *doctorScan) checkProviders(active []doctorFunction, uncertain bool) {
	provided := map[string]bool{}
	var constructors []doctorConstructor
	type dependency struct {
		name, key string
		at        ast.Node
	}
	var required []dependency
	collect := func(fn doctorFunction, expr ast.Expr) {
		c, ok := expr.(*ast.CallExpr)
		if !ok {
			uncertain = true
			return
		}
		f := fn.file
		var generic ast.Expr
		switch x := c.Fun.(type) {
		case *ast.IndexExpr:
			generic = x.Index
		case *ast.IndexListExpr:
			generic = x.Indices[0]
		}
		var typ string
		switch f.symbol(c.Fun) {
		case frameworkPath + ".Provider", frameworkPath + ".ScopedProvider", frameworkPath + ".TransientProvider":
			if len(c.Args) == 1 {
				if ctor, ok := s.constructor(f, c.Args[0]); ok {
					constructors = append(constructors, ctor)
					typ = ctor.result()
				} else {
					typ = s.valueType(fn, c.Args[0])
				}
			}
		case frameworkPath + ".Value":
			if generic != nil {
				typ = f.symbol(generic)
			} else if len(c.Args) == 1 {
				typ = s.valueType(fn, c.Args[0])
			}
		case frameworkPath + ".Bind", frameworkPath + ".Factory", frameworkPath + ".ScopedFactory", frameworkPath + ".TransientFactory":
			if args, ok := c.Fun.(*ast.IndexListExpr); ok && f.symbol(c.Fun) == frameworkPath+".Bind" && len(args.Indices) == 2 {
				// Bind aliases an existing provider. It never constructs Impl.
				impl := args.Indices[1]
				required = append(required, dependency{"forest.Bind", f.symbol(impl), impl})
			}
			if generic != nil {
				typ = f.symbol(generic)
			} else if len(c.Args) == 1 {
				if ctor, ok := s.constructor(f, c.Args[0]); ok {
					typ = ctor.result()
				}
			}
		}
		if typ != "" {
			provided[typ] = true
		} else {
			uncertain = true
		}
	}
	for _, fn := range active {
		ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch sel.Sel.Name {
			case "Providers":
				for _, arg := range call.Args {
					collect(fn, arg)
				}
			case "Controllers":
				for _, arg := range call.Args {
					if c, ok := s.constructor(fn.file, arg); ok {
						constructors = append(constructors, c)
					}
				}
			}
			return true
		})
	}
	for _, f := range s.files {
		if f.pkg != s.project.Module {
			continue
		}
		for _, decl := range f.tree.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Register" {
						if inner, ok := sel.X.(*ast.CallExpr); ok {
							if container, ok := inner.Fun.(*ast.SelectorExpr); ok && container.Sel.Name == "Container" {
								for _, arg := range call.Args {
									collect(doctorFunction{f, fn}, arg)
								}
							}
						}
					}
				}
				return true
			})
		}
	}
	checked := map[token.Pos]bool{}
	for _, c := range constructors {
		if checked[c.fn.Pos()] {
			continue
		}
		checked[c.fn.Pos()] = true
		if !c.validResults() {
			pos := s.position(c.fn)
			s.report.add("error", "provider.signature", pos.Filename, pos.Line, "Invalid constructor result.", "Forest requires a value and an optional error.", "Return T or (T, error) from the registered constructor.", "go test ./...")
			continue
		}
		for _, arg := range c.fn.Params.List {
			required = append(required, dependency{c.name, c.file.symbol(arg.Type), arg})
		}
	}
	for _, dep := range required {
		plain := strings.TrimLeft(dep.key, "*")
		if provided[dep.key] || !s.types[plain] {
			continue
		}
		dot := strings.LastIndex(plain, ".")
		pkg, name := plain[:dot], plain[dot+1:]
		label := strings.TrimSuffix(dep.key, plain) + path.Base(pkg) + "." + name
		reason := fmt.Sprintf("%.128s requires %.256s.", dep.name, label)
		if provided[plain] || provided["*"+plain] {
			reason += " The registered pointer level differs."
		}
		level := "error"
		if uncertain {
			level = "warning"
		}
		pos := s.position(dep.at)
		s.report.add(level, "provider.missing", pos.Filename, pos.Line, "No matching local provider was found.", reason, "Register a provider returning the exact parameter type or verify dynamic bindings.", "go test ./...")
	}
}

// Named types can implement error. Leave their method sets to the compiler
// and reject only an obviously incompatible predeclared second result.
func (c doctorConstructor) validResults() bool {
	switch c.fn.Results.NumFields() {
	case 1:
		return true
	case 2:
		list := c.fn.Results.List
		id, ok := list[len(list)-1].Type.(*ast.Ident)
		return !ok || id.Name == "error" || types.Universe.Lookup(id.Name) == nil
	default:
		return false
	}
}
