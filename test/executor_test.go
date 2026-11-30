package rocket_test

// Executor behaviour against graphql-js 16 (gaps R1-R13 in
// apps/backend-fulfillment/docs/graphql-gate.md). Expected bodies are
// what graphql-js's execute() + JSON.stringify produce for the same schema
// and resolvers.

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jest-cloud/rocket"
)

const execSDL = `
type Query {
  hello: String
  item(id: ID!): Item
  items: [Item!]
  maybeItems: [Item]
  must: Item!
  boom: String
  nums: Nums
  search: [SearchResult]
  node: Node
  enumValue: Color
  echo(i: Int, f: Float, s: String, id: ID, b: Boolean, c: Color, in: EchoInput, list: [Int!]): String
}

extend type Mutation {
  first: Item
  second: Item
  fail: Item
}

extend type Subscription {
  ticks(n: Int!): Tick!
}

type Tick { n: Int! label: String! }

interface Node { id: ID! }

type Item implements Node @key(fields: "id") {
  id: ID!
  name: String!
  note: String
  extra: String
}

type Other @key(fields: "code") {
  code: String!
  label: String
}

type Nums {
  int: Int
  float: Float
  intList: [Int]
  str: String
  id: ID
  bool: Boolean
}

union SearchResult = Item | Other

enum Color { RED GREEN }

input EchoInput { a: Int, b: String = "dflt", c: [String!] }
`

type execModule struct {
	query    map[string]rocket.FieldResolveFn
	mutation map[string]rocket.FieldResolveFn
	subs     map[string]rocket.SubscriptionResolveFn
	types    map[string]map[string]rocket.FieldResolveFn
	entities map[string]rocket.EntityResolveFn
}

func (m *execModule) QueryResolvers() map[string]rocket.FieldResolveFn               { return m.query }
func (m *execModule) MutationResolvers() map[string]rocket.FieldResolveFn            { return m.mutation }
func (m *execModule) SubscriptionResolvers() map[string]rocket.SubscriptionResolveFn { return m.subs }
func (m *execModule) TypeResolvers() map[string]map[string]rocket.FieldResolveFn {
	return m.types
}
func (m *execModule) EntityResolvers() map[string]rocket.EntityResolveFn { return m.entities }

type withCode struct{ msg string }

func (e withCode) Error() string { return e.msg }
func (e withCode) Extensions() map[string]interface{} {
	return map[string]interface{}{"code": "FORBIDDEN"}
}

func item(id, name string) map[string]interface{} {
	return map[string]interface{}{"id": id, "name": name, "note": "n-" + id}
}

func newExecSchema(t *testing.T, cfg rocket.Config) (*rocket.Schema, *[]string) {
	t.Helper()
	var order []string
	var orderMu = make(chan struct{}, 1)
	record := func(s string) {
		orderMu <- struct{}{}
		order = append(order, s)
		<-orderMu
	}
	m := &execModule{
		query: map[string]rocket.FieldResolveFn{
			"hello": func(p rocket.ResolveParams) (interface{}, error) { return "world", nil },
			"item": func(p rocket.ResolveParams) (interface{}, error) {
				id, _ := p.Args["id"].(string)
				if id == "none" {
					return nil, nil
				}
				if id == "noname" {
					return map[string]interface{}{"id": id}, nil
				}
				return item(id, "Item "+id), nil
			},
			"items": func(p rocket.ResolveParams) (interface{}, error) {
				return []map[string]interface{}{item("1", "a"), {"id": "2"}, item("3", "c")}, nil
			},
			"maybeItems": func(p rocket.ResolveParams) (interface{}, error) {
				return []interface{}{item("1", "a"), map[string]interface{}{"id": "2"}, nil}, nil
			},
			"must": func(p rocket.ResolveParams) (interface{}, error) { return nil, nil },
			"boom": func(p rocket.ResolveParams) (interface{}, error) {
				return nil, withCode{msg: "nope"}
			},
			"nums": func(p rocket.ResolveParams) (interface{}, error) {
				return map[string]interface{}{"int": math.Inf(1), "float": math.NaN(), "intList": []interface{}{1.0, 3e9, 2.5}, "str": 1234567.0, "id": 1e21, "bool": 0.0}, nil
			},
			"search": func(p rocket.ResolveParams) (interface{}, error) {
				return []interface{}{
					map[string]interface{}{"__typename": "Item", "id": "1", "name": "a"},
					map[string]interface{}{"__typename": "Other", "code": "x"},
					map[string]interface{}{"code": "y"},
					map[string]interface{}{"__typename": "Nums"},
				}, nil
			},
			"enumValue": func(p rocket.ResolveParams) (interface{}, error) { return "BLUE", nil },
			"echo": func(p rocket.ResolveParams) (interface{}, error) {
				b, _ := rocket.MarshalJS(p.Args)
				return string(b), nil
			},
		},
		mutation: map[string]rocket.FieldResolveFn{
			"first": func(p rocket.ResolveParams) (interface{}, error) {
				time.Sleep(20 * time.Millisecond)
				record("first")
				return item("m1", "first"), nil
			},
			"second": func(p rocket.ResolveParams) (interface{}, error) {
				record("second")
				return item("m2", "second"), nil
			},
			"fail": func(p rocket.ResolveParams) (interface{}, error) {
				record("fail")
				return nil, errors.New("mutation failed")
			},
		},
		subs: map[string]rocket.SubscriptionResolveFn{
			"ticks": func(p rocket.ResolveParams) (<-chan interface{}, error) {
				n, _ := p.Args["n"].(int64)
				if n < 0 {
					return nil, errors.New("n must be positive")
				}
				ch := make(chan interface{})
				go func() {
					defer close(ch)
					for i := int64(1); i <= n; i++ {
						ev := map[string]interface{}{"n": i, "label": "t"}
						if i == 2 {
							ev["label"] = nil // a non-null violation in one event
						}
						select {
						case ch <- ev:
						case <-p.Context.Done():
							return
						}
					}
				}()
				return ch, nil
			},
		},
		types: map[string]map[string]rocket.FieldResolveFn{
			"Item": {
				"extra": func(p rocket.ResolveParams) (interface{}, error) {
					src, _ := p.Source.(map[string]interface{})
					if src["id"] == "3" {
						return nil, errors.New("extra failed")
					}
					return "x-" + src["id"].(string), nil
				},
			},
		},
		entities: map[string]rocket.EntityResolveFn{
			"Item": func(p rocket.ResolveParams, rep map[string]interface{}) (interface{}, error) {
				switch rep["id"] {
				case "gone":
					return nil, nil
				case "bad":
					return nil, errors.New("cannot load item bad")
				}
				return item(rep["id"].(string), "resolved"), nil
			},
		},
	}
	cfg.SchemaSDL = execSDL
	cfg.Federation.Enabled = true
	s, err := rocket.BuildSchema(cfg, m)
	if err != nil {
		t.Fatalf("BuildSchema: %v", err)
	}
	return s, &order
}

func body(t *testing.T, r *rocket.Result) string {
	t.Helper()
	b, err := r.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestExecutor(t *testing.T) {
	s, _ := newExecSchema(t, rocket.Config{})
	cases := []struct {
		name, query, op string
		vars            map[string]interface{}
		want            string
	}{
		{
			name:  "order follows the selection with aliases, fragments and __typename only when selected",
			query: `query Q { item(id: "1") { name b: id ...F extra ... on Item { note id } } __typename } fragment F on Item { note name }`,
			op:    "Q",
			want:  `{"data":{"item":{"name":"Item 1","b":"1","note":"n-1","extra":"x-1","id":"1"},"__typename":"Query"}}`,
		},
		{
			name:  "operation picked by name",
			query: `query A { hello } query B { item(id: "2") { id } }`,
			op:    "B",
			want:  `{"data":{"item":{"id":"2"}}}`,
		},
		{
			name:  "unknown operation name",
			query: `query A { hello }`,
			op:    "Z",
			want:  `{"errors":[{"message":"Unknown operation named \"Z\"."}]}`,
		},
		{
			name:  "skip and include, with variables",
			query: `query($no: Boolean!) { item(id: "1") { id name @skip(if: true) note @include(if: $no) ... on Item @include(if: false) { extra } } }`,
			vars:  map[string]interface{}{"no": false},
			want:  `{"data":{"item":{"id":"1"}}}`,
		},
		{
			name:  "null in a non-null field bubbles to the nullable parent",
			query: `{ item(id: "noname") { id name } hello }`,
			want:  `{"errors":[{"message":"Cannot return null for non-nullable field Item.name.","locations":[{"line":1,"column":27}],"path":["item","name"]}],"data":{"item":null,"hello":"world"}}`,
		},
		{
			name:  "a non-null list item bubbles through the list; resolver errors keep their path",
			query: `{ items { id name extra } }`,
			want:  `{"errors":[{"message":"Cannot return null for non-nullable field Item.name.","locations":[{"line":1,"column":14}],"path":["items",1,"name"]},{"message":"extra failed","locations":[{"line":1,"column":19}],"path":["items",2,"extra"]}],"data":{"items":null}}`,
		},
		{
			name:  "a nullable list item becomes null alone",
			query: `{ maybeItems { id name } }`,
			want:  `{"errors":[{"message":"Cannot return null for non-nullable field Item.name.","locations":[{"line":1,"column":19}],"path":["maybeItems",1,"name"]}],"data":{"maybeItems":[{"id":"1","name":"a"},null,null]}}`,
		},
		{
			name:  "a non-null root field nulls data",
			query: `{ hello must { id } }`,
			want:  `{"errors":[{"message":"Cannot return null for non-nullable field Query.must.","locations":[{"line":1,"column":9}],"path":["must"]}],"data":null}`,
		},
		{
			name:  "resolver errors keep partial data and their extensions",
			query: `{ boom hello }`,
			want:  `{"errors":[{"message":"nope","locations":[{"line":1,"column":3}],"path":["boom"],"extensions":{"code":"FORBIDDEN"}}],"data":{"boom":null,"hello":"world"}}`,
		},
		{
			name:  "leaf serialization: graphql-js messages, JS number text",
			query: `{ nums { int float intList str id bool } }`,
			want:  `{"errors":[{"message":"Int cannot represent non-integer value: Infinity","locations":[{"line":1,"column":10}],"path":["nums","int"]},{"message":"Float cannot represent non numeric value: NaN","locations":[{"line":1,"column":14}],"path":["nums","float"]},{"message":"Int cannot represent non 32-bit signed integer value: 3000000000","locations":[{"line":1,"column":20}],"path":["nums","intList",1]},{"message":"Int cannot represent non-integer value: 2.5","locations":[{"line":1,"column":20}],"path":["nums","intList",2]}],"data":{"nums":{"int":null,"float":null,"intList":[1,null,null],"str":"1234567","id":"1e+21","bool":false}}}`,
		},
		{
			name:  "enum serialize refuses an unknown value",
			query: `{ enumValue }`,
			want:  `{"errors":[{"message":"Enum \"Color\" cannot represent value: \"BLUE\"","locations":[{"line":1,"column":3}],"path":["enumValue"]}],"data":{"enumValue":null}}`,
		},
		{
			name:  "abstract types resolve by __typename",
			query: `{ search { __typename ... on Item { id } ... on Other { code } } }`,
			want:  `{"errors":[{"message":"Abstract type \"SearchResult\" must resolve to an Object type at runtime for field \"Query.search\". Either the \"SearchResult\" type should provide a \"resolveType\" function or each possible type should provide an \"isTypeOf\" function.","locations":[{"line":1,"column":3}],"path":["search",2]},{"message":"Runtime Object type \"Nums\" is not a possible type for \"SearchResult\".","locations":[{"line":1,"column":3}],"path":["search",3]}],"data":{"search":[{"__typename":"Item","id":"1"},{"__typename":"Other","code":"x"},null,null]}}`,
		},
		{
			name:  "arguments: literals, defaults, list coercion, ID from int",
			query: `{ echo(i: 3, f: 2, s: "a\"bé\n", id: 12, b: true, c: GREEN, in: {a: 1, c: "one"}, list: 7) }`,
			want:  `{"data":{"echo":"{\"b\":true,\"c\":\"GREEN\",\"f\":2,\"i\":3,\"id\":\"12\",\"in\":{\"a\":1,\"b\":\"dflt\",\"c\":[\"one\"]},\"list\":[7],\"s\":\"a\\\"bé\\n\"}"}}`,
		},
		{
			name:  "variables are coerced as graphql-js coerces them",
			query: `query($i: Int, $id: ID, $in: EchoInput) { echo(i: $i, id: $id, in: $in) }`,
			vars:  map[string]interface{}{"i": 4.0, "id": 5.0, "in": map[string]interface{}{"a": nil}},
			want:  `{"data":{"echo":"{\"i\":4,\"id\":\"5\",\"in\":{\"a\":null,\"b\":\"dflt\"}}"}}`,
		},
		{
			name:  "invalid variables are request errors",
			query: `query($i: Int, $in: EchoInput!) { echo(i: $i, in: $in) }`,
			vars:  map[string]interface{}{"i": 1.5, "in": map[string]interface{}{"a": "x", "z": 1.0}},
			want:  `{"errors":[{"message":"Variable \"$i\" got invalid value 1.5; Int cannot represent non-integer value: 1.5"},{"message":"Variable \"$in\" got invalid value \"x\" at \"in.a\"; Int cannot represent non-integer value: \"x\""},{"message":"Variable \"$in\" got invalid value { a: \"x\", z: 1 }; Field \"z\" is not defined by type \"EchoInput\"."}]}`,
		},
		{
			name:  "validation errors",
			query: `{ nope }`,
			want:  `{"errors":[{"message":"Cannot query field \"nope\" on type \"Query\"."}]}`,
		},
		{
			name:  "_entities: reference resolvers, null, per-item errors, passthrough",
			query: `query($r: [_Any!]!) { _entities(representations: $r) { __typename ... on Item { id name } ... on Other { code label } } }`,
			vars: map[string]interface{}{"r": []interface{}{
				map[string]interface{}{"__typename": "Item", "id": "7"},
				map[string]interface{}{"__typename": "Item", "id": "gone"},
				map[string]interface{}{"__typename": "Item", "id": "bad"},
				map[string]interface{}{"__typename": "Other", "code": "c1"},
			}},
			want: `{"errors":[{"message":"cannot load item bad","locations":[{"line":1,"column":23}],"path":["_entities",2]}],"data":{"_entities":[{"__typename":"Item","id":"7","name":"resolved"},null,null,{"__typename":"Other","code":"c1","label":null}]}}`,
		},
		{
			name:  "_entities: an unknown __typename fails the field",
			query: `{ _entities(representations: [{__typename: "Nope"}]) { __typename } }`,
			want:  `{"errors":[{"message":"The _entities resolver tried to load an entity for type \"Nope\", but no object or interface type of that name was found in the schema","locations":[{"line":1,"column":3}],"path":["_entities"]}],"data":null}`,
		},
		{
			name:  "introspection through the executor",
			query: `{ __type(name: "Color") { kind name enumValues { name } } t: __type(name: "Nope") { name } }`,
			want:  `{"data":{"__type":{"kind":"ENUM","name":"Color","enumValues":[{"name":"RED"},{"name":"GREEN"}]},"t":null}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := s.ExecuteRequest(context.Background(), rocket.Request{Query: tc.query, OperationName: tc.op, Variables: tc.vars})
			if got := body(t, res); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

// Root mutation fields run one after another, in document order, and an
// error in one leaves the others' data (R5).
func TestMutationsRunSerially(t *testing.T) {
	s, order := newExecSchema(t, rocket.Config{})
	res := s.Execute(context.Background(), `mutation { a: first { id } f: fail { id } b: second { name } }`, nil, "")
	want := `{"errors":[{"message":"mutation failed","locations":[{"line":1,"column":28}],"path":["f"]}],"data":{"a":{"id":"m1"},"f":null,"b":{"name":"second"}}}`
	if got := body(t, res); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if strings.Join(*order, ",") != "first,fail,second" {
		t.Errorf("mutation order %v", *order)
	}
}

// `extend type Mutation` without a base type defines the mutation root
// (R4), and SDL comes from Config.SchemaSDL (R1).
func TestSchemaSDLAndRootExtensions(t *testing.T) {
	s, _ := newExecSchema(t, rocket.Config{})
	res := s.Execute(context.Background(), `{ _service { sdl } }`, nil, "")
	data := dataOf(t, res)
	sdl := data["_service"].(map[string]interface{})["sdl"].(string)
	if sdl != execSDL {
		t.Errorf("_service.sdl is not the SDL as given")
	}
}

// Every event runs the selection through the executor, with its own errors.
func TestSubscribe(t *testing.T) {
	s, _ := newExecSchema(t, rocket.Config{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, immediate := s.Subscribe(ctx, rocket.Request{Query: `subscription { t: ticks(n: 3) { label n } }`})
	if immediate != nil {
		t.Fatalf("immediate result: %s", body(t, immediate))
	}
	var got []string
	for r := range stream {
		got = append(got, body(t, r))
	}
	want := []string{
		`{"data":{"t":{"label":"t","n":1}}}`,
		`{"errors":[{"message":"Cannot return null for non-nullable field Tick.label.","locations":[{"line":1,"column":33}],"path":["t","label"]}],"data":null}`,
		`{"data":{"t":{"label":"t","n":3}}}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	_, immediate = s.Subscribe(ctx, rocket.Request{Query: `subscription { ticks(n: -1) { n } }`})
	if immediate == nil || body(t, immediate) != `{"errors":[{"message":"n must be positive","locations":[{"line":1,"column":16}],"path":["ticks"]}]}` {
		t.Errorf("subscribe error: %v", immediate)
	}
}

// Sibling resolvers run concurrently (dataloaders batch across them).
func TestSiblingFieldsRunConcurrently(t *testing.T) {
	var running, peak int32
	slow := func(p rocket.ResolveParams) (interface{}, error) {
		n := atomic.AddInt32(&running, 1)
		for {
			old := atomic.LoadInt32(&peak)
			if n <= old || atomic.CompareAndSwapInt32(&peak, old, n) {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
		atomic.AddInt32(&running, -1)
		return "x", nil
	}
	m := &execModule{query: map[string]rocket.FieldResolveFn{"a": slow, "b": slow, "c": slow}}
	s, err := rocket.BuildSchema(rocket.Config{SchemaSDL: `type Query { a: String b: String c: String }`}, m)
	if err != nil {
		t.Fatal(err)
	}
	res := s.Execute(context.Background(), `{ a b c }`, nil, "")
	if got := body(t, res); got != `{"data":{"a":"x","b":"x","c":"x"}}` {
		t.Fatalf("got %s", got)
	}
	if peak < 2 {
		t.Errorf("peak concurrency %d, want sibling resolvers to overlap", peak)
	}
}

// The writer prints like JSON.stringify (R13).
func TestMarshalJS(t *testing.T) {
	m := rocket.NewOrderedMap(3)
	m.Set("z", "</script> &  \b\f\x01")
	m.Set("a", []interface{}{1234567.0, 1e21, 1e-7, 0.000001, -0.0, int64(3)})
	m.Set("m", map[string]interface{}{"b": 1.5, "a": nil})
	b, err := rocket.MarshalJS(m)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"z":"</script> & ` + " " + `\b\f\u0001","a":[1234567,1e+21,1e-7,0.000001,0,3],"m":{"a":null,"b":1.5}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

// Config.Scalars overrides serialization; Config.IsNull adds null values.
func TestConfigHooks(t *testing.T) {
	type undefined struct{}
	m := &execModule{query: map[string]rocket.FieldResolveFn{
		"a": func(rocket.ResolveParams) (interface{}, error) { return undefined{}, nil },
		"b": func(rocket.ResolveParams) (interface{}, error) { return "x", nil },
	}}
	s, err := rocket.BuildSchema(rocket.Config{
		SchemaSDL: `type Query { a: String! b: String }`,
		IsNull:    func(v interface{}) bool { _, ok := v.(undefined); return ok },
		Scalars: map[string]rocket.ScalarSerializeFn{
			"String": func(v interface{}) (interface{}, error) {
				out, err := rocket.SerializeString(v)
				return strings.ToUpper(out.(string)), err
			},
		},
	}, m)
	if err != nil {
		t.Fatal(err)
	}
	res := s.Execute(context.Background(), `{ b a }`, nil, "")
	want := `{"errors":[{"message":"Cannot return null for non-nullable field Query.a.","locations":[{"line":1,"column":5}],"path":["a"]}],"data":null}`
	if got := body(t, res); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	res = s.Execute(context.Background(), `{ b }`, nil, "")
	if got := body(t, res); got != `{"data":{"b":"X"}}` {
		t.Errorf("got %s", got)
	}
}
