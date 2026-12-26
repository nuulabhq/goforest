// Package generate renders the application files for a reviewed blueprint.
// Rendering is pure. The calling planner owns writes, conflicts and migrations.
package generate

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"go/format"
	"maps"
	"slices"
	"strings"
	"text/template"

	"github.com/nuulabhq/goforest/blueprint"
	"golang.org/x/mod/module"
)

// Options selects optional application artifacts. Seed includes factories.
type Options struct {
	SDK, Admin, Events, Policies, Tests, Factories, Seed bool
}

//go:embed templates/*
var assets embed.FS

var templates = template.Must(template.ParseFS(assets, "templates/*.tmpl"))

type project struct {
	Options
	Module, Dialect string
	Doc             blueprint.Document
	Names           []string
	Repositories    []string
}

func keys[T any](m map[string]T) []string { return slices.Sorted(maps.Keys(m)) }

// Render returns paths relative to the application's module. Files under
// internal/foresthooks are starting points and must be preserved on rebuild.
func Render(doc blueprint.Document, modulePath string, opts Options) (map[string]string, error) {
	if err := module.CheckImportPath(modulePath); err != nil {
		return nil, err
	}
	if err := blueprint.Validate(&doc); err != nil {
		return nil, err
	}
	if (opts.Admin || opts.SDK) && !doc.REST && !doc.GraphQL {
		return nil, fmt.Errorf("the admin and SDK require REST or GraphQL")
	}
	opts.Factories = opts.Factories || opts.Seed
	p := project{Options: opts, Module: modulePath, Doc: doc, Names: keys(doc.Models)}
	p.Dialect = map[string]string{"postgres": "PostgresDialect", "mysql": "MySQLDialect", "sqlite": "SQLiteDialect"}[doc.Database]
	for _, name := range p.Names {
		// Forest ORM identity operations require a single primary key.
		if len(doc.Models[name].PrimaryKey) == 1 {
			p.Repositories = append(p.Repositories, name)
		}
	}
	schema, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	files := map[string]string{
		"internal/forestgen/schema.json":          string(schema) + "\n",
		"internal/forestgen/models/models_gen.go": p.models(),
	}
	tasks := map[string]string{
		"cmd/forestapp/main.go":         "main.go.tmpl",
		"internal/forestgen/app_gen.go": "app.go.tmpl",
		"internal/foresthooks/auth.go":  "auth.go.tmpl",
	}
	if opts.Events {
		tasks["internal/foresthooks/events.go"] = "events.go.tmpl"
	}
	if opts.Policies {
		tasks["internal/foresthooks/policy.go"] = "policy.go.tmpl"
	}
	if doc.REST || doc.GraphQL {
		tasks["internal/forestgen/readiness_gen_test.go"] = "readiness_test.go.tmpl"
	}
	if opts.Tests {
		tasks["internal/forestgen/app_gen_test.go"] = "app_test.go.tmpl"
	}
	if opts.Seed {
		tasks["cmd/forestseed/main.go"] = "seed.go.tmpl"
		files["internal/forestgen/seed_gen.go"] = p.seed()
	}
	if opts.SDK || opts.Admin {
		client, types, err := p.client()
		if err != nil {
			return nil, err
		}
		if opts.SDK {
			tasks["internal/foresthooks/services.go"] = "services.go.tmpl"
			contract, err := ContractFiles(doc)
			if err != nil {
				return nil, err
			}
			maps.Copy(files, contract)
			files["sdk/forest.js"] = client
			files["sdk/forest.d.ts"] = types
			files["sdk/package.json"] = "{\"private\":true,\"type\":\"module\"}\n"
		}
		if opts.Admin {
			tasks["internal/forestgen/admin_gen.go"] = "admin.go.tmpl"
			files["internal/forestgen/admin/forest.js"] = client
			for _, name := range []string{"admin.js", "admin.css", "index.html"} {
				b, err := assets.ReadFile("templates/" + name)
				if err != nil {
					return nil, err
				}
				files["internal/forestgen/admin/"+name] = string(b)
			}
		}
	}
	for _, path := range keys(tasks) {
		var out bytes.Buffer
		if err := templates.ExecuteTemplate(&out, tasks[path], p); err != nil {
			return nil, err
		}
		files[path] = out.String()
	}
	for _, path := range keys(files) {
		if strings.HasSuffix(path, ".go") {
			b, err := format.Source([]byte(files[path]))
			if err != nil {
				return nil, fmt.Errorf("format %s: %w", path, err)
			}
			files[path] = string(b)
		}
	}
	return files, nil
}
