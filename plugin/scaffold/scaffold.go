// Package scaffold renders a standalone Forest plugin. Callers own the file
// plan, approval and installation. Rendering runs no project code.
package scaffold

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"go/format"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"text/template"

	"github.com/nuulabhq/goforest/plugin/manifest"
	"github.com/nuulabhq/goforest/version"
	"golang.org/x/mod/modfile"
)

// Options selects explicitly enabled integrations. ID is publisher/name.
type Options struct {
	ID, Version, Description, Database, ForestDir string
	Features                                      []string
}

//go:embed templates/*
var templates embed.FS

var files = template.Must(template.ParseFS(templates, "templates/*"))

func render(name string, data any) (string, error) {
	var buf bytes.Buffer
	if err := files.ExecuteTemplate(&buf, name+".tmpl", data); err != nil {
		return "", err
	}
	if filepath.Ext(name) != ".go" {
		return buf.String(), nil
	}
	code, err := format.Source(buf.Bytes())
	if err != nil {
		return "", fmt.Errorf("format %s: %w", name, err)
	}
	return string(code), nil
}

func moduleFile(id, dir string) (string, error) {
	const framework = "github.com/nuulabhq/goforest"
	if "github.com/"+id == framework {
		return "", fmt.Errorf("plugin module cannot be Forest itself")
	}
	var mod modfile.File
	if err := mod.AddModuleStmt("github.com/" + id); err != nil {
		return "", err
	}
	if err := mod.AddGoStmt("1.26.0"); err != nil {
		return "", err
	}
	if err := mod.AddRequire(framework, "v"+version.Dependency()); err != nil {
		return "", err
	}
	if dir != "" {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return "", err
		}
		b, err := os.ReadFile(filepath.Join(abs, "go.mod"))
		if err != nil || modfile.ModulePath(b) != framework {
			return "", fmt.Errorf("expected a local %s checkout in --forest-dir", framework)
		}
		if err := mod.AddReplace(framework, "", abs, ""); err != nil {
			return "", err
		}
	}
	data, err := mod.Format()
	return string(data), err
}

func starter(o Options) (manifest.Manifest, error) {
	m := manifest.Manifest{
		SchemaVersion: manifest.Version, ID: o.ID, Version: o.Version, Forest: manifest.MinForest,
		Description: o.Description, Features: slices.Clone(o.Features),
	}
	if m.Version == "" {
		m.Version = "v0.1.0"
	}
	if m.Description == "" {
		m.Description = "A Forest plugin that greets a visitor by name."
	}
	if len(m.Features) == 0 {
		m.Features = []string{"rest", "sdk", "ai", "mcp"}
	}
	if !m.Has("service") {
		m.Features = append(m.Features, "service")
	}
	if (m.Has("graphql") || o.Database != "") && !m.Has("database") {
		m.Features = append(m.Features, "database")
	}
	if m.Has("sdk") && !m.Has("rest") {
		m.Features = append(m.Features, "rest")
	}
	slices.Sort(m.Features)
	a := manifest.Action{
		Name: "lookup", Description: "Return a greeting for a visitor by name.",
		Input:    map[string]manifest.Field{"name": {Type: "string", Description: "Visitor name, for example Timber."}},
		Output:   map[string]manifest.Field{"message": {Type: "string", Description: "Greeting for the visitor."}},
		ReadOnly: true, SDK: m.Has("sdk"), AI: m.Has("ai"), MCP: m.Has("mcp"),
	}
	if m.Has("rest") {
		a.REST = "/plugins/" + m.ID + "/lookup"
	}
	m.Actions = []manifest.Action{a}
	return m, m.Validate()
}

// Files renders source, tests and reviewable migrations without creating files
// or connecting to a database. The same output can be copied into a host module.
func Files(o Options) (map[string]string, error) {
	m, err := starter(o)
	if err != nil {
		return nil, err
	}
	mod, err := moduleFile(m.ID, o.ForestDir)
	if err != nil {
		return nil, err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	out := map[string]string{"go.mod": mod, manifest.Filename: string(raw) + "\n"}
	sdk, err := m.SDKFiles()
	if err != nil {
		return nil, err
	}
	maps.Copy(out, sdk)
	paths := []string{"plugin.go", "plugin_test.go", "README.md"}
	for _, name := range []string{"command", "job", "workflow", "webhook"} {
		if m.Has(name) {
			paths = append(paths, name+".go")
		}
	}
	for _, name := range paths {
		out[name], err = render(name, m)
		if err != nil {
			return nil, err
		}
	}
	if m.Has("database") {
		db, err := SyncDatabase(m, exampleSchema(m, o.Database), nil)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, db)
	}
	return out, nil
}
