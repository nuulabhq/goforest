package graphql

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest"
)

// NoArgs is a convenience type for GraphQL queries/mutations that take no arguments.
type NoArgs struct{}

// FieldOption configures a registered GraphQL Query, Mutation, or FieldResolver.
type FieldOption func(*fieldDef)

// WithDescription attaches documentation to a GraphQL field (shown in SDL & Introspection).
func WithDescription(desc string) FieldOption {
	return func(f *fieldDef) { f.description = desc }
}

// WithGuards attaches NestJS-style Forest Guards (e.g. auth.JWTGuard, auth.RolesGuard)
// to an individual GraphQL Query, Mutation, or FieldResolver!
func WithGuards(guards ...forest.Guard) FieldOption {
	return func(f *fieldDef) { f.guards = append(f.guards, guards...) }
}

// WithComplexity sets a custom query-complexity cost for this field (default 1).
func WithComplexity(cost int) FieldOption {
	return func(f *fieldDef) { f.complexity = cost }
}

// WithDeprecated marks a field as @deprecated(reason: "...") in SDL & Introspection
// and triggers SecurityConfig.OnDeprecatedField whenever clients query it.
func WithDeprecated(reason string) FieldOption {
	return func(f *fieldDef) {
		f.deprecated = true
		f.deprecationReason = reason
	}
}

// WithCacheControl sets HTTP/CDN cache control hints for a Query field.
func WithCacheControl(maxAge time.Duration, scope ...CacheScope) FieldOption {
	return func(f *fieldDef) {
		f.cacheMaxAge = maxAge
		if len(scope) > 0 && scope[0] != "" {
			f.cacheScope = scope[0]
		} else {
			f.cacheScope = CachePublic
		}
	}
}

type argDef struct {
	Name        string
	Type        reflect.Type
	Required    bool
	Description string
}

type fieldDef struct {
	name              string
	description       string
	argsType          reflect.Type
	args              []argDef
	resType           reflect.Type
	guards            []forest.Guard
	middleware        []FieldMiddleware
	complexity        int
	deprecated        bool
	deprecationReason string
	cacheMaxAge       time.Duration
	cacheScope        CacheScope
	invoke            func(ctx *forest.Ctx, parent any, rawArgs map[string]any) (any, error)
}

// Schema holds code-first GraphQL Queries, Mutations, Subscriptions, FieldResolvers,
// Custom Scalars, Enums, Interfaces, Unions, Directives, Middleware, Plugins, and Federation.
type Schema struct {
	mu                sync.RWMutex
	queries           map[string]*fieldDef
	mutations         map[string]*fieldDef
	subscriptions     map[string]*subscriptionDef
	fieldResolvers    map[reflect.Type]map[string]*fieldDef
	scalars           map[string]*ScalarDef
	scalarsByType     map[reflect.Type]*ScalarDef
	enums             map[string]*EnumDef
	enumsByType       map[reflect.Type]*EnumDef
	interfaces        map[string]*InterfaceDef
	typeInterfaces    map[reflect.Type][]string
	unions            map[string]*UnionDef
	directives        map[string]DirectiveFunc
	fieldMiddleware   []FieldMiddleware
	plugins           []Plugin
	federationEnabled bool
	entityResolvers   map[string]*entityResolverDef
	security          SecurityConfig
}

// NewSchema creates an empty code-first GraphQL Schema with production-safe security defaults.
func NewSchema() *Schema {
	return &Schema{
		queries:         make(map[string]*fieldDef),
		mutations:       make(map[string]*fieldDef),
		subscriptions:   make(map[string]*subscriptionDef),
		fieldResolvers:  make(map[reflect.Type]map[string]*fieldDef),
		scalars:         make(map[string]*ScalarDef),
		scalarsByType:   make(map[reflect.Type]*ScalarDef),
		enums:           make(map[string]*EnumDef),
		enumsByType:     make(map[reflect.Type]*EnumDef),
		interfaces:      make(map[string]*InterfaceDef),
		typeInterfaces:  make(map[reflect.Type][]string),
		unions:          make(map[string]*UnionDef),
		directives:      make(map[string]DirectiveFunc),
		entityResolvers: make(map[string]*entityResolverDef),
		security:        DefaultSecurityConfig(),
	}
}

// SetSecurity configures depth, complexity, alias, introspection, and deprecation rules.
func (s *Schema) SetSecurity(cfg SecurityConfig) *Schema {
	s.mu.Lock()
	s.security = cfg
	s.mu.Unlock()
	return s
}

// Query registers a typed GraphQL Query resolver (NestJS @Query() style).
// Args are automatically bound from GraphQL arguments and validated via forest.Validate.
func Query[Args any, Res any](s *Schema, name string, fn func(ctx *forest.Ctx, args Args) (Res, error), opts ...FieldOption) {
	argsT := derefType(reflect.TypeOf((*Args)(nil)).Elem())
	fd := buildFieldDef[Args, Res](name, func(ctx *forest.Ctx, _ any, rawArgs map[string]any) (any, error) {
		if err := validateEnumArgs(s, argsT, rawArgs); err != nil {
			return nil, forest.BadRequest("%v", err)
		}
		var args Args
		if err := bindGraphQLArgs(rawArgs, &args); err != nil {
			return nil, err
		}
		if err := forest.Validate(&args); err != nil {
			return nil, err
		}
		return fn(ctx, args)
	}, opts...)
	s.mu.Lock()
	s.queries[name] = fd
	s.mu.Unlock()
}

// Mutation registers a typed GraphQL Mutation resolver (NestJS @Mutation() style).
func Mutation[Args any, Res any](s *Schema, name string, fn func(ctx *forest.Ctx, args Args) (Res, error), opts ...FieldOption) {
	argsT := derefType(reflect.TypeOf((*Args)(nil)).Elem())
	fd := buildFieldDef[Args, Res](name, func(ctx *forest.Ctx, _ any, rawArgs map[string]any) (any, error) {
		if err := validateEnumArgs(s, argsT, rawArgs); err != nil {
			return nil, forest.BadRequest("%v", err)
		}
		var args Args
		if err := bindGraphQLArgs(rawArgs, &args); err != nil {
			return nil, err
		}
		if err := forest.Validate(&args); err != nil {
			return nil, err
		}
		return fn(ctx, args)
	}, opts...)
	s.mu.Lock()
	s.mutations[name] = fd
	s.mu.Unlock()
}

// FieldResolver attaches a nested/computed field resolver onto Go struct type Parent
// (NestJS @ResolveField() style), ideal for lazy/DataLoader relation loading!
func FieldResolver[Parent any, Args any, Res any](
	s *Schema,
	fieldName string,
	fn func(ctx *forest.Ctx, parent Parent, args Args) (Res, error),
	opts ...FieldOption,
) {
	parentT := derefType(reflect.TypeOf((*Parent)(nil)).Elem())
	fd := buildFieldDef[Args, Res](fieldName, func(ctx *forest.Ctx, parent any, rawArgs map[string]any) (any, error) {
		var args Args
		if err := bindGraphQLArgs(rawArgs, &args); err != nil {
			return nil, err
		}
		if err := forest.Validate(&args); err != nil {
			return nil, err
		}
		typedParent, ok := coerceParent[Parent](parent)
		if !ok {
			return nil, fmt.Errorf("graphql: field %s expected parent %v, got %T", fieldName, parentT, parent)
		}
		return fn(ctx, typedParent, args)
	}, opts...)
	s.mu.Lock()
	if s.fieldResolvers[parentT] == nil {
		s.fieldResolvers[parentT] = make(map[string]*fieldDef)
	}
	s.fieldResolvers[parentT][fieldName] = fd
	s.mu.Unlock()
}

func coerceParent[Parent any](v any) (Parent, bool) {
	if p, ok := v.(Parent); ok {
		return p, true
	}
	rv := reflect.ValueOf(v)
	targetT := reflect.TypeOf((*Parent)(nil)).Elem()
	if rv.IsValid() && rv.Kind() == reflect.Pointer && !rv.IsNil() && rv.Elem().Type() == targetT {
		return rv.Elem().Interface().(Parent), true
	}
	if rv.IsValid() && targetT.Kind() == reflect.Pointer && rv.Type() == targetT.Elem() {
		ptr := reflect.New(rv.Type())
		ptr.Elem().Set(rv)
		return ptr.Interface().(Parent), true
	}
	var zero Parent
	return zero, false
}

func buildFieldDef[Args any, Res any](
	name string,
	invoke func(ctx *forest.Ctx, parent any, rawArgs map[string]any) (any, error),
	opts ...FieldOption,
) *fieldDef {
	argsT := derefType(reflect.TypeOf((*Args)(nil)).Elem())
	resT := reflect.TypeOf((*Res)(nil)).Elem()
	fd := &fieldDef{
		name:     name,
		argsType: argsT,
		args:     extractArgDefs(argsT),
		resType:  resT,
		invoke:   invoke,
	}
	for _, o := range opts {
		if o != nil {
			o(fd)
		}
	}
	return fd
}

func extractArgDefs(t reflect.Type) []argDef {
	if t == nil || t.Kind() != reflect.Struct || t == reflect.TypeOf(NoArgs{}) {
		return nil
	}
	var defs []argDef
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}
		name := gqlFieldName(sf)
		if name == "-" {
			continue
		}
		vTag := sf.Tag.Get("validate")
		required := strings.Contains(vTag, "required") || sf.Type.Kind() != reflect.Pointer
		defs = append(defs, argDef{
			Name:        name,
			Type:        sf.Type,
			Required:    required,
			Description: sf.Tag.Get("description"),
		})
	}
	return defs
}

func bindGraphQLArgs(raw map[string]any, dst any) error {
	if len(raw) == 0 {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func gqlFieldName(sf reflect.StructField) string {
	for _, key := range []string{"graphql", "json"} {
		if tag := sf.Tag.Get(key); tag != "" {
			if tag == "-" {
				return "-"
			}
			name, _, _ := strings.Cut(tag, ",")
			if name != "" {
				return name
			}
		}
	}
	// lowerCamelCase default
	if len(sf.Name) == 0 {
		return sf.Name
	}
	return strings.ToLower(sf.Name[:1]) + sf.Name[1:]
}

func derefType(t reflect.Type) reflect.Type {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func isTimeType(t reflect.Type) bool {
	dt := derefType(t)
	return dt != nil && dt.PkgPath() == "time" && dt.Name() == "Time"
}

/* ───────────────────────── SDL Generation ───────────────────────── */

// SDL renders the complete GraphQL Schema Definition Language for all registered
// Queries, Mutations, Object Types, Input Types, and FieldResolvers.
func (s *Schema) SDL() string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	objTypes := make(map[string]reflect.Type)
	inputTypes := make(map[string]reflect.Type)

	var collectType func(t reflect.Type, isInput bool)
	collectType = func(t reflect.Type, isInput bool) {
		if t == nil {
			return
		}
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct || isTimeType(t) || t == reflect.TypeOf(NoArgs{}) || t.Name() == "" {
			return
		}
		if _, isScalar := s.scalarsByType[t]; isScalar {
			return
		}
		name := t.Name()
		if isInput {
			if !strings.HasSuffix(name, "Input") {
				name += "Input"
			}
			if _, seen := inputTypes[name]; seen {
				return
			}
			inputTypes[name] = t
		} else {
			if _, seen := objTypes[name]; seen {
				return
			}
			objTypes[name] = t
		}
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			if !sf.IsExported() || gqlFieldName(sf) == "-" {
				continue
			}
			collectType(sf.Type, isInput)
		}
		if !isInput {
			if extra, ok := s.fieldResolvers[t]; ok {
				for _, fd := range extra {
					collectType(fd.resType, false)
					for _, a := range fd.args {
						collectType(a.Type, true)
					}
				}
			}
		}
	}

	for _, q := range s.queries {
		collectType(q.resType, false)
		for _, a := range q.args {
			collectType(a.Type, true)
		}
	}
	for _, m := range s.mutations {
		collectType(m.resType, false)
		for _, a := range m.args {
			collectType(a.Type, true)
		}
	}
	for _, sub := range s.subscriptions {
		collectType(sub.resType, false)
		for _, a := range sub.args {
			collectType(a.Type, true)
		}
	}
	for _, u := range s.unions {
		for _, mem := range u.Members {
			collectType(mem, false)
		}
	}
	for _, iface := range s.interfaces {
		for _, imp := range iface.Implementors {
			collectType(imp, false)
		}
	}
	for _, er := range s.entityResolvers {
		collectType(er.goType, false)
	}

	var b strings.Builder
	b.WriteString("scalar Time\n")
	scalarNames := make([]string, 0, len(s.scalars))
	for name := range s.scalars {
		scalarNames = append(scalarNames, name)
	}
	sort.Strings(scalarNames)
	for _, name := range scalarNames {
		b.WriteString("scalar " + name + "\n")
	}
	b.WriteByte('\n')

	// Custom Directives
	dirNames := make([]string, 0, len(s.directives))
	for name := range s.directives {
		dirNames = append(dirNames, name)
	}
	sort.Strings(dirNames)
	for _, name := range dirNames {
		b.WriteString("directive @" + name + " on FIELD\n")
	}
	if len(dirNames) > 0 {
		b.WriteByte('\n')
	}

	// Enums
	enumNames := make([]string, 0, len(s.enums))
	for name := range s.enums {
		enumNames = append(enumNames, name)
	}
	sort.Strings(enumNames)
	for _, name := range enumNames {
		ed := s.enums[name]
		b.WriteString("enum " + ed.Name + " {\n")
		for _, v := range ed.Values {
			b.WriteString("  " + v.Name + "\n")
		}
		b.WriteString("}\n\n")
	}

	// Interfaces
	ifaceNames := make([]string, 0, len(s.interfaces))
	for name := range s.interfaces {
		ifaceNames = append(ifaceNames, name)
	}
	sort.Strings(ifaceNames)
	for _, name := range ifaceNames {
		id := s.interfaces[name]
		b.WriteString("interface " + id.Name + " {\n")
		for _, f := range id.Fields {
			b.WriteString(fmt.Sprintf("  %s: %s\n", f.Name, f.Type))
		}
		b.WriteString("}\n\n")
	}

	// Unions
	unionNames := make([]string, 0, len(s.unions))
	for name := range s.unions {
		unionNames = append(unionNames, name)
	}
	sort.Strings(unionNames)
	for _, name := range unionNames {
		u := s.unions[name]
		mNames := make([]string, len(u.Members))
		for i, m := range u.Members {
			mNames[i] = m.Name()
		}
		b.WriteString(fmt.Sprintf("union %s = %s\n\n", u.Name, strings.Join(mNames, " | ")))
	}

	// Render Query type
	if len(s.queries) > 0 {
		b.WriteString("type Query {\n")
		for _, name := range sortedFieldKeys(s.queries) {
			s.writeFieldSDL(&b, s.queries[name])
		}
		b.WriteString("}\n\n")
	}

	// Render Mutation type
	if len(s.mutations) > 0 {
		b.WriteString("type Mutation {\n")
		for _, name := range sortedFieldKeys(s.mutations) {
			s.writeFieldSDL(&b, s.mutations[name])
		}
		b.WriteString("}\n\n")
	}

	// Render Subscription type
	if len(s.subscriptions) > 0 {
		b.WriteString("type Subscription {\n")
		subNames := make([]string, 0, len(s.subscriptions))
		for k := range s.subscriptions {
			subNames = append(subNames, k)
		}
		sort.Strings(subNames)
		for _, name := range subNames {
			s.writeFieldSDL(&b, &s.subscriptions[name].fieldDef)
		}
		b.WriteString("}\n\n")
	}

	// Render Object types (with implements Interface and Federation @key directives)
	objNames := make([]string, 0, len(objTypes))
	for k := range objTypes {
		objNames = append(objNames, k)
	}
	sort.Strings(objNames)
	for _, name := range objNames {
		t := objTypes[name]
		header := "type " + name
		if ifaces := s.typeInterfaces[t]; len(ifaces) > 0 {
			header += " implements " + strings.Join(ifaces, " & ")
		}
		if er, ok := s.entityResolvers[name]; ok && er.keyFields != "" {
			header += fmt.Sprintf(" @key(fields: %q)", er.keyFields)
		}
		b.WriteString(header + " {\n")
		s.writeStructFieldsSDL(&b, t, false)
		if extra, ok := s.fieldResolvers[t]; ok {
			for _, fn := range sortedFieldKeys(extra) {
				s.writeFieldSDL(&b, extra[fn])
			}
		}
		b.WriteString("}\n\n")
	}

	// Render Input types
	inNames := make([]string, 0, len(inputTypes))
	for k := range inputTypes {
		inNames = append(inNames, k)
	}
	sort.Strings(inNames)
	for _, name := range inNames {
		t := inputTypes[name]
		b.WriteString("input " + name + " {\n")
		s.writeStructFieldsSDL(&b, t, true)
		b.WriteString("}\n\n")
	}

	return strings.TrimSpace(b.String()) + "\n"
}

func (s *Schema) writeStructFieldsSDL(b *strings.Builder, t reflect.Type, isInput bool) {
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}
		if sf.Anonymous && derefType(sf.Type).Kind() == reflect.Struct && !isTimeType(sf.Type) {
			s.writeStructFieldsSDL(b, derefType(sf.Type), isInput)
			continue
		}
		name := gqlFieldName(sf)
		if name == "-" {
			continue
		}
		b.WriteString(fmt.Sprintf("  %s: %s\n", name, s.goTypeToGQLType(sf.Type, isInput)))
	}
}

func (s *Schema) writeFieldSDL(b *strings.Builder, fd *fieldDef) {
	if fd.description != "" {
		b.WriteString(fmt.Sprintf("  %q\n", fd.description))
	}
	b.WriteString("  " + fd.name)
	if len(fd.args) > 0 {
		parts := make([]string, len(fd.args))
		for i, a := range fd.args {
			parts[i] = fmt.Sprintf("%s: %s", a.Name, s.goTypeToGQLType(a.Type, true))
		}
		b.WriteString("(" + strings.Join(parts, ", ") + ")")
	}
	b.WriteString(": " + s.goTypeToGQLType(fd.resType, false))
	if fd.deprecated {
		if fd.deprecationReason != "" {
			b.WriteString(fmt.Sprintf(" @deprecated(reason: %q)", fd.deprecationReason))
		} else {
			b.WriteString(" @deprecated")
		}
	}
	b.WriteByte('\n')
}

func (s *Schema) goTypeToGQLType(t reflect.Type, isInput bool) string {
	if t == nil {
		return "String"
	}
	nullable := false
	if t.Kind() == reflect.Pointer {
		nullable = true
		t = t.Elem()
	}
	suffix := "!"
	if nullable {
		suffix = ""
	}
	if sc, ok := s.scalarsByType[t]; ok {
		return sc.Name + suffix
	}
	if en, ok := s.enumsByType[t]; ok {
		return en.Name + suffix
	}
	if isTimeType(t) {
		return "Time" + suffix
	}
	switch t.Kind() {
	case reflect.String:
		return "String" + suffix
	case reflect.Bool:
		return "Boolean" + suffix
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "Int" + suffix
	case reflect.Float32, reflect.Float64:
		return "Float" + suffix
	case reflect.Slice, reflect.Array:
		return "[" + s.goTypeToGQLType(t.Elem(), isInput) + "]" + suffix
	case reflect.Struct:
		name := t.Name()
		if name == "" {
			return "String" + suffix
		}
		if isInput && !strings.HasSuffix(name, "Input") {
			name += "Input"
		}
		return name + suffix
	default:
		return "String" + suffix
	}
}

func sortedFieldKeys(m map[string]*fieldDef) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
