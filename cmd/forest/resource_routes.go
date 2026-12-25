package main

import (
	"go/ast"
	"strconv"
	"strings"
)

type resourceRoute struct {
	method, path string
	handler      ast.Expr
}

// A literal keyed handler set has a well-defined route per non-nil field.
// Skip computed sets rather than reporting routes that may not be registered.
func literalResourceRoutes(name string, args []ast.Expr) []resourceRoute {
	if !(name == "Resource" && len(args) == 3 || name == "TenantResource" && len(args) == 5) {
		return nil
	}
	path, ok := doctorLiteral(args[1])
	if !ok {
		return nil
	}
	set, ok := args[len(args)-1].(*ast.CompositeLit)
	if !ok {
		return nil
	}
	item := strings.TrimRight(path, "/") + "/:id"
	var routes []resourceRoute
	for _, elt := range set.Elts {
		field, ok := elt.(*ast.KeyValueExpr)
		if !ok || isNilIdent(field.Value) {
			continue
		}
		key, ok := field.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch key.Name {
		case "List":
			routes = append(routes, resourceRoute{"GET", path, field.Value})
		case "Get":
			routes = append(routes, resourceRoute{"GET", item, field.Value})
		case "Create":
			routes = append(routes, resourceRoute{"POST", path, field.Value})
		case "Update":
			routes = append(routes, resourceRoute{"PUT", item, field.Value})
		case "Delete":
			routes = append(routes, resourceRoute{"DELETE", item, field.Value})
		}
	}
	return routes
}

func forestImportAlias(file *ast.File) string {
	for _, imp := range file.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); path == frameworkPath {
			if imp.Name != nil {
				return imp.Name.Name
			}
			return "forest"
		}
	}
	return ""
}
