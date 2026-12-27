package scaffold

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/api"
	"github.com/nuulabhq/goforest/blueprint/dbschema"
	"github.com/nuulabhq/goforest/blueprint/generate"
	"github.com/nuulabhq/goforest/plugin/manifest"
)

func exampleSchema(m manifest.Manifest, dialect string) blueprint.Document {
	return blueprint.Document{
		Version: 1, Name: m.ID, Database: dialect, REST: m.Has("rest"), GraphQL: m.Has("graphql"),
		Models: map[string]blueprint.Model{
			"Collection": {
				Fields:    map[string]blueprint.Field{"name": {Type: "string"}},
				Relations: map[string]blueprint.Relation{"items": {Kind: "hasMany", Model: "Item"}},
				Policy:    blueprint.Policy{Read: []string{"reader", "editor"}, Write: []string{"editor"}, Fields: []string{"id", "name"}, Writable: []string{"name"}},
			},
			"Item": {
				Fields: map[string]blueprint.Field{"name": {Type: "string"}},
				Policy: blueprint.Policy{Read: []string{"reader", "editor"}, Write: []string{"editor"}, Fields: []string{"id", "collection_id", "name"}, Writable: []string{"collection_id", "name"}},
			},
		},
	}
}

func prepareDocument(m manifest.Manifest, doc blueprint.Document) (*blueprint.Document, error) {
	// Decode a private copy to normalize shorthand without mutating caller data.
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	d, err := blueprint.Decode(b)
	if err != nil {
		return nil, err
	}
	if d.REST && !m.Has("rest") || d.GraphQL && !m.Has("graphql") {
		return nil, fmt.Errorf("declare each blueprint API in %s features first", manifest.Filename)
	}
	prefix := m.DatabasePrefix()
	qualify := func(name string) string {
		if strings.HasPrefix(name, prefix) {
			return name
		}
		return prefix + name
	}
	for key, model := range d.Models {
		model.Table = qualify(model.Table)
		if strings.EqualFold(model.Table, prefix+"migrations") {
			return nil, fmt.Errorf("reserved plugin migrations table")
		}
		for j := range model.Indexes {
			model.Indexes[j].Name = qualify(model.Indexes[j].Name)
		}
		d.Models[key] = model
	}
	if err := blueprint.Validate(d); err != nil {
		return nil, err
	}
	if d.GraphQL {
		if _, err := api.SDL(*d); err != nil {
			return nil, err
		}
	}
	return d, nil
}

const historyFile = "migrations/history.json"

type migration struct {
	Version string
	dbschema.Plan
}

type database struct {
	ID, HistoryTable, SchemaHash string
	Document                     *blueprint.Document
	Steps                        []migration
}

// SyncDatabase returns a complete, deterministic set of database files for
// a plugin. Pass nil previous for a new plugin. Re-derive each historical
// migration from its schema snapshot and compare the review SQL byte for
// byte before appending any new step. Never run SQL during generation.
func SyncDatabase(m manifest.Manifest, doc blueprint.Document, previous map[string]string) (map[string]string, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if !m.Has("database") {
		return nil, fmt.Errorf("database feature is required")
	}
	next, err := prepareDocument(m, doc)
	if err != nil {
		return nil, err
	}
	var history []blueprint.Document
	if raw, ok := previous[historyFile]; ok {
		if len(raw) > blueprint.MaxBytes || json.Unmarshal([]byte(raw), &history) != nil || len(history) == 0 || len(history) > 128 {
			return nil, fmt.Errorf("invalid %s", historyFile)
		}
		// Preserve the exact generated record. In particular, two different
		// consumers must never interpret duplicate JSON keys differently.
		canonical, err := json.MarshalIndent(history, "", "  ")
		if err != nil || strings.ReplaceAll(raw, "\r\n", "\n") != string(canonical)+"\n" {
			return nil, fmt.Errorf("restore the generated %s before syncing", historyFile)
		}
	} else if _, exists := previous["database_gen.go"]; exists {
		return nil, fmt.Errorf("restore missing %s before syncing", historyFile)
	}

	db := database{ID: m.ID, HistoryTable: m.DatabasePrefix() + "migrations", Document: next}
	out := map[string]string{}
	var prior *blueprint.Document
	for i := 0; i <= len(history); i++ {
		target := next
		if i < len(history) {
			target = &history[i]
			if err := blueprint.Validate(target); err != nil {
				return nil, fmt.Errorf("invalid migration %d: %w", i+1, err)
			}
			for _, model := range target.Models {
				if !strings.HasPrefix(model.Table, m.DatabasePrefix()) || strings.EqualFold(model.Table, db.HistoryTable) {
					return nil, fmt.Errorf("migration %d includes a table outside this plugin", i+1)
				}
			}
		}
		plan, err := dbschema.Diff(prior, target)
		if err != nil {
			return nil, err
		}
		if plan.Destructive || len(plan.Blocked) > 0 {
			return nil, fmt.Errorf("manual migration required: %s", strings.Join(plan.Blocked, ", "))
		}
		// A policy-only edit changes the API without adding an empty migration.
		if len(plan.Up) == 0 && i == len(history) {
			break
		}
		if len(plan.Up) == 0 || len(plan.Down) == 0 {
			return nil, fmt.Errorf("expected a reversible migration at step %d", i+1)
		}
		v := fmt.Sprintf("%03d", i+1)
		path := "migrations/" + v + ".sql"
		out[path] = plan.SQL()
		if i < len(history) && previous[path] == "" {
			return nil, fmt.Errorf("missing migration %s", path)
		}
		db.Steps = append(db.Steps, migration{v, plan})
		prior = target
	}
	for path := range previous {
		if strings.HasPrefix(path, "migrations/") && strings.HasSuffix(path, ".sql") {
			if sql, ok := out[path]; !ok || sql != strings.ReplaceAll(previous[path], "\r\n", "\n") {
				return nil, fmt.Errorf("unexpected or modified migration %s", path)
			}
		}
	}
	if len(db.Steps) > len(history) {
		history = append(history, *next)
	}
	if len(history) > 128 {
		return nil, fmt.Errorf("too many plugin migrations")
	}
	for path, value := range map[string]any{"blueprint.json": next, historyFile: history} {
		data, err := json.MarshalIndent(value, "", "  ")
		if err != nil || len(data) >= blueprint.MaxBytes {
			return nil, fmt.Errorf("cannot encode %s within blueprint size limit", path)
		}
		out[path] = string(data) + "\n"
	}
	db.SchemaHash = fmt.Sprintf("%x", sha256.Sum256([]byte(out["blueprint.json"])))
	out["database_gen.go"], err = render("database_gen.go", db)
	if err != nil {
		return nil, err
	}
	if m.Has("sdk") && (next.REST || next.GraphQL) {
		contracts, err := generate.ContractFiles(*next)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, contracts)
	}
	return out, nil
}
