package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/generate"
	"github.com/nuulabhq/goforest/cmd/forest/internal/builder"
	"github.com/nuulabhq/goforest/internal/plugincatalog"
	"github.com/nuulabhq/goforest/plugin/manifest"
	"github.com/nuulabhq/goforest/plugin/registry"
	"github.com/nuulabhq/goforest/plugin/scaffold"
	"github.com/nuulabhq/goforest/plugin/security"
)

type pluginCatalog struct {
	source string
	trust  registry.Trust
}

func (catalog pluginCatalog) search(ctx context.Context, query string) ([]registry.Entry, error) {
	if catalog.source != "" {
		entries, err := registry.Search(ctx, catalog.source, query)
		for i, e := range entries {
			entries[i] = e.WithTrust(catalog.trust)
		}
		return entries, err
	}
	bundles, err := plugincatalog.Bundles()
	if err != nil {
		return nil, err
	}
	out := []registry.Entry{}
	for _, b := range bundles {
		if e := b.Entry("official"); e.Matches(query) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (catalog pluginCatalog) resolve(ctx context.Context, ref, dir string) (registry.Bundle, registry.Entry, error) {
	var b registry.Bundle
	var err error
	if dir != "" {
		if catalog.source != "" {
			return b, registry.Entry{}, errors.New("choose --from or --registry")
		}
		b, err = registry.ReadDir(dir)
	} else if catalog.source != "" {
		b, err = registry.Fetch(ctx, catalog.source, ref)
	} else {
		examples, e := plugincatalog.Bundles()
		if e != nil {
			return b, registry.Entry{}, e
		}
		for _, example := range examples {
			m := example.Manifest
			if ref == m.ID || ref == m.ID+"@"+m.Version {
				return example, example.Entry("official"), nil
			}
		}
		return b, registry.Entry{}, fmt.Errorf("unknown built-in plugin %q, select --registry or --from", ref)
	}
	if err != nil {
		return b, registry.Entry{}, err
	}
	if ref != "" && ref != b.Manifest.ID && ref != b.Manifest.ID+"@"+b.Manifest.Version {
		return b, registry.Entry{}, errors.New("plugin identity or version does not match requested package")
	}
	return b, b.Entry("community").WithTrust(catalog.trust), nil
}

func readPluginTrust(path string) (registry.Trust, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, errors.New("expected a trust file up to 1 MiB")
	}
	var pins registry.Trust
	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return nil, errors.New("could not read plugin trust file within limits")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil, errors.New("expected a plugin trust map")
	}
	pins = registry.Trust{}
	for dec.More() {
		key, err := dec.Token()
		ref, ok := key.(string)
		id, v, _ := strings.Cut(ref, "@")
		var digest string
		if err != nil || !ok || !manifest.ValidID(id) || !manifest.ValidVersion(v) || dec.Decode(&digest) != nil || !validPluginHash(digest) {
			return nil, errors.New("expected trust pins mapping publisher/name@vX.Y.Z to lowercase SHA-256")
		}
		if _, exists := pins[ref]; exists {
			return nil, fmt.Errorf("duplicate trust pin %q", ref)
		}
		pins[ref] = digest
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return nil, errors.New("invalid plugin trust map")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("expected one plugin trust map")
	}
	return pins, nil
}

// The build only reads the portable contract. The result can be reviewed
// without compiling or executing an author's Go code.
func pluginOutputs(b registry.Bundle) (map[string]string, error) {
	files, err := b.Manifest.SDKFiles()
	if err != nil {
		return nil, err
	}
	if b.Manifest.Has("database") {
		doc, err := blueprint.Decode([]byte(b.Files["blueprint.json"]))
		if err != nil {
			return nil, err
		}
		db, err := scaffold.SyncDatabase(b.Manifest, *doc, b.Files)
		if err != nil {
			return nil, err
		}
		maps.Copy(files, db)
	}
	return files, nil
}

func pluginSyncEdits(b registry.Bundle) ([]builder.Edit, error) {
	outputs, err := pluginOutputs(b)
	if err != nil {
		return nil, err
	}
	if !b.Manifest.Has("database") && (b.Files["migrations/history.json"] != "" || b.Files["database_gen.go"] != "") {
		return nil, errors.New("keep the database feature while generated database files are present")
	}
	var edits []builder.Edit
	for _, k := range []string{"sdk/actions.json", "sdk/actions.ts", "sdk/forest.generated.ts", "sdk/forest.schema.json"} {
		if old, ok := b.Files[k]; ok {
			if !generatedPluginFile(k, old) {
				return nil, fmt.Errorf("refusing to replace unrecognized file %s, move it aside before syncing", k)
			}
			if _, kept := outputs[k]; !kept {
				edits = append(edits, builder.Edit{Path: k, Before: []byte(old)})
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(outputs)) {
		before, exists := b.Files[key]
		if exists && before == outputs[key] {
			continue
		}
		if exists && key == "database_gen.go" && !strings.HasPrefix(before, "// Code generated by forest plugin sync.") {
			return nil, errors.New("refusing to replace hand-written database_gen.go")
		}
		edit := builder.Edit{Path: key, After: []byte(outputs[key])}
		if exists {
			edit.Before = []byte(before)
		}
		edits = append(edits, edit)
	}
	return edits, nil
}

func generatedPluginFile(path, data string) bool {
	switch path {
	case "sdk/actions.ts":
		return strings.HasPrefix(data, "// Code generated by forest plugin sync.")
	case "sdk/forest.generated.ts":
		return strings.HasPrefix(data, "// Code generated by forest.")
	case "sdk/actions.json":
		var c manifest.Contract
		return json.Unmarshal([]byte(data), &c) == nil && c.SchemaVersion == manifest.Version && manifest.ValidID(c.ID) && c.Actions != nil
	case "sdk/forest.schema.json":
		var c generate.Contract
		return json.Unmarshal([]byte(data), &c) == nil && c.Version == 1 && c.Revision != "" && c.Models != nil
	}
	return false
}

func validPluginHash(digest string) bool {
	return len(digest) == 64 && strings.Trim(digest, "0123456789abcdef") == ""
}
func checkPlugin(b registry.Bundle) error { return checkPluginWithScan(b, b.Scan()) }
func checkPluginWithScan(b registry.Bundle, scan security.Report) error {
	if err := scan.Enforce(false); err != nil {
		return err
	}
	if err := b.Verify(); err != nil {
		return err
	}
	edits, err := pluginSyncEdits(b)
	if err != nil {
		return err
	}
	if len(edits) != 0 {
		return fmt.Errorf("%s has drifted, review forest plugin sync --dry-run", edits[0].Path)
	}
	return nil
}

func pluginSummary(b registry.Bundle, entry registry.Entry, source bool) map[string]any {
	scan := b.Scan()
	out := map[string]any{"entry": entry, "security": scan, "manifest": b.Manifest, "files": slices.Sorted(maps.Keys(b.Files))}
	if source {
		safe := maps.Clone(b.Files)
		for _, finding := range scan.Findings {
			if finding.Code == "source.secret" || finding.Code == "go.secret" {
				safe[finding.File] = "[possible credential omitted]"
			}
		}
		out["source"] = safe
	}
	if mod := b.Files["go.mod"]; mod != "" && scan.Status != security.Block {
		out["go_mod"] = mod
	}
	if b.Manifest.Has("database") {
		out["migration_policy"] = "Review SQL separately. Installation never opens a database."
	}
	return out
}

func pluginChanges(edits []builder.Edit) []string {
	out := []string{}
	for _, e := range edits {
		verb := "update"
		if e.Before == nil {
			verb = "create"
		} else if e.After == nil {
			verb = "remove"
		} else if string(e.Before) == string(e.After) {
			continue
		}
		out = append(out, verb+" "+e.Path)
	}
	return out
}

func installedPluginList(dir string) (any, error) {
	a, err := openPluginApp(dir)
	if err != nil {
		return nil, err
	}
	defer a.root.Close()
	return map[string]any{"mode": "application", "plugins": a.lock.Plugins}, nil
}

type pluginProjectReport struct {
	OK       bool                       `json:"ok"`
	Mode     string                     `json:"mode"`
	Entry    *registry.Entry            `json:"entry,omitempty"`
	Plugins  map[string]installedPlugin `json:"plugins,omitempty"`
	Security map[string]security.Report `json:"security"`
}

func pluginCheckProject(dir string) (*pluginProjectReport, error) {
	result := &pluginProjectReport{OK: true, Mode: "application", Security: map[string]security.Report{}}
	if _, err := os.Lstat(dir + "/" + manifest.Filename); err == nil {
		b, err := registry.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		report := b.Scan()
		if err := checkPluginWithScan(b, report); err != nil {
			return nil, err
		}
		result.Mode = "author"
		entry := b.Entry("local")
		result.Entry = &entry
		result.Security["."] = report
		if _, err = os.Lstat(dir + "/" + pluginLockFile); os.IsNotExist(err) {
			if _, err = os.Lstat(filepath.Join(dir, pluginBase)); os.IsNotExist(err) {
				return result, nil
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	a, err := openPluginApp(dir)
	if err != nil {
		return nil, err
	}
	defer a.root.Close()
	for _, id := range slices.Sorted(maps.Keys(a.sources)) {
		r := a.sources[id].Scan()
		if err := r.Enforce(false); err != nil {
			return nil, fmt.Errorf("%s: %w", id, err)
		}
		result.Security[id] = r
	}
	result.Plugins = a.lock.Plugins
	return result, nil
}

// Check managed source before Forest starts a project build. A missing lock
// with leftover implementation files must also fail closed.
func checkManagedPlugins(dir string) error {
	for _, file := range []string{manifest.Filename, pluginLockFile, pluginBase} {
		_, err := os.Lstat(filepath.Join(dir, file))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if _, err = pluginCheckProject(dir); err != nil {
			return fmt.Errorf("plugin check before running project: %w", err)
		}
		break
	}
	return nil
}
