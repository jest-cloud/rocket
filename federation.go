package rocket

// Federation: the definitions a subgraph needs that its SDL may leave out,
// `_service`, and `_entities` as @apollo/subgraph 2.x's entitiesResolver
// does it (gap R12).

import (
	"fmt"
	"strings"
	"sync"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
)

var federationDirectives = map[string]string{
	"key":          `directive @key(fields: _FieldSet!, resolvable: Boolean = true) repeatable on OBJECT | INTERFACE`,
	"extends":      `directive @extends on OBJECT | INTERFACE`,
	"external":     `directive @external(reason: String) on OBJECT | FIELD_DEFINITION`,
	"requires":     `directive @requires(fields: _FieldSet!) on FIELD_DEFINITION`,
	"provides":     `directive @provides(fields: _FieldSet!) on FIELD_DEFINITION`,
	"shareable":    `directive @shareable repeatable on OBJECT | FIELD_DEFINITION`,
	"inaccessible": `directive @inaccessible on FIELD_DEFINITION | OBJECT | INTERFACE | UNION | ARGUMENT_DEFINITION | SCALAR | ENUM | ENUM_VALUE | INPUT_OBJECT | INPUT_FIELD_DEFINITION`,
	"tag":          `directive @tag(name: String!) repeatable on FIELD_DEFINITION | INTERFACE | OBJECT | UNION | ARGUMENT_DEFINITION | SCALAR | ENUM | ENUM_VALUE | INPUT_OBJECT | INPUT_FIELD_DEFINITION`,
	"override":     `directive @override(from: String!) on FIELD_DEFINITION`,
}

var federationDirectiveOrder = []string{"key", "extends", "external", "requires", "provides", "shareable", "inaccessible", "tag", "override"}

// sdlFacts is what the preamble needs to know about the user's SDL.
type sdlFacts struct {
	defined    map[string]bool // type and directive names with a definition
	extended   map[string]bool // type names with only extensions so far
	queryField map[string]bool // fields of Query (definitions and extensions)
	entities   []string        // types with @key, in document order
}

func scanSDL(sdl string) (*sdlFacts, error) {
	doc, report := astparser.ParseGraphqlDocumentString(sdl)
	if report.HasErrors() {
		return nil, fmt.Errorf("failed to parse schema: %v", report.Error())
	}
	f := &sdlFacts{defined: map[string]bool{}, extended: map[string]bool{}, queryField: map[string]bool{}}
	entitySeen := map[string]bool{}
	object := func(def ast.ObjectTypeDefinition, isDef bool) {
		name := doc.Input.ByteSliceString(def.Name)
		if isDef {
			f.defined[name] = true
		} else {
			f.extended[name] = true
		}
		if name == "Query" {
			for _, ref := range def.FieldsDefinition.Refs {
				f.queryField[doc.FieldDefinitionNameString(ref)] = true
			}
		}
		for _, d := range def.Directives.Refs {
			if doc.DirectiveNameString(d) == "key" && !entitySeen[name] {
				entitySeen[name] = true
				f.entities = append(f.entities, name)
			}
		}
	}
	for _, node := range doc.RootNodes {
		switch node.Kind {
		case ast.NodeKindObjectTypeDefinition:
			object(doc.ObjectTypeDefinitions[node.Ref], true)
		case ast.NodeKindObjectTypeExtension:
			object(doc.ObjectTypeExtensions[node.Ref].ObjectTypeDefinition, false)
		case ast.NodeKindInterfaceTypeDefinition:
			f.defined[doc.Input.ByteSliceString(doc.InterfaceTypeDefinitions[node.Ref].Name)] = true
		case ast.NodeKindUnionTypeDefinition:
			f.defined[doc.Input.ByteSliceString(doc.UnionTypeDefinitions[node.Ref].Name)] = true
		case ast.NodeKindEnumTypeDefinition:
			f.defined[doc.Input.ByteSliceString(doc.EnumTypeDefinitions[node.Ref].Name)] = true
		case ast.NodeKindInputObjectTypeDefinition:
			f.defined[doc.Input.ByteSliceString(doc.InputObjectTypeDefinitions[node.Ref].Name)] = true
		case ast.NodeKindScalarTypeDefinition:
			f.defined[doc.Input.ByteSliceString(doc.ScalarTypeDefinitions[node.Ref].Name)] = true
		case ast.NodeKindDirectiveDefinition:
			f.defined["@"+doc.Input.ByteSliceString(doc.DirectiveDefinitions[node.Ref].Name)] = true
		}
	}
	return f, nil
}

// preamble returns the definitions to put before the user's SDL: the
// federation definitions it lacks, and an empty root type for every root
// type the SDL only extends (gap R4: `extend type Mutation` alone left the
// schema without a mutation root). suffix goes after the user's SDL: the
// `_entities`/`_service` extension of Query, which must not come before
// Query's definition (the base-schema merge adds __schema and __type to the
// first node named Query).
func preamble(f *sdlFacts, federation bool) (prefix, suffix string) {
	var b strings.Builder
	addQueryFields := []string{}
	if federation {
		for _, name := range federationDirectiveOrder {
			if !f.defined["@"+name] {
				b.WriteString(federationDirectives[name] + "\n")
			}
		}
		if !f.defined["_FieldSet"] {
			b.WriteString("scalar _FieldSet\n")
		}
		if !f.defined["_Any"] {
			b.WriteString("scalar _Any\n")
		}
		if !f.defined["_Service"] {
			b.WriteString("type _Service {\n  sdl: String\n}\n")
		}
		if len(f.entities) > 0 && !f.defined["_Entity"] {
			b.WriteString("union _Entity = " + strings.Join(f.entities, " | ") + "\n")
		}
		if len(f.entities) > 0 && !f.queryField["_entities"] {
			addQueryFields = append(addQueryFields, "  _entities(representations: [_Any!]!): [_Entity]!")
		}
		if !f.queryField["_service"] {
			addQueryFields = append(addQueryFields, "  _service: _Service!")
		}
	}
	for _, root := range []string{"Query", "Mutation", "Subscription"} {
		needed := f.extended[root] || (root == "Query" && len(addQueryFields) > 0)
		if needed && !f.defined[root] {
			b.WriteString("type " + root + "\n")
		}
	}
	if len(addQueryFields) > 0 {
		suffix = "extend type Query {\n" + strings.Join(addQueryFields, "\n") + "\n}\n"
	}
	return b.String(), suffix
}

// serviceResolver is `_service`: the SDL as given (the subgraph's own SDL,
// without the definitions Rocket adds).
func serviceResolver(sdl string) FieldResolveFn {
	return func(ResolveParams) (interface{}, error) {
		return map[string]interface{}{"sdl": sdl}, nil
	}
}

// entitiesResolver is @apollo/subgraph's entitiesResolver. An unknown
// __typename fails the whole field; a reference resolver's error fails only
// its item (the item value is the error, which completeValue records at
// ["_entities", i]). Without a reference resolver the representation itself
// is the entity. Reference resolvers run concurrently, as TS's promises do.
func (s *Schema) entitiesResolver(p ResolveParams) (interface{}, error) {
	reps, _ := p.Args["representations"].([]interface{})
	out := make([]interface{}, len(reps))
	type job struct {
		i        int
		typename string
		rep      map[string]interface{}
		resolve  EntityResolveFn
	}
	var jobs []job
	for i, rep := range reps {
		repMap, _ := rep.(map[string]interface{})
		typename := templateString(repMap["__typename"])
		td := s.index.typ(typename)
		if td == nil || (td.kind != kindObject && td.kind != kindInterface) {
			return nil, fmt.Errorf("The _entities resolver tried to load an entity for type \"%s\", but no object or interface type of that name was found in the schema", typename)
		}
		if fn, ok := s.entityResolvers[typename]; ok {
			jobs = append(jobs, job{i: i, typename: typename, rep: repMap, resolve: fn})
			continue
		}
		out[i] = &entityValue{typename: typename, value: repMap}
	}
	run := func(j job) {
		defer func() {
			if r := recover(); r != nil {
				out[j.i] = panicError(r)
			}
		}()
		item := p
		item.Info.Path = append(append([]interface{}(nil), p.Info.Path...), j.i)
		v, err := j.resolve(item, j.rep)
		switch {
		case err != nil:
			out[j.i] = err
		case isNilValue(v):
			out[j.i] = nil
		default:
			out[j.i] = &entityValue{typename: j.typename, value: v}
		}
	}
	// All but the last in their own goroutines; the last runs here.
	var wg sync.WaitGroup
	for k := 0; k < len(jobs)-1; k++ {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			run(j)
		}(jobs[k])
	}
	if len(jobs) > 0 {
		run(jobs[len(jobs)-1])
	}
	wg.Wait()
	return out, nil
}

// templateString is `${value}`.
func templateString(v interface{}) string {
	switch x := v.(type) {
	case nil:
		return "undefined"
	case string:
		return x
	}
	if k, n, str, b := jsPrimitive(v); k == jsNumber {
		return FormatJSNumber(n)
	} else if k == jsString {
		return str
	} else if k == jsBoolean {
		if b {
			return "true"
		}
		return "false"
	}
	return fmt.Sprint(v)
}
