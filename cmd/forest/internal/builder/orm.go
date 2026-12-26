package builder

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	bp "github.com/nuulabhq/goforest/blueprint"
)

// ORMContext extracts suggestions from local Forest ORM structs without
// importing packages, resolving dependencies or evaluating any Go code.
// Only identifiers and portable types may leave this scanner. In particular,
// never pass raw tags, defaults, comments or compiler diagnostics to a model.
func ORMContext(dir string) (map[string]Entity, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	out := map[string]Entity{}
	entries, files, budget := 0, 0, 16<<20
	err = fs.WalkDir(root.FS(), ".", func(rel string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		entries++
		if entries > 16000 {
			return errors.New("ORM context exceeds source inventory limit")
		}
		if rel == "." || entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		name := entry.Name()
		if entry.IsDir() {
			if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || rel == "internal/forestgen" || slices.Contains([]string{"vendor", "node_modules", "dist", "bin", "testdata"}, name) {
				return fs.SkipDir
			}
			if _, err := root.Lstat(path.Join(rel, "go.mod")); err == nil {
				return fs.SkipDir
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(name, ".go") || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "_gen.go") || strings.HasSuffix(name, ".gen.go") {
			return nil
		}
		files++
		if files > 2048 {
			return errors.New("too many Go files for ORM context")
		}
		src, err := read(root, rel, bp.MaxBytes)
		if err != nil {
			return err
		}
		budget -= len(src)
		if budget < 0 {
			return errors.New("ORM context exceeds 16 MiB source budget")
		}
		if !bytes.Contains(src, []byte("orm")) {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), rel, src, parser.SkipObjectResolution|parser.ParseComments)
		if file != nil && ast.IsGenerated(file) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("cannot parse ORM source %s", rel)
		}
		return collectEntities(file, out)
	})
	if err != nil {
		return nil, err
	}
	// Infer only conventional aliases. A declared belongsTo takes precedence,
	// including aliases such as editor_id pointing at the User model.
	byName := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(out)) {
		k := bp.Snake(name)
		if byName[k] != "" {
			return nil, fmt.Errorf("ambiguous ORM model for %s", k)
		}
		byName[k] = name
	}
	for _, name := range slices.Sorted(maps.Keys(out)) {
		e := out[name]
		for alias, other := range e.Relations {
			if _, ok := out[other]; !ok {
				return nil, fmt.Errorf("ORM relation %s.%s needs a model in the same module", name, alias)
			}
		}
		for col := range e.Fields {
			alias, ok := strings.CutSuffix(col, "_id")
			other := byName[alias]
			if ok && other != "" && e.Relations[alias] == "" && e.Fields[alias] == "" {
				e.Relations[alias] = other
			}
		}
	}
	return out, nil
}

var ormIdentifier = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,62}$`)

func collectEntities(file *ast.File, out map[string]Entity) error {
	imports := map[string]string{}
	for _, imp := range file.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		name := path.Base(p)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		imports[name] = p
	}
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.TYPE {
			continue
		}
		for _, spec := range group.Specs {
			t := spec.(*ast.TypeSpec)
			s, ok := t.Type.(*ast.StructType)
			name := t.Name.Name
			if !ok || !ast.IsExported(name) || bp.IsSensitive(name) {
				continue
			}
			tagged := slices.ContainsFunc(s.Fields.List, func(f *ast.Field) bool {
				return ormTag(f) != "" && ormTag(f) != "-" || baseModel(f, imports) != ""
			})
			if !tagged {
				continue
			}
			if !ormIdentifier.MatchString(name) || len(out) >= 256 {
				return errors.New("invalid ORM model name or too many models")
			}
			if _, dup := out[name]; dup {
				return fmt.Errorf("duplicate ORM model %s, supply an explicit blueprint", name)
			}
			e := Entity{Fields: map[string]string{}, Relations: map[string]string{}}
			for _, f := range s.Fields.List {
				if err := addORMField(e, f, imports); err != nil {
					return fmt.Errorf("ORM model %s: %w", name, err)
				}
			}
			if len(e.Fields) > 0 || len(e.Relations) > 0 {
				out[name] = e
			}
		}
	}
	return nil
}

func ormTag(f *ast.Field) string {
	if f.Tag == nil {
		return ""
	}
	tag, _ := strconv.Unquote(f.Tag.Value)
	return reflect.StructTag(tag).Get("orm")
}

func baseModel(f *ast.Field, imports map[string]string) string {
	if len(f.Names) > 0 {
		return ""
	}
	t := ormTypeName(f.Type, imports)
	switch t {
	case "github.com/nuulabhq/goforest/orm.Model", "github.com/nuulabhq/goforest/orm.SoftDeleteModel":
		return path.Ext(t)[1:]
	}
	return ""
}

func addORMField(e Entity, f *ast.Field, imports map[string]string) error {
	tag := ormTag(f)
	if tag == "-" {
		return nil
	}
	if base := baseModel(f, imports); base != "" {
		for name, typ := range map[string]string{"id": "bigint", "created_at": "datetime", "updated_at": "datetime", "deleted_at": "datetime?"} {
			if name == "deleted_at" && base != "SoftDeleteModel" {
				continue
			}
			if e.Fields[name] != "" {
				return fmt.Errorf("duplicate column %s", name)
			}
			e.Fields[name] = typ
		}
		return nil
	}
	if len(f.Names) == 0 {
		return errors.New("unsupported embedded type, supply an explicit blueprint")
	}
	opts := map[string]string{}
	for _, item := range strings.Split(tag, ",") {
		k, v, _ := strings.Cut(item, ":")
		opts[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	for _, field := range f.Names {
		if !field.IsExported() || bp.IsSensitive(field.Name) {
			continue
		}
		name := opts["column"]
		if name == "" {
			name = bp.Snake(field.Name)
		}
		if !ormIdentifier.MatchString(name) {
			return fmt.Errorf("invalid column for %s", field.Name)
		}
		if bp.IsSensitive(name) {
			continue
		}
		if _, ok := opts["belongsto"]; ok {
			if key := opts["foreignkey"]; key != "" {
				var valid bool
				name, valid = strings.CutSuffix(key, "_id")
				if !valid || !ormIdentifier.MatchString(name) || bp.Snake(name) != name {
					return fmt.Errorf("nonstandard foreign key on %s, supply an explicit blueprint", field.Name)
				}
			}
			if bp.IsSensitive(name) {
				continue
			}
			target := ormTypeName(f.Type, imports)
			if idx := strings.LastIndexByte(target, '.'); idx >= 0 {
				target = target[idx+1:]
			}
			if !ormIdentifier.MatchString(target) || !ast.IsExported(target) || e.Relations[name] != "" || opts["references"] != "" && opts["references"] != "id" {
				return fmt.Errorf("unsupported belongsTo on %s", field.Name)
			}
			e.Relations[name] = target
			continue
		}
		if _, ok := opts["hasmany"]; ok {
			continue
		}
		if _, ok := opts["hasone"]; ok {
			continue
		}
		if _, ok := opts["manytomany"]; ok {
			continue
		}
		if e.Fields[name] != "" {
			return fmt.Errorf("duplicate column for %s", field.Name)
		}
		_, asJSON := opts["json"]
		t := portableType(f.Type, imports, asJSON)
		if t == "" {
			return fmt.Errorf("unsupported field %s, supply an explicit blueprint", field.Name)
		}
		e.Fields[name] = t
	}
	return nil
}

func ormTypeName(expr ast.Expr, imports map[string]string) string {
	switch v := expr.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.StarExpr:
		return ormTypeName(v.X, imports)
	case *ast.SelectorExpr:
		if pkg, ok := v.X.(*ast.Ident); ok {
			return imports[pkg.Name] + "." + v.Sel.Name
		}
	}
	return ""
}

func portableType(expr ast.Expr, imports map[string]string, asJSON bool) string {
	if p, ok := expr.(*ast.StarExpr); ok {
		if t := portableType(p.X, imports, asJSON); t != "" {
			return strings.TrimSuffix(t, "?") + "?"
		}
		return ""
	}
	if asJSON {
		return "json"
	}
	switch v := expr.(type) {
	case *ast.MapType:
		return "json"
	case *ast.ArrayType:
		if v.Len == nil {
			if t := ormTypeName(v.Elt, imports); t == "byte" || t == "uint8" {
				return "bytes"
			}
			return "json"
		}
	case *ast.IndexExpr:
		if ormTypeName(v.X, imports) == "database/sql.Null" {
			if t := portableType(v.Index, imports, false); t != "" {
				return strings.TrimSuffix(t, "?") + "?"
			}
		}
	}
	switch ormTypeName(expr, imports) {
	case "string":
		return "string"
	case "bool":
		return "bool"
	case "int", "uint", "int32", "uint32", "int16", "uint16", "int8", "uint8", "byte", "rune":
		return "int"
	case "int64", "uint64":
		return "bigint"
	case "float32", "float64":
		return "float"
	case "time.Time":
		return "datetime"
	case "encoding/json.RawMessage":
		return "json"
	case "github.com/google/uuid.UUID", "github.com/gofrs/uuid/v5.UUID":
		return "uuid"
	case "github.com/shopspring/decimal.Decimal":
		return "decimal"
	case "database/sql.NullString":
		return "string?"
	case "database/sql.NullTime":
		return "datetime?"
	case "database/sql.NullInt64":
		return "bigint?"
	case "database/sql.NullByte", "database/sql.NullInt16", "database/sql.NullInt32":
		return "int?"
	case "database/sql.NullBool":
		return "bool?"
	case "database/sql.NullFloat64":
		return "float?"
	}
	return ""
}
