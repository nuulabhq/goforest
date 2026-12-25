package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/scanner"
	"go/token"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Analysis deliberately uses local syntax trees. In particular, don't load
// imports using "go list", run init functions or follow replacement paths.
type doctorScan struct {
	root        *os.Root
	report      *doctorReport
	project     projectContext
	positions   *token.FileSet
	files       []*doctorFile
	functions   map[string]doctorFunction
	types       map[string]bool
	usesForest  bool
	parseFailed bool
}

type doctorFile struct {
	name, pkg string
	imports   map[string]string
	tree      *ast.File
}

type doctorFunction struct {
	file *doctorFile
	decl *ast.FuncDecl
}

func newDoctorScan(root *os.Root, r *doctorReport, p projectContext) *doctorScan {
	return &doctorScan{root: root, report: r, project: p, positions: token.NewFileSet(), functions: make(map[string]doctorFunction), types: make(map[string]bool)}
}

var doctorFilename = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_+.-]{0,150}\.go$`)

func (s *doctorScan) read(ctx context.Context) error {
	budget := 8 << 20
	remaining := 4096
	for _, folder := range slices.Concat([]string{"."}, s.project.Modules, s.project.InternalPackages) {
		if folder != "." && regularPath(s.root, folder+"/go.mod") {
			continue
		}
		dir, err := s.root.Open(folder)
		if err != nil {
			s.report.Truncated = true
			continue
		}
		files, err := dir.ReadDir(remaining + 1)
		dir.Close()
		remaining -= len(files)
		if remaining < 0 || err != nil && err != io.EOF {
			s.report.Truncated = true
			break
		}
		slices.SortFunc(files, func(a, b os.DirEntry) int { return cmp.Compare(a.Name(), b.Name()) })
		for _, entry := range files {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") {
				continue
			}
			rel := path.Join(folder, name)
			if !doctorFilename.MatchString(name) || !regularPath(s.root, rel) {
				s.report.Truncated = true
				continue
			}
			src := s.project.source(s.root, rel)
			budget -= len(src)
			if src == nil {
				s.report.Truncated = true
				continue
			}
			if budget < 0 || len(s.files) >= 512 {
				s.report.Truncated = true
				return nil
			}
			// Respect the current platform and build constraints using only
			// the already-bounded contents, without opening paths from source.
			b := build.Default
			b.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(src)), nil }
			match, err := b.MatchFile(folder, name)
			if !match && err == nil {
				continue
			}
			s.report.FilesChecked++
			tree, parseErr := parser.ParseFile(s.positions, rel, src, parser.SkipObjectResolution)
			if err != nil || parseErr != nil {
				line := 1
				if list, ok := parseErr.(scanner.ErrorList); ok && len(list) > 0 {
					off := list[0].Pos.Offset
					line = bytes.Count(src[:min(len(src), max(off, 0))], []byte{'\n'}) + 1
				}
				s.report.add("error", "source.syntax", rel, line, "Cannot parse Go source.", "A syntax error or invalid build constraint prevents reliable analysis.", "Check this line and preceding declarations.", "gofmt -d "+rel)
				s.parseFailed = true
				continue
			}
			f := &doctorFile{name: rel, pkg: path.Join(s.project.Module, folder), tree: tree, imports: map[string]string{}}
			for _, imp := range tree.Imports {
				importPath, _ := strconv.Unquote(imp.Path.Value)
				alias := path.Base(importPath)
				if importPath == frameworkPath {
					alias = "forest"
				}
				if imp.Name != nil {
					alias = imp.Name.Name
				}
				f.imports[alias] = importPath
				if importPath == frameworkPath || strings.HasPrefix(importPath, frameworkPath+"/") {
					s.usesForest = true
				}
			}
			for _, decl := range tree.Decls {
				if d, ok := decl.(*ast.GenDecl); ok && d.Tok == token.TYPE {
					for _, spec := range d.Specs {
						typ := spec.(*ast.TypeSpec)
						if !typ.Assign.IsValid() && typ.TypeParams.NumFields() == 0 {
							s.types[f.symbol(typ.Name)] = true
						}
					}
				}
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
					key := f.pkg + "." + fn.Name.Name
					if fn.Recv != nil && len(fn.Recv.List) > 0 {
						key = strings.TrimPrefix(f.symbol(fn.Recv.List[0].Type), "*") + "." + fn.Name.Name
					}
					s.functions[key] = doctorFunction{f, fn}
				}
			}
			s.files = append(s.files, f)
		}
	}
	return nil
}

// symbol resolves local names and package-qualified names. Unsupported
// expressions stay unknown. Never put the original expression in a diagnostic.
func (f *doctorFile) symbol(expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.Ident:
		return f.pkg + "." + x.Name
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok && f.imports[id.Name] != "" {
			return f.imports[id.Name] + "." + x.Sel.Name
		}
	case *ast.StarExpr:
		if sym := f.symbol(x.X); sym != "" {
			return "*" + sym
		}
	case *ast.ParenExpr:
		return f.symbol(x.X)
	case *ast.IndexExpr:
		return f.symbol(x.X)
	case *ast.IndexListExpr:
		return f.symbol(x.X)
	}
	return ""
}

func (s *doctorScan) position(n ast.Node) token.Position {
	// Ignore //line directives, which can point outside the project.
	return s.positions.PositionFor(n.Pos(), false)
}

func (s *doctorScan) analyze() {
	if s.parseFailed {
		return
	}
	type rootCall struct {
		file *doctorFile
		call *ast.CallExpr
	}
	var roots []rootCall
	for _, f := range s.files {
		if f.pkg != s.project.Module {
			continue
		}
		ast.Inspect(f.tree, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok && f.symbol(call.Fun) == frameworkPath+".New" && len(call.Args) > 0 {
				roots = append(roots, rootCall{f, call})
			}
			return true
		})
	}
	if len(roots) != 1 {
		if len(roots) > 1 {
			s.report.add("warning", "bootstrap.ambiguous", roots[0].file.name, s.position(roots[0].call).Line, "Multiple Forest applications found.", "Static registration and route checks need one application root.", "Check each application graph at bootstrap.", "go test ./...")
		}
		return
	}
	root := roots[0]
	list, ok := root.call.Args[0].(*ast.CompositeLit)
	if !ok && !isNilIdent(root.call.Args[0]) {
		s.report.add("warning", "bootstrap.dynamic", root.file.name, s.position(root.call).Line, "Module wiring is dynamic.", "The module list could not be resolved statically.", "Verify registration and providers in an application bootstrap test.", "go test ./...")
		return
	}
	// Walk only factories reachable from the app or another registered module.
	// Other packages commonly include unused constructors or alternative setups.
	var active []doctorFunction
	seen := map[string]bool{}
	visited := map[token.Pos]bool{}
	unknown := false
	include := func(f *doctorFile, expr ast.Expr) {
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			if !isNilIdent(expr) {
				unknown = true
			}
			return
		}
		if visited[call.Pos()] {
			return
		}
		visited[call.Pos()] = true
		// Treat a root-level NewModule(...).Providers(...).Controllers(...)
		// chain as a zero-argument module factory for the two analyses below.
		base := call
		for {
			sel, ok := base.Fun.(*ast.SelectorExpr)
			if !ok {
				break
			}
			inner, ok := sel.X.(*ast.CallExpr)
			if !ok {
				break
			}
			base = inner
		}
		if f.symbol(base.Fun) == frameworkPath+".NewModule" {
			active = append(active, doctorFunction{f, &ast.FuncDecl{
				Type: &ast.FuncType{Params: &ast.FieldList{}},
				Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ExprStmt{X: call}}},
			}})
			return
		}
		name := f.symbol(call.Fun)
		// A local module factory can receive guards at the call site, for
		// example orders.WithTenant(resolve).Guards(authenticate).
		if base != call {
			if factory, ok := s.functions[f.symbol(base.Fun)]; ok && returnsModule(factory) {
				name = f.symbol(base.Fun)
			}
		}
		if name == "" {
			unknown = true
			return
		}
		if fn, found := s.functions[name]; found {
			if !seen[name] {
				seen[name] = true
				active = append(active, fn)
			}
		} else if rel, local := strings.CutPrefix(name, s.project.Module+"/modules/"); local && !strings.Contains(rel, "/") {
			pos := s.position(expr)
			s.report.add("error", "module.factory", pos.Filename, pos.Line, "Module constructor was not found.", "A direct reference to a local feature has no matching function.", "Check the import path, alias and exported module constructor.", "go test ./...")
		}
	}
	if list != nil {
		registered := map[string]bool{}
		for _, elt := range list.Elts {
			include(root.file, elt)
			if call, ok := elt.(*ast.CallExpr); ok && len(call.Args) == 0 {
				name := root.file.symbol(call.Fun)
				if registered[name] && seen[name] {
					pos := s.position(elt)
					s.report.add("warning", "module.duplicate", pos.Filename, pos.Line, "A module factory is called twice.", "Two root entries invoke the same local constructor.", "Keep one registration unless both instances are intentional.", "go test ./...")
				}
				registered[name] = true
			}
		}
	}
	for i := 0; i < len(active); i++ {
		fn := active[i]
		if call, _ := s.delegatedFactory(fn); call != nil {
			include(fn.file, call)
		}
		ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Imports" {
				for _, arg := range call.Args {
					include(fn.file, arg)
				}
			}
			// A helper can return another factory's result directly.
			if strings.HasSuffix(fn.file.symbol(call.Fun), ".Module") {
				include(fn.file, call)
			}
			return true
		})
	}
	if !unknown {
		for _, dir := range s.project.Modules {
			key := s.project.Module + "/" + dir + ".Module"
			fn, found := s.functions[key]
			if !found || seen[key] || fn.decl.Type.Params.NumFields() != 0 || !returnsModule(fn) {
				continue
			}
			if _, target := s.delegatedFactory(fn); seen[target] {
				continue
			}
			pos := s.position(fn.decl)
			s.report.add("warning", "module.unregistered", pos.Filename, pos.Line, "Feature is absent from the application graph.", "No call to this Module function was found in the root list or reachable imports.", fmt.Sprintf("Register %.128s.Module() in the application or import it from another module.", fn.file.tree.Name.Name), "go test ./...")
		}
	} else {
		pos := s.position(root.call)
		s.report.add("warning", "bootstrap.dynamic", pos.Filename, pos.Line, "Some module entries are dynamic.", "Registration checks for indirect module factories were skipped.", "Verify the assembled graph at bootstrap.", "go test ./...")
	}
	s.checkProviders(active, unknown)
	s.checkRoutes(root.file, root.call, active)
}

func returnsModule(fn doctorFunction) bool {
	results := fn.decl.Type.Results
	return results.NumFields() == 1 && fn.file.symbol(results.List[0].Type) == "*"+frameworkPath+".Module"
}

// A generated tenant Module() delegates directly to WithTenant(nil).
// Either entry point reaches the same controller registrations.
func (s *doctorScan) delegatedFactory(fn doctorFunction) (*ast.CallExpr, string) {
	if len(fn.decl.Body.List) != 1 {
		return nil, ""
	}
	ret, ok := fn.decl.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil, ""
	}
	call, ok := ret.Results[0].(*ast.CallExpr)
	if !ok {
		return nil, ""
	}
	key := fn.file.symbol(call.Fun)
	to, ok := s.functions[key]
	if !ok || to.file.pkg != fn.file.pkg || !returnsModule(to) {
		return nil, ""
	}
	return call, key
}

func isNilIdent(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == "nil"
}
