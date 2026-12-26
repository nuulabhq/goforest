package blueprint

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"
)

const MaxBytes = 2 << 20

var (
	ident         = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,62}$`)
	modelID       = regexp.MustCompile(`^[A-Z][A-Za-z0-9_]{0,62}$`)
	acronym       = regexp.MustCompile(`([A-Z]+)([A-Z][a-z])`)
	camel         = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	relationShort = regexp.MustCompile(`^(hasOne|hasMany|belongsTo|manyToMany)\(([A-Za-z][A-Za-z0-9_]*)\)$`)
)

func Snake(s string) string {
	return strings.ToLower(camel.ReplaceAllString(acronym.ReplaceAllString(s, "${1}_${2}"), "${1}_${2}"))
}

func singular(name string) string {
	switch {
	case strings.HasSuffix(name, "ies"):
		return strings.TrimSuffix(name, "ies") + "y"
	case strings.HasSuffix(name, "sses"), strings.HasSuffix(name, "xes"), strings.HasSuffix(name, "ches"), strings.HasSuffix(name, "shes"), strings.HasSuffix(name, "tuses"), strings.HasSuffix(name, "buses"):
		return strings.TrimSuffix(name, "es")
	case strings.HasSuffix(name, "s") && !strings.HasSuffix(name, "ss") && !strings.HasSuffix(name, "us") && !strings.HasSuffix(name, "is"):
		return strings.TrimSuffix(name, "s")
	default:
		return name
	}
}

// ModelName turns a conventional physical table name into a Go identifier.
func ModelName(table string) string {
	var out strings.Builder
	for _, w := range strings.FieldsFunc(singular(Snake(table)), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(w) > 0 {
			out.WriteString(strings.ToUpper(w[:1]) + w[1:])
		}
	}
	return out.String()
}

func plural(s string) string {
	switch {
	case strings.HasSuffix(s, "y") && len(s) > 1 && !strings.ContainsRune("aeiou", rune(s[len(s)-2])):
		return s[:len(s)-1] + "ies"
	case strings.HasSuffix(s, "s"), strings.HasSuffix(s, "x"), strings.HasSuffix(s, "ch"), strings.HasSuffix(s, "sh"):
		return s + "es"
	}
	return s + "s"
}

// IsSensitive recognizes common credential names even when fields use camel case.
func IsSensitive(name string) bool {
	flat := strings.ReplaceAll(Snake(name), "_", "")
	for _, part := range []string{"password", "passwd", "passphrase", "secret", "apikey", "privatekey", "token", "credential", "passwordhash", "authhash", "resethash", "sessionkey", "signingkey", "salt", "cardnumber", "securitycode", "totp", "recoverycode", "nationalid"} {
		if strings.Contains(flat, part) {
			return true
		}
	}
	return slices.Contains([]string{"pwd", "pin", "ssn", "cvv", "cvc", "hash", "otp", "pan"}, flat)
}

// Decode accepts JSON or YAML. YAML aliases, merge keys, unknown properties,
// duplicate keys and extra documents are rejected before any generation.
func Decode(data []byte) (*Document, error) {
	if len(data) == 0 || len(data) > MaxBytes {
		return nil, errors.New("blueprint must be between 1 byte and 2 MiB")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var node yaml.Node
	if err := dec.Decode(&node); err != nil || len(node.Content) != 1 || node.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("expected a YAML or JSON blueprint object")
	}
	if dec.Decode(new(yaml.Node)) != io.EOF {
		return nil, errors.New("expected one blueprint document")
	}
	if err := checkNode(&node, 0); err != nil {
		return nil, err
	}
	var doc Document
	normalized, err := yaml.Marshal(&node)
	if err != nil {
		return nil, errors.New("invalid blueprint syntax")
	}
	strict := yaml.NewDecoder(bytes.NewReader(normalized))
	strict.KnownFields(true)
	if err := strict.Decode(&doc); err != nil {
		return nil, fmt.Errorf("invalid blueprint: %w", err)
	}
	if err := Normalize(&doc); err != nil {
		return nil, err
	}
	if err := Validate(&doc); err != nil {
		return nil, err
	}
	return &doc, nil
}

func checkNode(n *yaml.Node, depth int) error {
	if depth > 18 || n.Anchor != "" || n.Kind == yaml.AliasNode || n.ShortTag() == "!!merge" {
		return fmt.Errorf("line %d: aliases, merges and deeply nested values are not allowed", n.Line)
	}
	if n.Kind == yaml.MappingNode {
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || k.ShortTag() != "!!str" || seen[k.Value] {
				return fmt.Errorf("line %d: duplicate or invalid key", k.Line)
			}
			seen[k.Value] = true
		}
	}
	for _, v := range n.Content {
		if err := checkNode(v, depth+1); err != nil {
			return err
		}
	}
	// Expand the shorthand before strict decoding, preserving KnownFields for objects.
	if depth == 3 && n.Kind == yaml.MappingNode {
		for i := 0; i < len(n.Content); i += 2 {
			kind, items := n.Content[i].Value, n.Content[i+1]
			if (kind != "fields" && kind != "relations") || items.Kind != yaml.MappingNode {
				continue
			}
			for j := 1; j < len(items.Content); j += 2 {
				v := items.Content[j]
				if v.Kind != yaml.ScalarNode {
					continue
				}
				s := v.Value
				if kind == "fields" {
					if err := v.Encode(Field{Type: s}); err != nil {
						return err
					}
				} else {
					parts := relationShort.FindStringSubmatch(s)
					if parts == nil {
						return fmt.Errorf("invalid shorthand for relation %s", items.Content[j-1].Value)
					}
					if err := v.Encode(Relation{Kind: parts[1], Model: parts[2]}); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func canonicalField(f Field) Field {
	t := strings.TrimSpace(f.Type)
	if strings.HasPrefix(t, "enum(") && strings.HasSuffix(t, ")") {
		f.Enum = strings.Split(t[5:len(t)-1], ",")
		for i := range f.Enum {
			f.Enum[i] = strings.TrimSpace(f.Enum[i])
		}
		t = "enum"
	}
	switch t = strings.ToLower(t); t {
	case "integer", "int32":
		t = "int"
	case "int64":
		t = "bigint"
	case "boolean":
		t = "bool"
	case "float64", "double":
		t = "float"
	case "timestamp", "time":
		t = "datetime"
	case "binary", "blob":
		t = "bytes"
	}
	f.Type = t
	return f
}

func reference(from *Model, column, model string, to Model, ref string, unique bool) error {
	f, ok := to.Fields[ref]
	if !ok {
		return fmt.Errorf("%s has no field %s", model, ref)
	}
	if prev, ok := from.Fields[column]; !ok {
		from.Fields[column] = Field{Type: f.Type, Unique: unique}
	} else if unique && !uniqueKey(*from, []string{column}) {
		prev.Unique = true
		from.Fields[column] = prev
	}
	for _, fk := range from.ForeignKeys {
		if len(fk.Fields) == 1 && fk.Fields[0] == column {
			if fk.Model != model || !slices.Equal(fk.References, []string{ref}) {
				return fmt.Errorf("conflicting foreign key on %s", column)
			}
			return nil
		}
	}
	from.ForeignKeys = append(from.ForeignKeys, ForeignKey{Fields: []string{column}, Model: model, References: []string{ref}})
	return nil
}

// Normalize expands conventional tables, IDs and foreign keys. An inspected
// table with no primary key stays keyless. It is never given a fictional id.
func Normalize(d *Document) error {
	if d == nil {
		return errors.New("missing blueprint")
	}
	if d.Version == 0 {
		d.Version = 1
	}
	if d.Name == "" {
		d.Name = "app"
	}
	if d.Database == "" {
		d.Database = "sqlite"
	}
	if len(d.Models) > 256 {
		return errors.New("at most 256 models per blueprint")
	}
	for _, name := range slices.Sorted(maps.Keys(d.Models)) {
		m := d.Models[name]
		shorthand := m.Table == ""
		if shorthand {
			m.Table = plural(Snake(name))
		}
		if m.Fields == nil {
			m.Fields = map[string]Field{}
		}
		if m.Relations == nil {
			m.Relations = map[string]Relation{}
		}
		if len(m.PrimaryKey) == 0 && shorthand {
			if _, ok := m.Fields["id"]; !ok {
				m.Fields["id"] = Field{Type: "bigint", AutoIncrement: true}
			}
			m.PrimaryKey = []string{"id"}
		}
		for k, f := range m.Fields {
			f = canonicalField(f)
			f.Sensitive = f.Sensitive || IsSensitive(k)
			m.Fields[k] = f
		}
		d.Models[name] = m
	}
	for _, name := range slices.Sorted(maps.Keys(d.Models)) {
		for _, alias := range slices.Sorted(maps.Keys(d.Models[name].Relations)) {
			m := d.Models[name]
			r := m.Relations[alias]
			target, ok := d.Models[r.Model]
			if !ok {
				return fmt.Errorf("%s.%s refers to unknown model %s", name, alias, r.Model)
			}
			if r.Kind == "manyToMany" {
				if len(m.PrimaryKey) != 1 || len(target.PrimaryKey) != 1 {
					return fmt.Errorf("%s.%s needs single-column primary keys", name, alias)
				}
				if r.ForeignKey == "" {
					r.ForeignKey = Snake(name) + "_id"
				}
				if r.JoinKey == "" {
					r.JoinKey = Snake(r.Model) + "_id"
				}
				if r.Through == "" {
					names := []string{name, r.Model}
					slices.Sort(names)
					r.Through = strings.Join(names, "")
					if _, exists := d.Models[r.Through]; !exists {
						join := Model{Table: Snake(r.Through), Fields: map[string]Field{}, PrimaryKey: []string{r.ForeignKey, r.JoinKey}, Relations: map[string]Relation{}}
						if err := reference(&join, r.ForeignKey, name, m, m.PrimaryKey[0], false); err != nil {
							return err
						}
						if err := reference(&join, r.JoinKey, r.Model, target, target.PrimaryKey[0], false); err != nil {
							return err
						}
						d.Models[r.Through] = join
					}
				}
				m.Relations[alias] = r
				continue
			}
			if r.Kind != "belongsTo" && r.Kind != "hasOne" && r.Kind != "hasMany" {
				return fmt.Errorf("%s.%s has unknown relation kind", name, alias)
			}
			child, parent := r.Model, name
			if r.Kind == "belongsTo" {
				child, parent = name, r.Model
			}
			src, dest := d.Models[child], d.Models[parent]
			if r.ForeignKey == "" {
				r.ForeignKey = Snake(parent) + "_id"
				if r.Kind == "belongsTo" {
					r.ForeignKey = Snake(alias) + "_id"
				}
			}
			if r.References == "" {
				if len(dest.PrimaryKey) != 1 {
					return fmt.Errorf("%s.%s needs an explicit referenced column", name, alias)
				}
				r.References = dest.PrimaryKey[0]
			}
			if err := reference(&src, r.ForeignKey, parent, dest, r.References, r.Kind == "hasOne"); err != nil {
				return fmt.Errorf("%s.%s: %w", name, alias, err)
			}
			d.Models[child] = src
			m.Relations[alias] = r
		}
	}
	for _, name := range slices.Sorted(maps.Keys(d.Models)) {
		m := d.Models[name]
		for _, fk := range m.ForeignKeys {
			target, ok := d.Models[fk.Model]
			if !ok || len(fk.Fields) != 1 || len(fk.References) != 1 {
				continue
			}
			col, ref := fk.Fields[0], fk.References[0]
			addInverse(m, strings.TrimSuffix(col, "_id"), Relation{Kind: "belongsTo", Model: fk.Model, ForeignKey: col, References: ref})
			k, alias := "hasMany", m.Table
			if uniqueKey(m, []string{col}) {
				k = "hasOne"
				alias = Snake(name)
			}
			addInverse(target, alias, Relation{Kind: k, Model: name, ForeignKey: col, References: ref})
		}
	}
	return nil
}

func addInverse(m Model, alias string, r Relation) {
	if alias == "" {
		return
	}
	for _, x := range m.Relations {
		if x.Kind == r.Kind && x.Model == r.Model && x.ForeignKey == r.ForeignKey {
			return
		}
	}
	if _, ok := m.Fields[alias]; ok {
		return
	}
	if _, ok := m.Relations[alias]; ok {
		alias += "_by_" + r.ForeignKey
	}
	if _, ok := m.Relations[alias]; !ok {
		m.Relations[alias] = r
	}
}
