// Package blueprint describes a relational application independently of its
// database driver, HTTP transport, generator, or language model.
package blueprint

// Document is the portable input to the schema, API and application builders.
// It contains no credentials. Models are keyed by singular PascalCase name.
type Document struct {
	Version   int              `json:"version" yaml:"version"`
	Name      string           `json:"name" yaml:"name"`
	Database  string           `json:"database" yaml:"database"`
	REST      bool             `json:"rest" yaml:"rest"`
	GraphQL   bool             `json:"graphql" yaml:"graphql"`
	Models    map[string]Model `json:"models" yaml:"models"`
	Questions []string         `json:"questions,omitempty" yaml:"questions,omitempty"`
}

// Model maps field names directly to physical column names.
type Model struct {
	Table       string              `json:"table" yaml:"table"`
	Fields      map[string]Field    `json:"fields" yaml:"fields"`
	PrimaryKey  []string            `json:"primary_key" yaml:"primary_key"`
	ForeignKeys []ForeignKey        `json:"foreign_keys,omitempty" yaml:"foreign_keys,omitempty"`
	Indexes     []Index             `json:"indexes,omitempty" yaml:"indexes,omitempty"`
	Relations   map[string]Relation `json:"relations,omitempty" yaml:"relations,omitempty"`
	Tenant      string              `json:"tenant,omitempty" yaml:"tenant,omitempty"`
	Policy      Policy              `json:"policy,omitempty" yaml:"policy,omitempty"`
}

// Field.Type is a portable type. SQLType is the original database type for
// inspected columns. Defaults are SQL literals, never arbitrary expressions
// supplied by a planner.
type Field struct {
	Type          string   `json:"type" yaml:"type"`
	SQLType       string   `json:"sql_type,omitempty" yaml:"sql_type,omitempty"`
	Nullable      bool     `json:"nullable,omitempty" yaml:"nullable,omitempty"`
	Unique        bool     `json:"unique,omitempty" yaml:"unique,omitempty"`
	AutoIncrement bool     `json:"auto_increment,omitempty" yaml:"auto_increment,omitempty"`
	Default       string   `json:"default,omitempty" yaml:"default,omitempty"`
	Enum          []string `json:"enum,omitempty" yaml:"enum,omitempty"`
	Sensitive     bool     `json:"sensitive,omitempty" yaml:"sensitive,omitempty"`
	Generated     bool     `json:"generated,omitempty" yaml:"generated,omitempty"`
}

type ForeignKey struct {
	Fields     []string `json:"fields" yaml:"fields"`
	Model      string   `json:"model" yaml:"model"`
	References []string `json:"references" yaml:"references"`
	OnDelete   string   `json:"on_delete,omitempty" yaml:"on_delete,omitempty"`
	OnUpdate   string   `json:"on_update,omitempty" yaml:"on_update,omitempty"`
}

type Index struct {
	Name   string   `json:"name" yaml:"name"`
	Fields []string `json:"fields" yaml:"fields"`
	Unique bool     `json:"unique,omitempty" yaml:"unique,omitempty"`
}

// Relation kinds are belongsTo, hasOne, hasMany and manyToMany.
// ForeignKey names the column on the child. For manyToMany, Through is the
// join model name and ForeignKey and JoinKey are its source and target columns.
type Relation struct {
	Kind       string `json:"kind" yaml:"kind"`
	Model      string `json:"model" yaml:"model"`
	ForeignKey string `json:"foreign_key,omitempty" yaml:"foreign_key,omitempty"`
	References string `json:"references,omitempty" yaml:"references,omitempty"`
	Through    string `json:"through,omitempty" yaml:"through,omitempty"`
	JoinKey    string `json:"join_key,omitempty" yaml:"join_key,omitempty"`
}

// Policy grants access only to explicitly listed roles and columns.
// The role "public" is allowed for reads only.
type Policy struct {
	Read     []string `json:"read,omitempty" yaml:"read,omitempty"`
	Write    []string `json:"write,omitempty" yaml:"write,omitempty"`
	Fields   []string `json:"fields,omitempty" yaml:"fields,omitempty"`
	Writable []string `json:"writable,omitempty" yaml:"writable,omitempty"`
}
