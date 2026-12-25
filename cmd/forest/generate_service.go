package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Existing code can live in any number of files. Inspect declarations before
// rendering a feature so planning and writing agree without executing the app.
// Only the generated module needs a provider constructor. A standalone
// controller can still be wired by the caller.
func existingService(project *os.Root, dir, pkg, pascal, kind string) (string, error) {
	service := pascal + "Service"
	controller := pascal + "Controller"
	module := kind == "module" || kind == "mod"
	creatingService := kind == "service" || kind == "s"
	names := map[string]ast.Node{service: nil, "New" + service: nil, service + ".FindAll": nil}
	if !creatingService {
		names[controller], names["New"+controller] = nil, nil
	}
	if module {
		names["Module"] = nil
	}
	fs := token.NewFileSet()
	if err := scanFeaturePackage(project, dir, pkg, fs, names); err != nil {
		return "", err
	}
	if names["Module"] != nil {
		return "", fmt.Errorf("a module already exists in %s", dir)
	}
	if names[controller] != nil || names["New"+controller] != nil {
		return "", fmt.Errorf("a controller already exists in %s, register it manually", dir)
	}
	if names[service] == nil && names["New"+service] == nil && names[service+".FindAll"] == nil {
		return "", nil
	}
	if creatingService {
		return "", fmt.Errorf("a service declaration already exists in %s", dir)
	}
	typ, ok := names[service].(*ast.TypeSpec)
	if !ok || typ.Assign.IsValid() || typ.TypeParams.NumFields() != 0 {
		return "", fmt.Errorf("expected a named, non-generic %s type in %s", service, dir)
	}
	if module {
		ctor, ok := names["New"+service].(*ast.FuncDecl)
		if !ok || !serviceConstructor(ctor, service) {
			return "", fmt.Errorf("cannot reuse %[1]s: provide a non-generic, non-variadic New%[1]s returning *%[1]s or (*%[1]s, error)", service)
		}
		find, ok := names[service+".FindAll"].(*ast.FuncDecl)
		if !ok || find.Type.Params.NumFields() != 0 || find.Type.Results.NumFields() != 1 {
			return "", fmt.Errorf("cannot reuse %s: the generated controller requires FindAll() with a single result", service)
		}
	}
	// Ignore //line directives, which can point outside the selected project.
	return fs.PositionFor(typ.Pos(), false).Filename, nil
}

func serviceConstructor(fn *ast.FuncDecl, service string) bool {
	if fn.Type.TypeParams.NumFields() != 0 {
		return false
	}
	for _, field := range fn.Type.Params.List {
		if _, variadic := field.Type.(*ast.Ellipsis); variadic {
			return false
		}
	}
	results := fn.Type.Results
	switch results.NumFields() {
	case 1:
	case 2:
		if len(results.List) != 2 || !namedType(results.List[1].Type, "error") {
			return false
		}
	default:
		return false
	}
	ptr, ok := ast.Unparen(results.List[0].Type).(*ast.StarExpr)
	return ok && namedType(ptr.X, service)
}

func namedType(expr ast.Expr, name string) bool {
	id, ok := ast.Unparen(expr).(*ast.Ident)
	return ok && id.Name == name
}

func scanFeaturePackage(project *os.Root, dir, pkg string, fs *token.FileSet, names map[string]ast.Node) error {
	// Preview reads relative to the selected workspace. A direct CLI write may
	// have an absolute --dir, so bound those reads to the target package.
	base := dir
	if project == nil {
		info, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil || !info.IsDir() {
			return errors.New("generation requires an ordinary target directory")
		}
		project, err = os.OpenRoot(dir)
		if err != nil {
			return err
		}
		defer project.Close()
		base = "."
	}
	entries, err := generatorEntries(project, base)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	budget := 16 << 20
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") {
			continue
		}
		src, err := previewSource(project, filepath.Join(base, name))
		if err != nil {
			return err
		}
		budget -= len(src)
		if budget < 0 {
			return errors.New("existing Go files in this package exceed 16 MiB")
		}
		b := build.Default
		b.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(src)), nil }
		active, err := b.MatchFile(base, name)
		if err != nil {
			return errors.New("cannot evaluate Go build constraints in the target package")
		}
		file, err := parser.ParseFile(fs, filepath.Join(dir, name), src, parser.SkipObjectResolution)
		if err != nil {
			return errors.New("cannot parse existing Go sources in the target package")
		}
		if active && file.Name.Name != pkg {
			return fmt.Errorf("expected package %s in %s", pkg, dir)
		}
		// Inactive declarations can collide with newly emitted code on other
		// platforms. Require a manual check rather than shadowing them.
		var conflict error
		record := func(key string, n ast.Node) {
			old, wanted := names[key]
			if !wanted {
				return
			}
			if !active || old != nil {
				conflict = fmt.Errorf("check duplicate or build-specific declarations of %s before generating", key)
				return
			}
			names[key] = n
		}
		visitFeatureDeclarations(file, record)
		if conflict != nil {
			return conflict
		}
	}
	return nil
}

func visitFeatureDeclarations(file *ast.File, record func(string, ast.Node)) {
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				record(d.Name.Name, d)
			} else if len(d.Recv.List) == 1 && d.Name.Name == "FindAll" {
				recv := ast.Unparen(d.Recv.List[0].Type)
				if ptr, ok := recv.(*ast.StarExpr); ok {
					recv = ast.Unparen(ptr.X)
				}
				if id, ok := recv.(*ast.Ident); ok {
					record(id.Name+".FindAll", d)
				}
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch v := spec.(type) {
				case *ast.TypeSpec:
					record(v.Name.Name, v)
				case *ast.ValueSpec:
					for _, id := range v.Names {
						record(id.Name, v)
					}
				}
			}
		}
	}
}
