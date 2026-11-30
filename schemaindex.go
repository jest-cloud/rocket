package rocket

// The executor's view of the schema: graphql-go-tools parses and normalizes
// the SDL (and validates operations against that document); this index is
// what execution walks, the way graphql-js walks a GraphQLSchema.

import (
	"strings"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

type typeKind int

const (
	kindScalar typeKind = iota
	kindObject
	kindInterface
	kindUnion
	kindEnum
	kindInputObject
)

func (k typeKind) String() string {
	switch k {
	case kindObject:
		return "OBJECT"
	case kindInterface:
		return "INTERFACE"
	case kindUnion:
		return "UNION"
	case kindEnum:
		return "ENUM"
	case kindInputObject:
		return "INPUT_OBJECT"
	}
	return "SCALAR"
}

// typeRef is a type reference: a named type, a list or a non-null wrapper.
type typeRef struct {
	name    string // named types only
	list    bool
	nonNull bool
	of      *typeRef
}

func (t *typeRef) String() string {
	switch {
	case t.nonNull:
		return t.of.String() + "!"
	case t.list:
		return "[" + t.of.String() + "]"
	}
	return t.name
}

// namedType is the innermost named type.
func (t *typeRef) namedType() string {
	for t.of != nil {
		t = t.of
	}
	return t.name
}

type inputValueDef struct {
	name         string
	description  string
	typ          *typeRef
	hasDefault   bool
	defaultValue ast.Value // in the schema document
	deprecated   bool
	reason       string
}

type fieldDef struct {
	name        string
	description string
	typ         *typeRef
	typString   string // typ.String(), computed once
	args        []*inputValueDef
	deprecated  bool
	reason      string
}

// returnType is the field's type as SDL prints it (ResolveInfo.ReturnType).
func (f *fieldDef) returnType() string {
	if f.typString != "" {
		return f.typString
	}
	return f.typ.String()
}

type enumValueDef struct {
	name        string
	description string
	deprecated  bool
	reason      string
}

type typeDef struct {
	name        string
	description string
	kind        typeKind
	fields      []*fieldDef
	fieldMap    map[string]*fieldDef
	interfaces  []string
	// possible are a union's members or an interface's implementations.
	possible    []string
	possibleSet map[string]bool
	enumValues  []*enumValueDef
	enumSet     map[string]bool
	inputFields []*inputValueDef
	specifiedBy string
}

func (t *typeDef) field(name string) *fieldDef { return t.fieldMap[name] }

func (t *typeDef) isAbstract() bool { return t.kind == kindInterface || t.kind == kindUnion }

func (t *typeDef) isComposite() bool { return t.kind == kindObject || t.isAbstract() }

type directiveDef struct {
	name        string
	description string
	locations   []string
	args        []*inputValueDef
	repeatable  bool
}

type schemaIndex struct {
	doc          *ast.Document
	types        map[string]*typeDef
	order        []string
	directives   []*directiveDef
	query        string
	mutation     string
	subscription string
	description  string
}

func (s *schemaIndex) typ(name string) *typeDef { return s.types[name] }

func (s *schemaIndex) rootType(op ast.OperationType) *typeDef {
	switch op {
	case ast.OperationTypeMutation:
		return s.types[s.mutation]
	case ast.OperationTypeSubscription:
		return s.types[s.subscription]
	}
	return s.types[s.query]
}

// buildIndex reads a parsed, normalized schema document. Type extensions
// left in the document are merged into their types.
func buildIndex(doc *ast.Document) *schemaIndex {
	s := &schemaIndex{doc: doc, types: map[string]*typeDef{}, query: "Query", mutation: "Mutation", subscription: "Subscription"}
	get := func(name string, kind typeKind) *typeDef {
		t := s.types[name]
		if t == nil {
			t = &typeDef{name: name, kind: kind, fieldMap: map[string]*fieldDef{}, possibleSet: map[string]bool{}, enumSet: map[string]bool{}}
			s.types[name] = t
			s.order = append(s.order, name)
		}
		return t
	}
	addFields := func(t *typeDef, refs []int) {
		for _, ref := range refs {
			f := s.fieldDef(ref)
			if strings.HasPrefix(f.name, "__") || t.fieldMap[f.name] != nil {
				continue // __typename (added to every type), __schema, __type
			}
			t.fields = append(t.fields, f)
			t.fieldMap[f.name] = f
		}
	}
	addInterfaces := func(t *typeDef, refs []int) {
		for _, ref := range refs {
			t.interfaces = appendUnique(t.interfaces, doc.TypeNameString(ref))
		}
	}
	for _, node := range doc.RootNodes {
		switch node.Kind {
		case ast.NodeKindObjectTypeDefinition, ast.NodeKindObjectTypeExtension:
			var def ast.ObjectTypeDefinition
			if node.Kind == ast.NodeKindObjectTypeDefinition {
				def = doc.ObjectTypeDefinitions[node.Ref]
			} else {
				def = doc.ObjectTypeExtensions[node.Ref].ObjectTypeDefinition
			}
			t := get(doc.Input.ByteSliceString(def.Name), kindObject)
			t.kind = kindObject
			t.description = s.description2(t.description, def.Description)
			addFields(t, def.FieldsDefinition.Refs)
			addInterfaces(t, def.ImplementsInterfaces.Refs)
		case ast.NodeKindInterfaceTypeDefinition, ast.NodeKindInterfaceTypeExtension:
			var def ast.InterfaceTypeDefinition
			if node.Kind == ast.NodeKindInterfaceTypeDefinition {
				def = doc.InterfaceTypeDefinitions[node.Ref]
			} else {
				def = doc.InterfaceTypeExtensions[node.Ref].InterfaceTypeDefinition
			}
			t := get(doc.Input.ByteSliceString(def.Name), kindInterface)
			t.kind = kindInterface
			t.description = s.description2(t.description, def.Description)
			addFields(t, def.FieldsDefinition.Refs)
			addInterfaces(t, def.ImplementsInterfaces.Refs)
		case ast.NodeKindUnionTypeDefinition, ast.NodeKindUnionTypeExtension:
			var def ast.UnionTypeDefinition
			if node.Kind == ast.NodeKindUnionTypeDefinition {
				def = doc.UnionTypeDefinitions[node.Ref]
			} else {
				def = doc.UnionTypeExtensions[node.Ref].UnionTypeDefinition
			}
			t := get(doc.Input.ByteSliceString(def.Name), kindUnion)
			t.kind = kindUnion
			t.description = s.description2(t.description, def.Description)
			for _, ref := range def.UnionMemberTypes.Refs {
				m := doc.TypeNameString(ref)
				if !t.possibleSet[m] {
					t.possible = append(t.possible, m)
					t.possibleSet[m] = true
				}
			}
		case ast.NodeKindEnumTypeDefinition, ast.NodeKindEnumTypeExtension:
			var def ast.EnumTypeDefinition
			if node.Kind == ast.NodeKindEnumTypeDefinition {
				def = doc.EnumTypeDefinitions[node.Ref]
			} else {
				def = doc.EnumTypeExtensions[node.Ref].EnumTypeDefinition
			}
			t := get(doc.Input.ByteSliceString(def.Name), kindEnum)
			t.kind = kindEnum
			t.description = s.description2(t.description, def.Description)
			for _, ref := range def.EnumValuesDefinition.Refs {
				ev := doc.EnumValueDefinitions[ref]
				name := doc.Input.ByteSliceString(ev.EnumValue)
				if t.enumSet[name] {
					continue
				}
				d := &enumValueDef{name: name, description: s.descriptionString(ev.Description)}
				d.deprecated, d.reason = s.deprecation(ev.Directives.Refs)
				t.enumValues = append(t.enumValues, d)
				t.enumSet[name] = true
			}
		case ast.NodeKindInputObjectTypeDefinition, ast.NodeKindInputObjectTypeExtension:
			var def ast.InputObjectTypeDefinition
			if node.Kind == ast.NodeKindInputObjectTypeDefinition {
				def = doc.InputObjectTypeDefinitions[node.Ref]
			} else {
				def = doc.InputObjectTypeExtensions[node.Ref].InputObjectTypeDefinition
			}
			t := get(doc.Input.ByteSliceString(def.Name), kindInputObject)
			t.kind = kindInputObject
			t.description = s.description2(t.description, def.Description)
			for _, ref := range def.InputFieldsDefinition.Refs {
				iv := s.inputValue(ref)
				dup := false
				for _, x := range t.inputFields {
					dup = dup || x.name == iv.name
				}
				if !dup {
					t.inputFields = append(t.inputFields, iv)
				}
			}
		case ast.NodeKindScalarTypeDefinition, ast.NodeKindScalarTypeExtension:
			var def ast.ScalarTypeDefinition
			if node.Kind == ast.NodeKindScalarTypeDefinition {
				def = doc.ScalarTypeDefinitions[node.Ref]
			} else {
				def = doc.ScalarTypeExtensions[node.Ref].ScalarTypeDefinition
			}
			t := get(doc.Input.ByteSliceString(def.Name), kindScalar)
			t.description = s.description2(t.description, def.Description)
			for _, d := range def.Directives.Refs {
				if doc.DirectiveNameString(d) == "specifiedBy" {
					if v, ok := doc.DirectiveArgumentValueByName(d, []byte("url")); ok && v.Kind == ast.ValueKindString {
						t.specifiedBy = doc.StringValueContentString(v.Ref)
					}
				}
			}
		case ast.NodeKindDirectiveDefinition:
			def := doc.DirectiveDefinitions[node.Ref]
			d := &directiveDef{
				name:        doc.Input.ByteSliceString(def.Name),
				description: s.descriptionString(def.Description),
				repeatable:  def.Repeatable.IsRepeatable,
			}
			it := def.DirectiveLocations.Iterable()
			for it.Next() {
				d.locations = append(d.locations, it.Value().LiteralString())
			}
			for _, ref := range def.ArgumentsDefinition.Refs {
				d.args = append(d.args, s.inputValue(ref))
			}
			s.directives = append(s.directives, d)
		case ast.NodeKindSchemaDefinition:
			def := doc.SchemaDefinitions[node.Ref]
			for _, ref := range def.RootOperationTypeDefinitions.Refs {
				rot := doc.RootOperationTypeDefinitions[ref]
				name := doc.Input.ByteSliceString(rot.NamedType.Name)
				switch rot.OperationType {
				case ast.OperationTypeQuery:
					s.query = name
				case ast.OperationTypeMutation:
					s.mutation = name
				case ast.OperationTypeSubscription:
					s.subscription = name
				}
			}
		}
	}
	// Interface implementations, in type order.
	for _, name := range s.order {
		t := s.types[name]
		if t.kind != kindObject && t.kind != kindInterface {
			continue
		}
		for _, iname := range t.interfaces {
			if it := s.types[iname]; it != nil && t.kind == kindObject && !it.possibleSet[name] {
				it.possible = append(it.possible, name)
				it.possibleSet[name] = true
			}
		}
	}
	return s
}

func appendUnique(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}

func (s *schemaIndex) fieldDef(ref int) *fieldDef {
	doc := s.doc
	def := doc.FieldDefinitions[ref]
	f := &fieldDef{
		name:        doc.Input.ByteSliceString(def.Name),
		description: s.descriptionString(def.Description),
		typ:         s.typeRefOf(doc, def.Type),
	}
	f.typString = f.typ.String()
	for _, a := range def.ArgumentsDefinition.Refs {
		f.args = append(f.args, s.inputValue(a))
	}
	f.deprecated, f.reason = s.deprecation(def.Directives.Refs)
	return f
}

func (s *schemaIndex) inputValue(ref int) *inputValueDef {
	doc := s.doc
	def := doc.InputValueDefinitions[ref]
	iv := &inputValueDef{
		name:        doc.Input.ByteSliceString(def.Name),
		description: s.descriptionString(def.Description),
		typ:         s.typeRefOf(doc, def.Type),
		hasDefault:  def.DefaultValue.IsDefined,
	}
	if iv.hasDefault {
		iv.defaultValue = def.DefaultValue.Value
	}
	iv.deprecated, iv.reason = s.deprecation(def.Directives.Refs)
	return iv
}

// typeRefOf converts a type reference of any document (schema or operation).
func (s *schemaIndex) typeRefOf(doc *ast.Document, ref int) *typeRef {
	t := doc.Types[ref]
	switch t.TypeKind {
	case ast.TypeKindNonNull:
		return &typeRef{nonNull: true, of: s.typeRefOf(doc, t.OfType)}
	case ast.TypeKindList:
		return &typeRef{list: true, of: s.typeRefOf(doc, t.OfType)}
	}
	return &typeRef{name: doc.Input.ByteSliceString(t.Name)}
}

func (s *schemaIndex) deprecation(directiveRefs []int) (bool, string) {
	doc := s.doc
	for _, d := range directiveRefs {
		if doc.DirectiveNameString(d) != "deprecated" {
			continue
		}
		if v, ok := doc.DirectiveArgumentValueByName(d, []byte("reason")); ok && v.Kind == ast.ValueKindString {
			return true, stringValue(doc, v.Ref)
		}
		return true, "No longer supported"
	}
	return false, ""
}

func (s *schemaIndex) descriptionString(d ast.Description) string {
	if !d.IsDefined {
		return ""
	}
	raw := s.doc.Input.ByteSliceString(d.Content)
	if d.IsBlockString {
		return blockStringValue(raw)
	}
	return unescapeGraphQLString(raw)
}

func (s *schemaIndex) description2(prev string, d ast.Description) string {
	if prev != "" {
		return prev
	}
	return s.descriptionString(d)
}
