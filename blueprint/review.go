package blueprint

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Lint lists design decisions that can't be settled from structure alone.
func Lint(d *Document) []string {
	var notes []string
	for name, m := range d.Models {
		if len(m.PrimaryKey) == 0 {
			notes = append(notes, name+": no primary key, API disabled")
		}
		if len(m.Policy.Read) == 0 {
			notes = append(notes, name+": private, no API read policy")
		}
		if _, ok := m.Fields["tenant_id"]; ok && m.Tenant == "" {
			notes = append(notes, name+": tenant_id exists without a tenant scope")
		}
		for _, fk := range m.ForeignKeys {
			indexed := uniqueKey(m, fk.Fields) || prefix(m.PrimaryKey, fk.Fields)
			for _, idx := range m.Indexes {
				indexed = indexed || prefix(idx.Fields, fk.Fields)
			}
			if !indexed {
				notes = append(notes, fmt.Sprintf("%s: consider an index on %s", name, strings.Join(fk.Fields, ", ")))
			}
			if target := d.Models[fk.Model]; target.Tenant != "" && m.Tenant == "" {
				notes = append(notes, fmt.Sprintf("%s: review unscoped reference to %s", name, fk.Model))
			}
		}
	}
	slices.Sort(notes)
	return notes
}
func prefix(haystack, needle []string) bool {
	return len(haystack) >= len(needle) && slices.Equal(haystack[:len(needle)], needle)
}

// Mermaid shows physical foreign keys once, including join tables.
func Mermaid(d *Document) string {
	var b strings.Builder
	b.WriteString("erDiagram\n")
	for _, name := range slices.Sorted(maps.Keys(d.Models)) {
		m := d.Models[name]
		fmt.Fprintf(&b, "    %s {\n", name)
		for _, k := range slices.Sorted(maps.Keys(m.Fields)) {
			f := m.Fields[k]
			var tags []string
			if slices.Contains(m.PrimaryKey, k) {
				tags = append(tags, "PK")
			}
			for _, fk := range m.ForeignKeys {
				if slices.Contains(fk.Fields, k) {
					tags = append(tags, "FK")
					break
				}
			}
			if f.Unique {
				tags = append(tags, "UK")
			}
			t, _, _ := strings.Cut(f.Type, "(")
			fmt.Fprintf(&b, "        %s %s%s\n", t, k, strings.TrimRight(" "+strings.Join(tags, ", "), " "))
		}
		b.WriteString("    }\n")
		for _, fk := range m.ForeignKeys {
			parent, child := "||", "o{"
			for _, k := range fk.Fields {
				if m.Fields[k].Nullable {
					parent = "|o"
				}
			}
			if uniqueKey(m, fk.Fields) {
				child = "o|"
			}
			fmt.Fprintf(&b, "    %s %s--%s %s : \"%s\"\n", fk.Model, parent, child, name, strings.Join(fk.Fields, ", "))
		}
	}
	return b.String()
}
