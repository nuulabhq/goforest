// Package mobile generates Swift, Kotlin Multiplatform and Dart packages from
// the public contract of a Forest Blueprint. It never reads application files.
package mobile

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"text/template"

	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/api"
)

//go:embed templates/*
var resources embed.FS

type field struct {
	Name, Wire, Kind string
	Nullable         bool
}
type operation struct {
	Name, Model, Verb, Collection, Relation, Method, Query  string
	Many, Related, Nullable, Input, Write, ID, Delete, Page bool
}
type model struct {
	Name, Accessor string
	Read, Writable []field
	Ops            []operation
}
type schema struct {
	Models []model
}

func scalar(t, target string) string {
	t, _, _ = strings.Cut(t, "(")
	types := map[string][]string{
		"bigint": {"Int64", "Long", "int"},
		"int":    {"Int", "Int", "int"},
		"float":  {"Double", "Double", "double"},
		"bool":   {"Bool", "Boolean", "bool"},
		"json":   {"ForestJSON", "JsonElement", "Object"},
	}
	if typ, ok := types[t]; ok {
		return typ[map[string]int{"swift": 0, "kotlin": 1, "dart": 2}[target]]
	}
	return "String"
}

// Keep physical names in wire documents. Only program identifiers are changed.
func upper(s string) string {
	if len(s) == 0 {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
func property(s string) string {
	var words []string
	for _, p := range strings.Split(blueprint.Snake(s), "_") {
		if p != "" {
			words = append(words, upper(p))
		}
	}
	name := strings.Join(words, "")
	return strings.ToLower(name[:1]) + name[1:]
}

// The same schema should give app code identical names in every target.
// Keep runtime members separate from field names so data like "state" and
// "user" stays idiomatic when it appears on a record.
const reserved = `abstract actor actual alias any as assert associatedtype async await
bool break by case catch class companion const constructor continue covariant
data default defer delegate deinit didSet do double dynamic else enum expect export
extends extension external factory false field final finally for fun function get
getter guard hashCode hide if implements import in infix init inline inner int
interface internal is it late lateinit lazy let library mixin new nil noinline
noSuchMethod null object of on open operator optional out override package part
private protected protocol public record reified required rethrows return runtimeType
sealed self set setter show some static struct subscript super suspend switch sync
this throw throws toJson toString trait true try typealias typedef type var vararg
val void when where while willSet with yield fromJson wire`

const clientMembers = `abortUpload active anonymous base bearer begin cache clear clearMemo
close complete cursors devices discard discardHeld download epoch establish files firstKey firstPendingKey
forgotPassword http invalidate json lifecycle lock magic memo now online pending
heldFor heldKeys ownsHeld persist poll profile publish queue refresh refreshing registerPush removeFile replay replaying
resumePending reviewRequired sameAccount scope
replayWindowSeconds resetPassword restore resumeUpload revokeDevice rotate run send
session signIn signOut signUp signedURL since startUpload state switchTenant token
upload user vault verify verifyEmail verifyLink watch`

func allocator(extra string) func(string) string {
	used := map[string]bool{}
	for _, word := range strings.Fields(reserved + " " + extra) {
		used[word] = true
	}
	return func(p string) string {
		base := property(p)
		name := base
		for n := 2; used[name]; n++ {
			name = fmt.Sprintf("%s%d", base, n)
		}
		used[name] = true
		return name
	}
}

// One set of operation definitions drives every runtime. Variable values are
// passed separately. Generated GraphQL never interpolates user input.
func operations(d blueprint.Document, name string) []operation {
	m := d.Models[name]
	var ops []operation
	add := func(method, action, verb, rel, target string, many bool) {
		fields := strings.Join(d.Models[target].Policy.Fields, " ")
		op := operation{Name: name, Method: method, Model: target, Collection: m.Table, Relation: rel, Related: rel != "", Verb: verb,
			ID: action != "create" && action != "list", Many: many, Nullable: verb == "GET" && !many, Write: verb != "GET", Delete: verb == "DELETE", Input: action == "create" || action == "update", Page: many && rel == ""}
		var args, params []string
		bind := func(key, typ string) { args = append(args, "$"+key+":"+typ); params = append(params, key+":$"+key) }
		if op.ID {
			bind("id", "ID!")
		}
		if op.Input {
			bind("input", name+"Input!")
		}
		if op.Related {
			params = nil
		}
		if many {
			bind("limit", "Int")
			bind("offset", "Int")
			bind("sort", "String")
			bind("filter", target+"Filter")
			bind("where", "JSON")
			bind("cursor", "String")
		}
		body := action + name
		if op.Related {
			body = rel
		} else if many {
			body = "page" + target
		}
		if len(params) > 0 {
			body += "(" + strings.Join(params, ",") + ")"
		}
		if op.Page {
			body += " {items{" + fields + "} limit offset has_more next_cursor}"
		} else if !op.Delete {
			body += " {" + fields + "}"
		}
		if op.Related {
			body = "get" + name + "(id:$id){linked:" + body + "}"
		}
		kind := "query"
		if op.Write {
			kind = "mutation"
		}
		op.Query = kind + "(" + strings.Join(args, ",") + "){result:" + body + "}"
		if d.REST {
			op.Query = ""
		}
		ops = append(ops, op)
	}
	add("list", "list", "GET", "", name, true)
	add("get", "get", "GET", "", name, false)
	if api.CanCreate(m) {
		add("create", "create", "POST", "", name, false)
	}
	if api.CanWrite(m) {
		add("update", "update", "PATCH", "", name, false)
		add("delete", "delete", "DELETE", "", name, false)
	}
	allocate := allocator("")
	for _, k := range slices.Sorted(maps.Keys(m.Relations)) {
		rel := m.Relations[k]
		if !api.CanRead(d.Models[rel.Model]) {
			continue
		}
		add("related"+upper(allocate(k)), "related", "GET", k, rel.Model, rel.Kind == "hasMany" || rel.Kind == "manyToMany")
	}
	return ops
}

// Render returns module-relative paths for one SDK target. Selection of API
// transports and permissions exactly matches the generated Go application.
func Render(d blueprint.Document, target string) (map[string]string, error) {
	if target != "swift" && target != "kotlin" && target != "dart" {
		return nil, errors.New("mobile SDK target must be swift, kotlin or dart")
	}
	if !d.REST && !d.GraphQL {
		return nil, errors.New("mobile SDKs require REST or GraphQL")
	}
	if err := blueprint.Validate(&d); err != nil {
		return nil, err
	}
	spec := schema{}
	accessor := allocator(clientMembers)
	for _, name := range slices.Sorted(maps.Keys(d.Models)) {
		m := d.Models[name]
		if !api.CanRead(m) {
			continue
		}
		item := model{Name: name, Accessor: accessor(m.Table), Ops: operations(d, name)}
		fname := allocator("")
		for _, key := range m.Policy.Fields {
			src := m.Fields[key]
			f := field{Name: fname(key), Wire: key, Kind: scalar(src.Type, target), Nullable: src.Nullable}
			item.Read = append(item.Read, f)
			if api.CanWrite(m) && slices.Contains(m.Policy.Writable, key) {
				item.Writable = append(item.Writable, f)
			}
		}
		spec.Models = append(spec.Models, item)
	}
	prefix := "templates/" + target + "/"
	out := map[string]string{}
	err := fs.WalkDir(resources, "templates/"+target, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		body, err := resources.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".tmpl") {
			t, err := template.New(path).Funcs(template.FuncMap{"uc": upper, "gql": func(s string) string {
				if target == "kotlin" {
					return strings.ReplaceAll(s, "$", `\$`)
				}
				return s
			}}).Parse(string(body))
			if err != nil {
				return err
			}
			var buf bytes.Buffer
			if err = t.Execute(&buf, spec); err != nil {
				return err
			}
			body = buf.Bytes()
		}
		dest := strings.TrimSuffix(strings.TrimPrefix(path, prefix), ".tmpl")
		out["sdk/"+target+"/"+dest] = string(body)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
