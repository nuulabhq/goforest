package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Register modules only when the application has one unambiguous Forest root
// with an inline module list. Custom bootstrap code stays under the user's control.
func registerModule(dir, pkg string) error {
	mod, err := os.ReadFile("go.mod")
	if err != nil {
		return fmt.Errorf("run from the application root to auto-register")
	}
	path, err := filepath.Abs(filepath.Join(dir, pkg))
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(cwd, path)
	if err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("cannot resolve the module import under this project")
	}
	info, err := os.Lstat("main.go")
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("expected main.go at the application root")
	}
	src, err := os.ReadFile("main.go")
	if err != nil {
		return err
	}
	formatted, err := registrationEdit(mod, src, rel, pkg)
	if err != nil || formatted == nil {
		return err
	}
	tmp, err := os.CreateTemp(".", ".forest-main-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err = tmp.Chmod(info.Mode().Perm()); err == nil {
		_, err = tmp.Write(formatted)
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	current, err := os.ReadFile("main.go")
	if err != nil || !bytes.Equal(current, src) {
		return fmt.Errorf("main.go changed during generation")
	}
	return os.Rename(tmp.Name(), "main.go")
}

// registrationEdit computes the exact edit for both preview and apply. An
// already registered module returns a nil edit. No filesystem operations here.
func registrationEdit(mod, src []byte, rel, pkg string) ([]byte, error) {
	module := ""
	for _, line := range strings.Split(string(mod), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "module" {
			module = strings.Trim(fields[1], "\"")
			break
		}
	}
	if module == "" || !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("cannot resolve the module import under this project")
	}
	importPath := module + "/" + filepath.ToSlash(rel)
	if err := checkModulePath(importPath); err != nil {
		return nil, err
	}
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, "main.go", src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	forestName, alias := "", ""
	used := map[string]bool{}
	for _, imp := range file.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		name := filepath.Base(path)
		if path == "github.com/nuulabhq/goforest" {
			name = "forest"
		}
		if imp.Name != nil {
			name = imp.Name.Name
		}
		used[name] = true
		if path == "github.com/nuulabhq/goforest" {
			forestName = name
		}
		if path == importPath {
			alias = name
		}
	}
	if forestName == "" || alias == "." || alias == "_" {
		return nil, fmt.Errorf("custom imports need manual module registration")
	}
	var roots []*ast.CompositeLit
	ast.Inspect(file, func(node ast.Node) bool {
		if ident, ok := node.(*ast.Ident); ok {
			used[ident.Name] = true
		}
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "New" {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || id.Name != forestName {
			return true
		}
		lit, ok := call.Args[0].(*ast.CompositeLit)
		if !ok {
			return true
		}
		slice, ok := lit.Type.(*ast.ArrayType)
		if !ok || slice.Len != nil {
			return true
		}
		ptr, ok := slice.Elt.(*ast.StarExpr)
		if !ok {
			return true
		}
		typ, ok := ptr.X.(*ast.SelectorExpr)
		if !ok || typ.Sel.Name != "Module" {
			return true
		}
		if owner, ok := typ.X.(*ast.Ident); ok && owner.Name == forestName {
			roots = append(roots, lit)
		}
		return true
	})
	if len(roots) != 1 {
		return nil, fmt.Errorf("expected one forest.New([]*forest.Module{...}) in main.go")
	}
	root := roots[0]
	// Insert at AST offsets so comments stay with the original entries.
	source := string(src)
	importNeeded := alias == ""
	if importNeeded {
		alias = pkg
		for used[alias] {
			alias += "Feature"
		}
	} else {
		for _, elt := range root.Elts {
			call, ok := elt.(*ast.CallExpr)
			if !ok {
				continue
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Module" {
				continue
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == alias {
				return nil, nil
			}
		}
	}
	offset := func(pos token.Pos) int { return fs.File(pos).Offset(pos) }
	end := offset(root.Rbrace)
	insert := alias + ".Module(),"
	if fs.Position(root.Lbrace).Line == fs.Position(root.Rbrace).Line {
		// In a single-line literal the last item may lack a trailing comma.
		end = offset(root.Lbrace) + 1
	} else {
		insert += "\n"
	}
	source = source[:end] + insert + source[end:]
	if importNeeded {
		entry := strconv.Quote(importPath)
		if alias != pkg {
			entry = alias + " " + entry
		}
		var group *ast.GenDecl
		for _, decl := range file.Decls {
			if g, ok := decl.(*ast.GenDecl); ok && g.Tok == token.IMPORT && g.Lparen.IsValid() {
				group = g
			}
		}
		if group != nil {
			at := offset(group.Rparen)
			source = source[:at] + "\n" + entry + "\n" + source[at:]
		} else {
			at := offset(file.Imports[0].Pos())
			// Keep single import declarations valid.
			for _, decl := range file.Decls {
				if g, ok := decl.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
					at = offset(g.Pos())
					break
				}
			}
			source = source[:at] + "import " + entry + "\n" + source[at:]
		}
	}
	return format.Source([]byte(source))
}
