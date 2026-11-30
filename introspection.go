package rocket

// Introspection (__schema, __type) through the executor: the meta fields
// resolve to objects of the introspection types the base schema defines, and
// the operation's selections complete them like any other object, so aliases,
// fragments and __typename work and only what was selected is returned.

import (
	"strings"
)

var (
	introSchemaType = &typeRef{nonNull: true, of: &typeRef{name: "__Schema"}}
	introTypeType   = &typeRef{name: "__Type"}
)

// introValue is a value whose fields the executor reads from the value
// itself instead of a resolver.
type introValue interface {
	introField(name string, args map[string]interface{}) interface{}
}

func (e *execution) completeIntrospection(t *typeRef, cf *collectedField, path *pathNode, value interface{}) (interface{}, bool, bool) {
	query := e.schema.index.typ(e.schema.index.query)
	fd := &fieldDef{name: cf.name, typ: t}
	out, thrown := e.completeValue(t, query, fd, cf, path, value)
	if thrown && !t.nonNull {
		return nil, true, false
	}
	return out, true, thrown
}

func (s *schemaIndex) introspectSchema() interface{} { return &introSchema{s: s} }

func (s *schemaIndex) introspectType(name string) interface{} {
	if s.types[name] == nil {
		return nil
	}
	return &introType{s: s, ref: &typeRef{name: name}}
}

type introSchema struct{ s *schemaIndex }

func (x *introSchema) introField(name string, _ map[string]interface{}) interface{} {
	s := x.s
	switch name {
	case "description":
		if s.description == "" {
			return nil
		}
		return s.description
	case "types":
		out := []interface{}{}
		for _, n := range s.order {
			out = append(out, &introType{s: s, ref: &typeRef{name: n}})
		}
		return out
	case "queryType":
		return s.introspectType(s.query)
	case "mutationType":
		return s.introspectType(s.mutation)
	case "subscriptionType":
		return s.introspectType(s.subscription)
	case "directives":
		out := []interface{}{}
		for _, d := range s.directives {
			out = append(out, &introDirective{s: s, d: d})
		}
		return out
	case "__typename":
		return "__Schema"
	}
	return nil
}

type introType struct {
	s   *schemaIndex
	ref *typeRef
}

func includeDeprecated(args map[string]interface{}) bool {
	b, _ := args["includeDeprecated"].(bool)
	return b
}

func (x *introType) introField(name string, args map[string]interface{}) interface{} {
	s, ref := x.s, x.ref
	if ref.nonNull || ref.list {
		switch name {
		case "kind":
			if ref.nonNull {
				return "NON_NULL"
			}
			return "LIST"
		case "ofType":
			return &introType{s: s, ref: ref.of}
		}
		return nil
	}
	td := s.types[ref.name]
	if td == nil {
		return nil
	}
	switch name {
	case "kind":
		return td.kind.String()
	case "name":
		return td.name
	case "description":
		if td.description == "" {
			return nil
		}
		return td.description
	case "specifiedByURL":
		if td.specifiedBy == "" {
			return nil
		}
		return td.specifiedBy
	case "fields":
		if td.kind != kindObject && td.kind != kindInterface {
			return nil
		}
		out := []interface{}{}
		for _, f := range td.fields {
			if f.deprecated && !includeDeprecated(args) {
				continue
			}
			out = append(out, &introField{s: s, f: f})
		}
		return out
	case "interfaces":
		if td.kind != kindObject && td.kind != kindInterface {
			return nil
		}
		out := []interface{}{}
		for _, n := range td.interfaces {
			out = append(out, &introType{s: s, ref: &typeRef{name: n}})
		}
		return out
	case "possibleTypes":
		if !td.isAbstract() {
			return nil
		}
		out := []interface{}{}
		for _, n := range td.possible {
			out = append(out, &introType{s: s, ref: &typeRef{name: n}})
		}
		return out
	case "enumValues":
		if td.kind != kindEnum {
			return nil
		}
		out := []interface{}{}
		for _, v := range td.enumValues {
			if v.deprecated && !includeDeprecated(args) {
				continue
			}
			out = append(out, &introEnumValue{v: v})
		}
		return out
	case "inputFields":
		if td.kind != kindInputObject {
			return nil
		}
		return x.s.introInputValues(td.inputFields, args)
	}
	return nil
}

func (s *schemaIndex) introInputValues(defs []*inputValueDef, args map[string]interface{}) []interface{} {
	out := []interface{}{}
	for _, iv := range defs {
		if iv.deprecated && !includeDeprecated(args) {
			continue
		}
		out = append(out, &introInputValue{s: s, iv: iv})
	}
	return out
}

type introField struct {
	s *schemaIndex
	f *fieldDef
}

func (x *introField) introField(name string, args map[string]interface{}) interface{} {
	f := x.f
	switch name {
	case "name":
		return f.name
	case "description":
		if f.description == "" {
			return nil
		}
		return f.description
	case "args":
		return x.s.introInputValues(f.args, args)
	case "type":
		return &introType{s: x.s, ref: f.typ}
	case "isDeprecated":
		return f.deprecated
	case "deprecationReason":
		if !f.deprecated {
			return nil
		}
		return f.reason
	}
	return nil
}

type introInputValue struct {
	s  *schemaIndex
	iv *inputValueDef
}

func (x *introInputValue) introField(name string, _ map[string]interface{}) interface{} {
	iv := x.iv
	switch name {
	case "name":
		return iv.name
	case "description":
		if iv.description == "" {
			return nil
		}
		return iv.description
	case "type":
		return &introType{s: x.s, ref: iv.typ}
	case "defaultValue":
		if !iv.hasDefault {
			return nil
		}
		b, err := x.s.doc.PrintValueBytes(iv.defaultValue, nil)
		if err != nil {
			return nil
		}
		return strings.TrimSpace(string(b))
	case "isDeprecated":
		return iv.deprecated
	case "deprecationReason":
		if !iv.deprecated {
			return nil
		}
		return iv.reason
	}
	return nil
}

type introEnumValue struct{ v *enumValueDef }

func (x *introEnumValue) introField(name string, _ map[string]interface{}) interface{} {
	v := x.v
	switch name {
	case "name":
		return v.name
	case "description":
		if v.description == "" {
			return nil
		}
		return v.description
	case "isDeprecated":
		return v.deprecated
	case "deprecationReason":
		if !v.deprecated {
			return nil
		}
		return v.reason
	}
	return nil
}

type introDirective struct {
	s *schemaIndex
	d *directiveDef
}

func (x *introDirective) introField(name string, args map[string]interface{}) interface{} {
	d := x.d
	switch name {
	case "name":
		return d.name
	case "description":
		if d.description == "" {
			return nil
		}
		return d.description
	case "locations":
		out := make([]interface{}, len(d.locations))
		for i, l := range d.locations {
			out[i] = l
		}
		return out
	case "args":
		return x.s.introInputValues(d.args, args)
	case "isRepeatable":
		return d.repeatable
	}
	return nil
}
