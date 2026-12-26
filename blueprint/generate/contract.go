package generate

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/nuulabhq/goforest/blueprint"
)

// Contract is the public wire surface. It deliberately excludes storage defaults,
// policy rules, private keys and columns unavailable to the client.
type Contract struct {
	Version  int                    `json:"version"`
	Revision string                 `json:"revision"`
	REST     bool                   `json:"rest"`
	GraphQL  bool                   `json:"graphql"`
	Models   map[string]PublicModel `json:"models"`
}
type PublicModel struct {
	Table     string                    `json:"table"`
	Fields    map[string]PublicField    `json:"fields"`
	Keys      []string                  `json:"keys"`
	Writable  []string                  `json:"writable"`
	CanCreate bool                      `json:"canCreate"`
	Relations map[string]PublicRelation `json:"relations"`
}
type PublicField struct {
	Type     string   `json:"type"`
	Nullable bool     `json:"nullable,omitempty"`
	Optional bool     `json:"optional,omitempty"`
	Enum     []string `json:"enum,omitempty"`
}
type PublicRelation struct {
	Model string `json:"model"`
	Many  bool   `json:"many"`
}

// Describe derives a deterministic contract from the exact same allowlists as
// the generated REST/GraphQL client.
func Describe(doc blueprint.Document) (Contract, error) {
	if err := blueprint.Validate(&doc); err != nil {
		return Contract{}, err
	}
	c := Contract{Version: 1, REST: doc.REST, GraphQL: doc.GraphQL, Models: map[string]PublicModel{}}
	for name, r := range (project{Doc: doc, Names: keys(doc.Models)}).resources() {
		m := PublicModel{Table: r.Table, Fields: map[string]PublicField{}, Keys: r.Keys, Writable: slices.Clone(r.Writable), CanCreate: r.CanCreate, Relations: map[string]PublicRelation{}}
		slices.Sort(m.Writable)
		for _, k := range r.Fields {
			f := doc.Models[name].Fields[k]
			m.Fields[k] = PublicField{Type: kind(f), Nullable: f.Nullable, Optional: f.Nullable || f.Default != "", Enum: slices.Clone(f.Enum)}
		}
		for alias, relation := range r.Relations {
			m.Relations[alias] = PublicRelation(relation)
		}
		c.Models[name] = m
	}
	b, err := json.Marshal(c)
	if err != nil {
		return Contract{}, err
	}
	c.Revision = fmt.Sprintf("%x", sha256.Sum256(b))
	return c, nil
}

// ContractFiles returns framework-agnostic descriptors and TypeScript literal
// types. These files do not import a framework or require a package registry.
func ContractFiles(d blueprint.Document) (map[string]string, error) {
	c, err := Describe(d)
	if err != nil {
		return nil, err
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return nil, err
	}
	return map[string]string{
		"sdk/forest.schema.json":  string(raw) + "\n",
		"sdk/forest.generated.ts": generated + "export const schema = " + string(raw) + " as const\nexport type Database = typeof schema\n",
	}, nil
}

type ContractChanges struct {
	Added    []string `json:"added,omitempty"`
	Breaking []string `json:"breaking,omitempty"`
}

// Compare flags removed capabilities, shape changes and new required inputs.
func Compare(before, after Contract) ContractChanges {
	var diff ContractChanges
	removed := func(s string) { diff.Breaking = append(diff.Breaking, s) }
	added := func(s string) { diff.Added = append(diff.Added, s) }
	if before.REST && !after.REST {
		removed("REST disabled")
	}
	if before.GraphQL && !after.GraphQL {
		removed("GraphQL disabled")
	}
	if !before.REST && after.REST {
		added("REST")
	}
	if !before.GraphQL && after.GraphQL {
		added("GraphQL")
	}
	for name, prev := range before.Models {
		m, ok := after.Models[name]
		if !ok {
			removed(name + " removed")
			continue
		}
		if m.Table != prev.Table || !slices.Equal(m.Keys, prev.Keys) {
			removed(name + " path or key changed")
		}
		if prev.CanCreate && !m.CanCreate {
			removed(name + " create disabled")
		} else if !prev.CanCreate && m.CanCreate {
			added(name + " create")
		}
		if len(prev.Writable) > 0 && len(m.Writable) == 0 {
			removed(name + " update and delete disabled")
		}
		for col, f := range prev.Fields {
			next, ok := m.Fields[col]
			label := name + "." + col
			if !ok {
				removed(label + " removed")
				continue
			}
			if f.Type != next.Type || !slices.Equal(f.Enum, next.Enum) || f.Nullable != next.Nullable || f.Optional && !next.Optional {
				removed(label + " type or requirement changed")
			}
			if slices.Contains(prev.Writable, col) && !slices.Contains(m.Writable, col) {
				removed(label + " no longer writable")
			}
		}
		for col, f := range m.Fields {
			if _, ok := prev.Fields[col]; !ok {
				added(name + "." + col)
			}
			if !slices.Contains(prev.Writable, col) && slices.Contains(m.Writable, col) {
				if prev.CanCreate && m.CanCreate && !f.Optional {
					removed(name + "." + col + " now required on create")
				} else {
					added(name + "." + col + " writable")
				}
			}
		}
		for key, rel := range prev.Relations {
			if m.Relations[key] != rel {
				removed(name + "." + key + " relation removed or changed")
			}
		}
		for key := range m.Relations {
			if _, ok := prev.Relations[key]; !ok {
				added(name + "." + key + " relation")
			}
		}
	}
	for name := range maps.Keys(after.Models) {
		if _, ok := before.Models[name]; !ok {
			added(name)
		}
	}
	slices.Sort(diff.Added)
	slices.Sort(diff.Breaking)
	return diff
}
