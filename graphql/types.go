package graphql

import (
	"fmt"
	"reflect"
)

// ScalarDef defines a custom GraphQL scalar (e.g. JSON, UUID, Date, Decimal).
type ScalarDef struct {
	Name        string
	Description string
	GoType      reflect.Type
	Serialize   func(v any) (any, error)
	ParseValue  func(v any) (any, error)
}

// ScalarConfig configures a typed custom GraphQL scalar for Go type T.
type ScalarConfig[T any] struct {
	Name        string
	Description string
	Serialize   func(val T) (any, error)
	ParseValue  func(raw any) (T, error)
}

// RegisterScalar registers a custom GraphQL scalar for Go type T (NestJS @Scalar() style).
func RegisterScalar[T any](s *Schema, cfg ScalarConfig[T]) {
	goT := derefType(reflect.TypeOf((*T)(nil)).Elem())
	name := cfg.Name
	if name == "" && goT != nil {
		name = goT.Name()
	}
	def := &ScalarDef{
		Name:        name,
		Description: cfg.Description,
		GoType:      goT,
	}
	if cfg.Serialize != nil {
		def.Serialize = func(v any) (any, error) {
			if typed, ok := v.(T); ok {
				return cfg.Serialize(typed)
			}
			rv := reflect.ValueOf(v)
			if rv.IsValid() && rv.Kind() == reflect.Pointer && !rv.IsNil() {
				if typed, ok := rv.Elem().Interface().(T); ok {
					return cfg.Serialize(typed)
				}
			}
			return v, nil
		}
	}
	if cfg.ParseValue != nil {
		def.ParseValue = func(raw any) (any, error) {
			return cfg.ParseValue(raw)
		}
	}
	s.mu.Lock()
	s.scalars[name] = def
	if goT != nil {
		s.scalarsByType[goT] = def
	}
	s.mu.Unlock()
}

// EnumValue describes a single GraphQL enum member.
type EnumValue struct {
	Name              string
	Description       string
	Deprecated        bool
	DeprecationReason string
}

// EnumDef defines a GraphQL Enum type (NestJS registerEnumType style).
type EnumDef struct {
	Name        string
	Description string
	GoType      reflect.Type
	Values      []EnumValue
	Allowed     map[string]bool
}

// RegisterEnum registers a GraphQL Enum type with allowed string values.
func RegisterEnum(s *Schema, name string, values []string, description ...string) {
	ev := make([]EnumValue, len(values))
	allowed := make(map[string]bool, len(values))
	for i, v := range values {
		ev[i] = EnumValue{Name: v}
		allowed[v] = true
	}
	desc := ""
	if len(description) > 0 {
		desc = description[0]
	}
	s.mu.Lock()
	s.enums[name] = &EnumDef{
		Name:        name,
		Description: desc,
		Values:      ev,
		Allowed:     allowed,
	}
	s.mu.Unlock()
}

// RegisterEnumType registers a Go string-based enum type T as a GraphQL Enum.
func RegisterEnumType[T ~string](s *Schema, name string, values []T, description ...string) {
	goT := derefType(reflect.TypeOf((*T)(nil)).Elem())
	if name == "" && goT != nil {
		name = goT.Name()
	}
	strs := make([]string, len(values))
	for i, v := range values {
		strs[i] = string(v)
	}
	RegisterEnum(s, name, strs, description...)
	s.mu.Lock()
	if def, ok := s.enums[name]; ok {
		def.GoType = goT
		if goT != nil {
			s.enumsByType[goT] = def
		}
	}
	s.mu.Unlock()
}

// InterfaceField describes a single field declared on a GraphQL Interface.
type InterfaceField struct {
	Name string
	Type string // GraphQL type string, e.g. "ID!", "String!"
}

// InterfaceDef defines a GraphQL Interface type (NestJS @InterfaceType style).
type InterfaceDef struct {
	Name         string
	Description  string
	Fields       []InterfaceField
	Implementors []reflect.Type
}

// RegisterInterface registers a GraphQL Interface and the concrete Go structs
// that implement it (emitted in SDL as `interface Name` and `type Impl implements Name`).
func RegisterInterface(s *Schema, name string, fields []InterfaceField, implementors ...any) {
	implTypes := make([]reflect.Type, 0, len(implementors))
	for _, imp := range implementors {
		if imp == nil {
			continue
		}
		rt := derefType(reflect.TypeOf(imp))
		if rt != nil && rt.Kind() == reflect.Struct {
			implTypes = append(implTypes, rt)
		}
	}
	s.mu.Lock()
	s.interfaces[name] = &InterfaceDef{
		Name:         name,
		Fields:       fields,
		Implementors: implTypes,
	}
	for _, rt := range implTypes {
		s.typeInterfaces[rt] = appendUnique(s.typeInterfaces[rt], name)
	}
	s.mu.Unlock()
}

// UnionDef defines a GraphQL Union type (NestJS createUnionType style).
type UnionDef struct {
	Name        string
	Description string
	Members     []reflect.Type
}

// RegisterUnion registers a GraphQL Union over concrete Go struct member types.
// Resolvers returning `any` (or a Go interface) holding any member struct work
// seamlessly with GraphQL inline fragments (`... on MemberA { ... }`).
func RegisterUnion(s *Schema, name string, members ...any) {
	memTypes := make([]reflect.Type, 0, len(members))
	for _, m := range members {
		if m == nil {
			continue
		}
		rt := derefType(reflect.TypeOf(m))
		if rt != nil && rt.Kind() == reflect.Struct {
			memTypes = append(memTypes, rt)
		}
	}
	s.mu.Lock()
	s.unions[name] = &UnionDef{
		Name:    name,
		Members: memTypes,
	}
	s.mu.Unlock()
}

func appendUnique(list []string, item string) []string {
	for _, x := range list {
		if x == item {
			return list
		}
	}
	return append(list, item)
}

func validateEnumArgs(s *Schema, argsType reflect.Type, rawArgs map[string]any) error {
	if argsType == nil || argsType.Kind() != reflect.Struct || len(rawArgs) == 0 {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.enumsByType) == 0 {
		return nil
	}
	for i := 0; i < argsType.NumField(); i++ {
		sf := argsType.Field(i)
		if !sf.IsExported() {
			continue
		}
		ft := derefType(sf.Type)
		enumDef, ok := s.enumsByType[ft]
		if !ok {
			continue
		}
		name := gqlFieldName(sf)
		rawVal, exists := rawArgs[name]
		if !exists || rawVal == nil {
			continue
		}
		strVal := fmt.Sprint(rawVal)
		if !enumDef.Allowed[strVal] {
			return fmt.Errorf("graphql: invalid value %q for enum %s", strVal, enumDef.Name)
		}
	}
	return nil
}
