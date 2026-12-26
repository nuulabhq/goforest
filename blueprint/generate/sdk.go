package generate

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/api"
)

type clientRelation struct {
	Model string `json:"model"`
	Many  bool   `json:"many"`
}

// Client metadata is an allowlist. Never ship schema defaults, credentials,
// private fields or role grants to the browser.
type resource struct {
	Table     string                    `json:"table"`
	Fields    []string                  `json:"fields"`
	Keys      []string                  `json:"keys"`
	Writable  []string                  `json:"writable"`
	CanCreate bool                      `json:"canCreate"`
	Relations map[string]clientRelation `json:"relations"`
}

func (p project) resources() map[string]resource {
	out := map[string]resource{}
	for _, name := range p.Names {
		m := p.Doc.Models[name]
		if !api.CanRead(m) {
			continue
		}
		r := resource{Table: m.Table, Fields: m.Policy.Fields, CanCreate: api.CanCreate(m), Relations: map[string]clientRelation{}, Keys: []string{}, Writable: []string{}}
		if !slices.ContainsFunc(m.PrimaryKey, func(k string) bool { return !slices.Contains(r.Fields, k) }) {
			r.Keys = m.PrimaryKey
		}
		if api.CanWrite(m) {
			r.Writable = m.Policy.Writable
		}
		for key, rel := range m.Relations {
			if api.CanRead(p.Doc.Models[rel.Model]) {
				r.Relations[key] = clientRelation{rel.Model, toMany(rel)}
			}
		}
		out[name] = r
	}
	return out
}

func tsType(f blueprint.Field) string {
	t := "string"
	switch kind(f) {
	case "int", "float":
		t = "number"
	case "bigint":
		t = "number | string"
	case "bool":
		t = "boolean"
	case "json":
		t = "unknown"
	case "enum":
		if len(f.Enum) > 0 {
			values := make([]string, len(f.Enum))
			for i, v := range f.Enum {
				b, _ := json.Marshal(v)
				values[i] = string(b)
			}
			t = strings.Join(values, " | ")
		}
	}
	if f.Nullable {
		t += " | null"
	}
	return t
}

func (p project) client() (string, string, error) {
	resources := p.resources()
	config, err := json.MarshalIndent(resources, "", "  ")
	if err != nil {
		return "", "", err
	}
	js, err := assets.ReadFile("templates/forest.js")
	if err != nil {
		return "", "", err
	}
	client := fmt.Sprintf("%sexport const resources = %s;\nconst useREST = %t;\n%s", generated, config, p.Doc.REST, js)
	var types strings.Builder
	types.WriteString(generated + `export type ID = string | number;
export interface Page<T> { items: T[]; limit: number; offset: number; has_more: boolean }
export interface Query<T> { limit?: number; offset?: number; sort?: string; filter?: Partial<T> }
export interface ClientOptions { baseURL?: string; token?: string | (() => string); fetch?: typeof fetch }
export interface Resource {
  table: string; fields: string[]; keys: string[]; writable: string[]; canCreate: boolean;
  relations: Record<string, { model: string; many: boolean }>;
}
export const resources: Record<keyof Models, Resource>;
`)
	for _, section := range []string{"Models", "Inputs"} {
		fmt.Fprintf(&types, "export interface %s {\n", section)
		for _, name := range keys(resources) {
			m, r := p.Doc.Models[name], resources[name]
			fields := r.Fields
			if section == "Inputs" {
				fields = r.Writable
			}
			if len(fields) == 0 {
				continue
			}
			fmt.Fprintf(&types, "  %s: {\n", name)
			for _, col := range fields {
				f := m.Fields[col]
				optional := ""
				if section == "Inputs" && (f.Nullable || f.Default != "") {
					optional = "?"
				}
				fmt.Fprintf(&types, "    %s%s: %s;\n", col, optional, tsType(f))
			}
			types.WriteString("  };\n")
		}
		types.WriteString("}\n")
	}
	types.WriteString("export interface ForestClient {\n")
	for _, name := range keys(resources) {
		r := resources[name]
		row := fmt.Sprintf("Models[%q]", name)
		input := fmt.Sprintf("Inputs[%q]", name)
		fmt.Fprintf(&types, "  %s: {\n    list(params?: Query<%s>): Promise<Page<%s>>;\n    get(id: ID): Promise<%s | null>;\n", name, row, row, row)
		if r.CanCreate {
			fmt.Fprintf(&types, "    create(input: %s): Promise<%s>;\n", input, row)
		}
		if len(r.Writable) > 0 {
			fmt.Fprintf(&types, "    update(id: ID, input: Partial<%s>): Promise<%s>;\n    delete(id: ID): Promise<void>;\n", input, row)
		}
		types.WriteString("    relations: {\n")
		for _, rel := range keys(r.Relations) {
			target := r.Relations[rel]
			if target.Many {
				fmt.Fprintf(&types, "      %s(id: ID, params?: Query<Models[%q]>): Promise<Page<Models[%q]>>;\n", rel, target.Model, target.Model)
			} else {
				fmt.Fprintf(&types, "      %s(id: ID): Promise<Models[%q] | null>;\n", rel, target.Model)
			}
		}
		types.WriteString("    };\n  };\n")
	}
	types.WriteString("}\nexport function createClient(options?: ClientOptions): ForestClient;\n")
	return client, types.String(), nil
}
