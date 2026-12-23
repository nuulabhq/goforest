package orm

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Model is an optional embeddable base entity providing standard ID and timestamps.
type Model struct {
	ID        int64     `orm:"primaryKey,autoIncrement" json:"id"`
	CreatedAt time.Time `orm:"createdAt" json:"created_at"`
	UpdatedAt time.Time `orm:"updatedAt" json:"updated_at"`
}

// SoftDeleteModel extends Model with a nullable DeletedAt column for soft deletes.
type SoftDeleteModel struct {
	Model
	DeletedAt *time.Time `orm:"deletedAt,index" json:"deleted_at,omitempty"`
}

// TableNamer may be implemented by any model struct to override the default table name.
type TableNamer interface {
	TableName() string
}

// RelationKind identifies the cardinality of a struct relation.
type RelationKind string

const (
	RelationHasMany    RelationKind = "hasMany"
	RelationHasOne     RelationKind = "hasOne"
	RelationBelongsTo  RelationKind = "belongsTo"
	RelationManyToMany RelationKind = "manyToMany"
)

// ColumnSchema describes a single mapped database column on a model struct.
type ColumnSchema struct {
	FieldName     string
	FieldIndex    []int
	Column        string
	GoType        reflect.Type
	SQLType       string
	PrimaryKey    bool
	AutoIncrement bool
	NotNull       bool
	Unique        bool
	Index         string // non-empty means create index (with this name)
	Default       string
	References    string // e.g. "users(id)" for real SQL FOREIGN KEY constraints
	OnDelete      string // e.g. "CASCADE", "SET NULL", "RESTRICT"
	OnUpdate      string // e.g. "CASCADE", "NO ACTION"
	CreatedAt     bool
	UpdatedAt     bool
	DeletedAt     bool
	IsVersion     bool // orm:"version" optimistic locking counter
	IsJSON        bool
	IsVector      bool // orm:"vector:1536" or orm.Vector field (pgvector)
	VectorDims    int
	ReadOnly      bool
}

// RelationSchema describes a struct relation (HasMany, HasOne, BelongsTo, ManyToMany).
type RelationSchema struct {
	FieldName  string
	FieldIndex []int
	Kind       RelationKind
	TargetType reflect.Type // element struct type (non-pointer)
	IsSlice    bool
	IsPointer  bool
	ForeignKey string // column name on child (HasMany/HasOne), self (BelongsTo), or joinTable (ManyToMany)
	References string // referenced column name (defaults to PK)
	JoinTable  string // join table name for ManyToMany (e.g. "post_tags")
	JoinKey    string // target FK column in join table for ManyToMany (e.g. "tag_id")
}

// ModelSchema holds the cached reflection metadata for a Go entity struct.
type ModelSchema struct {
	GoType      reflect.Type
	Table       string
	Columns     []*ColumnSchema
	ByColumn    map[string]*ColumnSchema
	ByField     map[string]*ColumnSchema
	PK          *ColumnSchema
	CreatedAt   *ColumnSchema
	UpdatedAt   *ColumnSchema
	DeletedAt   *ColumnSchema
	Version     *ColumnSchema
	Relations   map[string]*RelationSchema
	RLSPolicies []RLSPolicy
}

var schemaCache sync.Map // map[reflect.Type]*ModelSchema

// SchemaFor parses (and caches) the ModelSchema for entity type T.
func SchemaFor[T any]() (*ModelSchema, error) {
	return schemaForType(reflect.TypeOf((*T)(nil)).Elem())
}

// SchemaOf parses (and caches) the ModelSchema for a model value or pointer.
func SchemaOf(model any) (*ModelSchema, error) {
	if model == nil {
		return nil, fmt.Errorf("orm: model cannot be nil")
	}
	return schemaForType(reflect.TypeOf(model))
}

func schemaForType(t reflect.Type) (*ModelSchema, error) {
	t = derefReflectType(t)
	if t == nil || t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("orm: model must be a struct, got %v", t)
	}
	if cached, ok := schemaCache.Load(t); ok {
		return cached.(*ModelSchema), nil
	}

	s := &ModelSchema{
		GoType:    t,
		Table:     defaultTableName(t),
		ByColumn:  make(map[string]*ColumnSchema),
		ByField:   make(map[string]*ColumnSchema),
		Relations: make(map[string]*RelationSchema),
	}

	// Check TableNamer and RLSProvider interfaces on value or pointer receiver.
	if v := reflect.New(t).Interface(); v != nil {
		if tn, ok := v.(TableNamer); ok {
			if name := strings.TrimSpace(tn.TableName()); name != "" {
				s.Table = name
			}
		}
		if rp, ok := v.(RLSProvider); ok {
			s.RLSPolicies = append(s.RLSPolicies, rp.RLSPolicies()...)
		}
	}

	parseStructFields(s, t, nil)

	// Infer primary key if none was tagged explicitly and an "ID" field exists.
	if s.PK == nil {
		if idCol, ok := s.ByField["ID"]; ok {
			idCol.PrimaryKey = true
			if isIntegerKind(idCol.GoType.Kind()) {
				idCol.AutoIncrement = true
			}
			s.PK = idCol
		}
	}

	// Normalize relation defaults (FK / References) and auto-wire SQL FK constraints
	// for BelongsTo relations (solving Drizzle's "metadata-only relations" pitfall).
	for _, rel := range s.Relations {
		if rel.References == "" {
			if rel.Kind == RelationBelongsTo {
				rel.References = "id"
			} else if s.PK != nil {
				rel.References = s.PK.Column
			} else {
				rel.References = "id"
			}
		}
		if rel.ForeignKey == "" {
			switch rel.Kind {
			case RelationHasMany, RelationHasOne, RelationManyToMany:
				rel.ForeignKey = toSnakeCase(t.Name()) + "_id"
			case RelationBelongsTo:
				rel.ForeignKey = toSnakeCase(rel.FieldName) + "_id"
			}
		}
		if rel.Kind == RelationManyToMany {
			if rel.JoinKey == "" {
				rel.JoinKey = toSnakeCase(rel.TargetType.Name()) + "_id"
			}
			if rel.JoinTable == "" {
				rel.JoinTable = toSnakeCase(t.Name()) + "_" + defaultTableName(rel.TargetType)
			}
		}
		if rel.Kind == RelationBelongsTo {
			if fkCol, ok := s.ByColumn[rel.ForeignKey]; ok && fkCol.References == "" {
				targetTable := defaultTableName(rel.TargetType)
				if v := reflect.New(rel.TargetType).Interface(); v != nil {
					if tn, ok := v.(TableNamer); ok && strings.TrimSpace(tn.TableName()) != "" {
						targetTable = strings.TrimSpace(tn.TableName())
					}
				}
				fkCol.References = fmt.Sprintf("%s(%s)", targetTable, rel.References)
			}
		}
	}

	actual, _ := schemaCache.LoadOrStore(t, s)
	return actual.(*ModelSchema), nil
}

func parseStructFields(s *ModelSchema, t reflect.Type, indexPrefix []int) {
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}
		tag := sf.Tag.Get("orm")
		if tag == "-" {
			continue
		}

		idx := append(append([]int(nil), indexPrefix...), i)

		// Flatten anonymous embedded structs (like orm.Model / orm.SoftDeleteModel)
		if sf.Anonymous && derefReflectType(sf.Type).Kind() == reflect.Struct && !isTimeType(sf.Type) {
			parseStructFields(s, derefReflectType(sf.Type), idx)
			continue
		}

		opts := parseORMTag(tag)

		// Detect relation tags: hasMany, hasOne, belongsTo, manyToMany
		if relKind, isRel := detectRelationKind(opts); isRel {
			target, isSlice, isPtr := unwrapRelationTarget(sf.Type)
			if target != nil && target.Kind() == reflect.Struct {
				s.Relations[sf.Name] = &RelationSchema{
					FieldName:  sf.Name,
					FieldIndex: idx,
					Kind:       relKind,
					TargetType: target,
					IsSlice:    isSlice,
					IsPointer:  isPtr,
					ForeignKey: opts["foreignkey"],
					References: opts["references"],
					JoinTable:  opts["jointable"],
					JoinKey:    opts["joinkey"],
				}
			}
			continue
		}

		colName := opts["column"]
		if colName == "" {
			colName = toSnakeCase(sf.Name)
		}

		col := &ColumnSchema{
			FieldName:  sf.Name,
			FieldIndex: idx,
			Column:     colName,
			GoType:     sf.Type,
			SQLType:    opts["type"],
			Default:    opts["default"],
			References: opts["fk"],
			OnDelete:   normalizeFKAction(opts["ondelete"]),
			OnUpdate:   normalizeFKAction(opts["onupdate"]),
		}
		if col.References == "" {
			col.References = opts["references"]
		}

		if _, ok := opts["primarykey"]; ok {
			col.PrimaryKey = true
		}
		if _, ok := opts["pk"]; ok {
			col.PrimaryKey = true
		}
		if _, ok := opts["autoincrement"]; ok {
			col.AutoIncrement = true
		}
		if _, ok := opts["auto"]; ok {
			col.AutoIncrement = true
		}
		if _, ok := opts["notnull"]; ok {
			col.NotNull = true
		}
		if _, ok := opts["unique"]; ok {
			col.Unique = true
		}
		if idxVal, ok := opts["index"]; ok {
			if idxVal == "" {
				col.Index = fmt.Sprintf("idx_%s_%s", s.Table, col.Column)
			} else {
				col.Index = idxVal
			}
		}
		if _, ok := opts["createdat"]; ok || (sf.Name == "CreatedAt" && isTimeType(sf.Type)) {
			col.CreatedAt = true
		}
		if _, ok := opts["updatedat"]; ok || (sf.Name == "UpdatedAt" && isTimeType(sf.Type)) {
			col.UpdatedAt = true
		}
		if _, ok := opts["deletedat"]; ok || (sf.Name == "DeletedAt" && isTimeType(sf.Type)) {
			col.DeletedAt = true
		}
		if _, ok := opts["version"]; ok {
			col.IsVersion = true
			if col.Default == "" {
				col.Default = "1"
			}
		}
		if _, ok := opts["json"]; ok {
			col.IsJSON = true
		}
		if vecDim, ok := opts["vector"]; ok {
			col.IsVector = true
			if n, err := strconv.Atoi(vecDim); err == nil && n > 0 {
				col.VectorDims = n
			}
		}
		if derefReflectType(sf.Type) == reflect.TypeOf(Vector(nil)) {
			col.IsVector = true
		}
		if _, ok := opts["readonly"]; ok {
			col.ReadOnly = true
		}

		// Auto-enable JSON encoding for non-byte slices, maps, or non-time structs (excluding Vector)
		if !col.IsJSON && !col.IsVector {
			dt := derefReflectType(sf.Type)
			if (dt.Kind() == reflect.Slice && dt.Elem().Kind() != reflect.Uint8) ||
				dt.Kind() == reflect.Map ||
				(dt.Kind() == reflect.Struct && !isTimeType(dt)) {
				col.IsJSON = true
			}
		}

		s.Columns = append(s.Columns, col)
		s.ByColumn[col.Column] = col
		s.ByField[col.FieldName] = col

		if col.PrimaryKey && s.PK == nil {
			s.PK = col
		}
		if col.CreatedAt && s.CreatedAt == nil {
			s.CreatedAt = col
		}
		if col.UpdatedAt && s.UpdatedAt == nil {
			s.UpdatedAt = col
		}
		if col.DeletedAt && s.DeletedAt == nil {
			s.DeletedAt = col
		}
		if col.IsVersion && s.Version == nil {
			s.Version = col
		}
	}
}

func parseORMTag(tag string) map[string]string {
	opts := make(map[string]string)
	if tag == "" {
		return opts
	}
	for _, part := range strings.Split(tag, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, hasVal := strings.Cut(part, ":")
		key := strings.ToLower(strings.TrimSpace(k))
		if hasVal {
			opts[key] = strings.TrimSpace(v)
		} else {
			opts[key] = ""
		}
	}
	return opts
}

func detectRelationKind(opts map[string]string) (RelationKind, bool) {
	if _, ok := opts["hasmany"]; ok {
		return RelationHasMany, true
	}
	if _, ok := opts["hasone"]; ok {
		return RelationHasOne, true
	}
	if _, ok := opts["belongsto"]; ok {
		return RelationBelongsTo, true
	}
	if _, ok := opts["manytomany"]; ok {
		return RelationManyToMany, true
	}
	return "", false
}

func unwrapRelationTarget(t reflect.Type) (elem reflect.Type, isSlice, isPtr bool) {
	if t.Kind() == reflect.Slice {
		isSlice = true
		t = t.Elem()
	}
	if t.Kind() == reflect.Pointer {
		isPtr = true
		t = t.Elem()
	}
	return t, isSlice, isPtr
}

func fieldValue(structVal reflect.Value, index []int) reflect.Value {
	cur := structVal
	for cur.Kind() == reflect.Pointer {
		if cur.IsNil() {
			cur.Set(reflect.New(cur.Type().Elem()))
		}
		cur = cur.Elem()
	}
	for i, idx := range index {
		f := cur.Field(idx)
		if i < len(index)-1 && f.Kind() == reflect.Pointer {
			if f.IsNil() {
				f.Set(reflect.New(f.Type().Elem()))
			}
			f = f.Elem()
		}
		cur = f
	}
	return cur
}

// columnValueForWrite converts a struct field into a driver-bindable SQL argument.
func columnValueForWrite(col *ColumnSchema, structVal reflect.Value) (any, error) {
	fv := fieldValue(structVal, col.FieldIndex)
	if col.IsJSON {
		if fv.Kind() == reflect.Pointer && fv.IsNil() {
			return nil, nil
		}
		b, err := json.Marshal(fv.Interface())
		if err != nil {
			return nil, fmt.Errorf("orm: marshal JSON column %s: %w", col.Column, err)
		}
		return string(b), nil
	}
	return fv.Interface(), nil
}

// scanSingleRow scans the current row of rows into a newly allocated value of schema.GoType.
func scanSingleRow(rows Rows, cols []string, schema *ModelSchema) (reflect.Value, error) {
	elemPtr := reflect.New(schema.GoType)
	elem := elemPtr.Elem()
	dests := make([]any, len(cols))
	var jsonTargets []struct {
		col *ColumnSchema
		raw *[]byte
		fv  reflect.Value
	}

	for i, colName := range cols {
		col, ok := schema.ByColumn[strings.ToLower(colName)]
		if !ok {
			col = schema.ByColumn[colName]
		}
		if col == nil {
			var discard any
			dests[i] = &discard
			continue
		}
		fv := fieldValue(elem, col.FieldIndex)
		if col.IsJSON {
			var raw []byte
			dests[i] = &raw
			jsonTargets = append(jsonTargets, struct {
				col *ColumnSchema
				raw *[]byte
				fv  reflect.Value
			}{col: col, raw: &raw, fv: fv})
		} else {
			dests[i] = fv.Addr().Interface()
		}
	}

	if err := rows.Scan(dests...); err != nil {
		return reflect.Value{}, fmt.Errorf("orm: scan %s: %w", schema.Table, err)
	}

	for _, jt := range jsonTargets {
		if len(*jt.raw) == 0 {
			continue
		}
		if err := json.Unmarshal(*jt.raw, jt.fv.Addr().Interface()); err != nil {
			return reflect.Value{}, fmt.Errorf("orm: unmarshal JSON column %s.%s: %w", schema.Table, jt.col.Column, err)
		}
	}

	return elem, nil
}

// scanRowsInto scans all rows from r into a slice of T (handling column order
// dynamically, JSON columns, nullable pointers, and AfterFind hooks).
func scanRowsInto(rows Rows, schema *ModelSchema) (reflect.Value, error) {
	cols, err := rows.Columns()
	if err != nil {
		return reflect.Value{}, err
	}
	sliceType := reflect.SliceOf(schema.GoType)
	results := reflect.MakeSlice(sliceType, 0, 8)

	for rows.Next() {
		elem, err := scanSingleRow(rows, cols, schema)
		if err != nil {
			return reflect.Value{}, err
		}
		results = reflect.Append(results, elem)
	}
	if err := rows.Err(); err != nil {
		return reflect.Value{}, err
	}
	return results, nil
}

func defaultTableName(t reflect.Type) string {
	snake := toSnakeCase(t.Name())
	return pluralize(snake)
}

func toSnakeCase(s string) string {
	var b strings.Builder
	runes := []rune(s)
	for i, r := range runes {
		if unicode.IsUpper(r) {
			if i > 0 {
				prev := runes[i-1]
				nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
				if unicode.IsLower(prev) || (unicode.IsUpper(prev) && nextLower) {
					b.WriteByte('_')
				}
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func pluralize(word string) string {
	if word == "" {
		return word
	}
	if strings.HasSuffix(word, "s") || strings.HasSuffix(word, "x") || strings.HasSuffix(word, "z") ||
		strings.HasSuffix(word, "ch") || strings.HasSuffix(word, "sh") {
		return word + "es"
	}
	if strings.HasSuffix(word, "y") && len(word) > 1 {
		prev := word[len(word)-2]
		if !strings.ContainsRune("aeiou", rune(prev)) {
			return word[:len(word)-1] + "ies"
		}
	}
	return word + "s"
}

func derefReflectType(t reflect.Type) reflect.Type {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func isTimeType(t reflect.Type) bool {
	dt := derefReflectType(t)
	return dt != nil && dt.PkgPath() == "time" && dt.Name() == "Time"
}

func isIntegerKind(k reflect.Kind) bool {
	switch k {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	default:
		return false
	}
}

func normalizeFKAction(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "cascade":
		return "CASCADE"
	case "set_null", "setnull", "set null":
		return "SET NULL"
	case "restrict":
		return "RESTRICT"
	case "no_action", "noaction", "no action":
		return "NO ACTION"
	case "set_default", "setdefault", "set default":
		return "SET DEFAULT"
	default:
		return ""
	}
}
