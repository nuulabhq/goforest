package blueprint

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	roleRE    = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.:-]{0,62}$")
	decimalRE = regexp.MustCompile(`^decimal\(([1-9][0-9]?),([0-9]{1,2})\)$`)
)

func uniqueKey(m Model, key []string) bool {
	if len(key) == 0 {
		return false
	}
	if slices.Equal(m.PrimaryKey, key) || len(key) == 1 && m.Fields[key[0]].Unique {
		return true
	}
	for _, idx := range m.Indexes {
		if idx.Unique && slices.Equal(idx.Fields, key) {
			return true
		}
	}
	return false
}

func validType(f Field) bool {
	switch f.Type {
	case "enum":
		if len(f.Enum) == 0 || len(f.Enum) > 512 {
			return false
		}
		seen := map[string]bool{}
		for _, v := range f.Enum {
			if v == "" || len(v) > 255 || seen[v] || strings.ContainsAny(v, "\r\n\x00\\") {
				return false
			}
			seen[v] = true
		}
		return true
	case "string", "text", "int", "bigint", "float", "decimal", "bool", "datetime", "date", "uuid", "json", "bytes":
		return len(f.Enum) == 0
	}
	if match := decimalRE.FindStringSubmatch(f.Type); match != nil {
		p, _ := strconv.Atoi(match[1])
		s, _ := strconv.Atoi(match[2])
		return len(f.Enum) == 0 && p <= 65 && s <= p && s <= 30
	}
	return false
}

func columns(m Model, keys []string) bool {
	seen := map[string]bool{}
	for _, k := range keys {
		if _, ok := m.Fields[k]; !ok || seen[k] {
			return false
		}
		seen[k] = true
	}
	return len(keys) > 0
}

func validatePolicy(m Model) error {
	p := m.Policy
	if _, ok := m.Fields["tenant_id"]; ok && m.Tenant == "" && len(p.Read) > 0 {
		return errors.New("set a tenant scope before exposing a table with tenant_id")
	}
	if m.Tenant != "" {
		f, ok := m.Fields[m.Tenant]
		if !ok || f.Nullable || f.Sensitive || !slices.Contains([]string{"string", "uuid", "int", "bigint", "text"}, f.Type) {
			return errors.New("tenant requires a non-null identifier")
		}
		if slices.Contains(p.Read, "public") {
			return errors.New("tenant data cannot be public")
		}
	}
	for _, role := range append(slices.Clone(p.Read), p.Write...) {
		if !roleRE.MatchString(role) {
			return errors.New("invalid role")
		}
	}
	if slices.Contains(p.Write, "public") {
		return errors.New("public writes are forbidden")
	}
	if len(p.Read) > 0 && (len(m.PrimaryKey) == 0 || !columns(m, p.Fields)) {
		return errors.New("reads require a primary key and an explicit list of fields")
	}
	if len(p.Write) > 0 && (len(p.Read) == 0 || !columns(m, p.Writable)) {
		return errors.New("writes require read access and explicit writable fields")
	}
	for _, role := range p.Write {
		if !slices.Contains(p.Read, "public") && !slices.Contains(p.Read, role) {
			return fmt.Errorf("writer %s requires read access", role)
		}
	}
	for _, k := range append(slices.Clone(p.Fields), p.Writable...) {
		f, ok := m.Fields[k]
		if !ok || IsSensitive(k) || f.Sensitive {
			return fmt.Errorf("unknown or sensitive field %s in policy", k)
		}
		if slices.Contains(p.Writable, k) && (k == m.Tenant || f.Generated || f.AutoIncrement || slices.Contains(m.PrimaryKey, k) || !slices.Contains(p.Fields, k)) {
			return fmt.Errorf("%s cannot be writable", k)
		}
	}
	return nil
}

func fkMatches(m Model, field, parent, ref string) bool {
	for _, fk := range m.ForeignKeys {
		if fk.Model == parent && slices.Equal(fk.Fields, []string{field}) && slices.Equal(fk.References, []string{ref}) {
			return true
		}
	}
	return false
}

func validRelation(d *Document, name string, r Relation) bool {
	m, t := d.Models[name], d.Models[r.Model]
	switch r.Kind {
	case "belongsTo":
		return fkMatches(m, r.ForeignKey, r.Model, r.References)
	case "hasMany", "hasOne":
		return fkMatches(t, r.ForeignKey, name, r.References) && (r.Kind != "hasOne" || uniqueKey(t, []string{r.ForeignKey}))
	case "manyToMany":
		j := d.Models[r.Through]
		return len(m.PrimaryKey) == 1 && len(t.PrimaryKey) == 1 && r.ForeignKey != r.JoinKey && fkMatches(j, r.ForeignKey, name, m.PrimaryKey[0]) && fkMatches(j, r.JoinKey, r.Model, t.PrimaryKey[0])
	}
	return false
}

// IsReservedTable reports whether a physical table belongs to Forest itself.
// Use the same case-insensitive check for catalog imports and hand-written
// plans so a model alias cannot expose framework state on any dialect.
func IsReservedTable(table string) bool {
	switch strings.ToLower(table) {
	case "forest_idempotency_keys", "forest_blueprint_migrations", "forest_orm_migrations",
		"forest_sdk_accounts", "forest_sdk_mail", "forest_sdk_sessions":
		return true
	}
	return false
}

func validateModel(d *Document, name string, m Model) error {
	if !modelID.MatchString(name) || !ident.MatchString(m.Table) || len(m.Fields) == 0 || len(m.Fields) > 512 || len(m.Relations) > 512 {
		return errors.New("invalid name, table or field count")
	}
	if IsReservedTable(m.Table) {
		return fmt.Errorf("reserved Forest table %q", m.Table)
	}
	if len(m.PrimaryKey) > 0 && !columns(m, m.PrimaryKey) {
		return errors.New("invalid primary key")
	}
	seen := map[string]bool{}
	for _, k := range slices.Sorted(maps.Keys(m.Fields)) {
		f := m.Fields[k]
		if !ident.MatchString(k) || seen[strings.ToLower(k)] || !validType(f) {
			return fmt.Errorf("invalid field %s or type %q", k, f.Type)
		}
		seen[strings.ToLower(k)] = true
		if f.AutoIncrement && (!(f.Type == "int" || f.Type == "bigint") || !slices.Contains(m.PrimaryKey, k) || f.Nullable) {
			return fmt.Errorf("invalid auto increment field %s", k)
		}
	}
	for _, idx := range m.Indexes {
		if !ident.MatchString(idx.Name) || !columns(m, idx.Fields) {
			return fmt.Errorf("invalid index %q", idx.Name)
		}
	}
	for _, fk := range m.ForeignKeys {
		target := d.Models[fk.Model]
		if !columns(m, fk.Fields) || len(fk.Fields) != len(fk.References) || !columns(target, fk.References) || !uniqueKey(target, fk.References) {
			return fmt.Errorf("invalid foreign key %v to %s.%v", fk.Fields, fk.Model, fk.References)
		}
		for i, k := range fk.Fields {
			ft, tt := m.Fields[k].Type, target.Fields[fk.References[i]].Type
			if ft != tt && !(d.Database == "sqlite" && (ft == "int" || ft == "bigint") && (tt == "int" || tt == "bigint")) {
				return fmt.Errorf("incompatible foreign key types for %s", k)
			}
		}
		for _, a := range []string{fk.OnDelete, fk.OnUpdate} {
			switch strings.ToUpper(a) {
			case "", "NO ACTION", "RESTRICT", "CASCADE", "SET NULL", "SET DEFAULT":
			default:
				return errors.New("invalid foreign key action")
			}
		}
	}
	for alias, r := range m.Relations {
		if !ident.MatchString(alias) || seen[strings.ToLower(alias)] || !validRelation(d, name, r) {
			return fmt.Errorf("invalid relation %s", alias)
		}
	}
	return validatePolicy(m)
}

// Validate checks a normalized document without changing the caller's maps.
func Validate(d *Document) error {
	if d == nil || d.Version != 1 || len(d.Models) == 0 || len(d.Models) > 256 {
		return errors.New("expected blueprint version 1 with 1 to 256 models")
	}
	if d.Database != "sqlite" && d.Database != "postgres" && d.Database != "mysql" {
		return errors.New("database must be sqlite, postgres or mysql")
	}
	if len(d.Name) > 128 || strings.ContainsAny(d.Name, "\r\n\x00") {
		return errors.New("invalid project name")
	}
	tables := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(d.Models)) {
		m := d.Models[name]
		if err := validateModel(d, name, m); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		table := strings.ToLower(m.Table)
		if tables[table] {
			return fmt.Errorf("duplicate table %s", m.Table)
		}
		tables[table] = true
	}
	return nil
}
