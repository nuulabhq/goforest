// Package apicatalog is the shared source index for the documentation,
// Forest CLI and its local MCP server.
package apicatalog

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/doc"
	"go/format"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"slices"
	"strings"
)

const Module = "github.com/nuulabhq/goforest"

type Example struct {
	Test    string `json:"test"`
	File    string `json:"source"`
	Package string `json:"pkg"`
	Code    string `json:"code"`
}
type Symbol struct {
	Use    *Example `json:"use,omitempty"`
	ID     string   `json:"id"`
	Kind   string   `json:"kind"`
	Code   string   `json:"code"`
	Doc    string   `json:"doc"`
	Source string   `json:"source"`
}

type Test struct {
	Name   string `json:"name"`
	Source string `json:"source"`
}

type Metadata struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Path    string `json:"path"`
	Summary string `json:"summary"`
	Count   int    `json:"count"`
}

type Package struct {
	Meta    Metadata `json:"meta"`
	Doc     string   `json:"doc"`
	Symbols []Symbol `json:"symbols"`
	Tests   []Test   `json:"tests"`
}

// Release is a snapshot of the public API at one actual release tag.
// The checkout has its own edition and must never replace this snapshot.
type Release struct {
	Version  string    `json:"version"`
	Packages []Package `json:"packages"`
}

func location(s *token.FileSet, p token.Pos) string {
	loc := s.PositionFor(p, false)
	return fmt.Sprintf("%s#L%d", loc.Filename, loc.Line)
}
func Tests(set *token.FileSet, file *ast.File) []Test {
	out := []Test{}
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") && fn.Name.Name != "TestMain" && fn.Type.Params.NumFields() == 1 {
			out = append(out, Test{Name: fn.Name.Name, Source: location(set, fn.Pos())})
		}
	}
	return out
}

func document(set *token.FileSet, files []*ast.File, path string) (string, []Symbol, error) {
	pkg, err := doc.NewFromFiles(set, files, path)
	if err != nil {
		return "", nil, err
	}
	entries := []Symbol{}
	add := func(name, kind, comment string, node ast.Node, pos token.Pos) {
		var b bytes.Buffer
		if err != nil {
			return
		}
		if err = format.Node(&b, set, node); err != nil {
			return
		}
		entries = append(entries, Symbol{ID: name, Kind: kind, Code: b.String(), Doc: strings.TrimSpace(comment), Source: location(set, pos)})
	}
	values := func(vs []*doc.Value) {
		for _, v := range vs {
			for _, spec := range v.Decl.Specs {
				s := spec.(*ast.ValueSpec)
				for _, n := range s.Names {
					if !n.IsExported() {
						continue
					}
					// Keep iota and implicit values in their original declaration group.
					add(n.Name, v.Decl.Tok.String(), strings.TrimSpace(v.Doc+"\n"+s.Doc.Text()+"\n"+s.Comment.Text()), v.Decl, n.Pos())
				}
			}
		}
	}
	functions := func(prefix string, fs []*doc.Func) {
		for _, f := range fs {
			if f.Level > 0 {
				continue
			}
			kind := "func"
			if prefix != "" {
				kind = "method"
			}
			add(prefix+f.Name, kind, f.Doc, f.Decl, f.Decl.Pos())
		}
	}
	values(pkg.Consts)
	values(pkg.Vars)
	functions("", pkg.Funcs)
	for _, t := range pkg.Types {
		add(t.Name, "type", t.Doc, t.Decl, t.Decl.Pos())
		values(t.Consts)
		values(t.Vars)
		functions("", t.Funcs)
		functions(t.Name+".", t.Methods)
	}
	slices.SortFunc(entries, func(a, b Symbol) int { return strings.Compare(a.ID, b.ID) })
	for i, e := range entries {
		if i > 0 && e.ID == entries[i-1].ID {
			return "", nil, fmt.Errorf("%s duplicate exported name %s", path, e.ID)
		}
	}
	return strings.TrimSpace(pkg.Doc), entries, err
}

// Index real package-qualified references within executable tests. Do not
// associate an arbitrary method by its name alone (many types share Close).
func indexExamples(set *token.FileSet, p string, f *ast.File, uses map[string]*Example) {
	aliases := map[string]string{}
	for _, im := range f.Imports {
		importPath := strings.Trim(im.Path.Value, "\"")
		if importPath != Module && !strings.HasPrefix(importPath, Module+"/") {
			continue
		}
		name := path.Base(importPath)
		if importPath == Module {
			name = "forest"
		}
		if im.Name != nil {
			name = im.Name.Name
		}
		aliases[name] = importPath
	}
	dir := path.Dir(p)
	if dir != "." {
		dir = "./" + dir
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Name.Name == "TestMain" || fn.Type.Params.NumFields() != 1 {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			var expression ast.Expr = call.Fun
			switch exp := expression.(type) {
			case *ast.IndexExpr:
				expression = exp.X
			case *ast.IndexListExpr:
				expression = exp.X
			}
			sel, ok := expression.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			who, ok := sel.X.(*ast.Ident)
			if !ok || aliases[who.Name] == "" {
				return true
			}
			key := aliases[who.Name] + "." + sel.Sel.Name
			if uses[key] != nil || set.PositionFor(call.End(), false).Line-set.PositionFor(call.Pos(), false).Line > 5 {
				return true
			}
			var buf bytes.Buffer
			if format.Node(&buf, set, call) != nil {
				return true
			}
			if buf.Len() <= 320 {
				uses[key] = &Example{fn.Name.Name, location(set, call.Pos()), dir, buf.String()}
			}
			return true
		})
	}
}

// Build extracts declarations and test call sites from relative slash-separated
// source names. It never compiles, imports or runs any of these files.
func Build(src map[string][]byte) ([]Package, error) {
	uses := map[string]*Example{}
	set := token.NewFileSet()
	packages := map[string][]*ast.File{}
	testCases := map[string][]Test{}
	for _, p := range slices.Sorted(maps.Keys(src)) {
		if !strings.HasSuffix(p, ".go") || strings.HasPrefix(p, "examples/") || strings.Contains("/"+p, "/internal/") || strings.Contains("/"+p, "/testdata/") || strings.HasPrefix(p, "cmd/") || strings.HasPrefix(p, "docs/") {
			continue
		}
		f, err := parser.ParseFile(set, p, src[p], parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		if f.Name.Name == "main" {
			continue
		}
		key := path.Dir(p)
		if key == "." {
			key = "forest"
		}
		if strings.HasSuffix(p, "_test.go") {
			indexExamples(set, p, f, uses)
			testCases[key] = append(testCases[key], Tests(set, f)...)
			continue
		}
		packages[key] = append(packages[key], f)
	}
	var result []Package
	for _, key := range slices.Sorted(maps.Keys(packages)) {
		importPath := Module
		if key != "forest" {
			importPath += "/" + key
		}
		intro, symbols, err := document(set, packages[key], importPath)
		if err != nil {
			return nil, err
		}
		if len(symbols) == 0 {
			continue
		}
		for i, s := range symbols {
			symbols[i].Use = uses[importPath+"."+s.ID]
		}
		result = append(result, Package{
			Meta: Metadata{Key: key, Name: packages[key][0].Name.Name, Path: importPath, Summary: doc.Synopsis(intro), Count: len(symbols)},
			Doc:  intro, Symbols: symbols, Tests: append([]Test{}, testCases[key]...),
		})
	}
	return result, nil
}
