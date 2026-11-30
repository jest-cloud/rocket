package rocket_test

// Inline execution (executor.go, objectPlan): a selection that reaches no
// resolver runs in its parent's goroutine, and the last of a set of
// concurrent fields or list items runs inline. These check that the result,
// error order and paths, null propagation and panic recovery are what they
// were when every resolver field, object value and list item had its own
// goroutine, and that work that may block still overlaps.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jest-cloud/rocket"
)

const inlineSDL = `
type Query {
  rows: [Row!]!
  maybeRows: [Row]
  wraps: [Wrap!]!
  things: [Thing!]!
  plain: [Plain]
}

type Row {
  id: ID!
  name: String!
  sub: Sub
  subs: [Sub!]
  slow: String
  fail: String
  ref: Ref
}

type Sub { x: String y: Int! }
type Ref { id: ID! label: String }

type Wrap { id: ID! inner: Inner }
type Inner { slow: String }

union Thing = Plain | Slowish
type Plain { id: ID! v: String }
type Slowish { id: ID! slow: String }
`

// gauge records how many resolvers overlap.
type gauge struct{ running, peak int32 }

func (g *gauge) enter() {
	n := atomic.AddInt32(&g.running, 1)
	for {
		old := atomic.LoadInt32(&g.peak)
		if n <= old || atomic.CompareAndSwapInt32(&g.peak, old, n) {
			return
		}
	}
}

func (g *gauge) leave() { atomic.AddInt32(&g.running, -1) }

func newInlineSchema(t *testing.T, cfg rocket.Config, g *gauge) *rocket.Schema {
	t.Helper()
	slow := func(p rocket.ResolveParams) (interface{}, error) {
		g.enter()
		time.Sleep(25 * time.Millisecond)
		g.leave()
		return "s", nil
	}
	m := &execModule{
		query: map[string]rocket.FieldResolveFn{
			"rows": func(p rocket.ResolveParams) (interface{}, error) {
				return []interface{}{
					map[string]interface{}{"id": "1", "name": "a", "sub": map[string]interface{}{"x": "x1", "y": 1.0},
						"subs": []interface{}{map[string]interface{}{"x": "p", "y": 1.0}, map[string]interface{}{"x": "q", "y": 2.0}}},
					map[string]interface{}{"id": "2", "name": "b", "sub": map[string]interface{}{"x": "PANIC", "y": 2.0},
						"subs": []interface{}{map[string]interface{}{"x": "r", "y": 3.0}, map[string]interface{}{"x": "PANIC", "y": 4.0}}},
					map[string]interface{}{"id": "3", "name": "c", "sub": map[string]interface{}{"x": "x3"},
						"subs": []interface{}{map[string]interface{}{"x": "s", "y": 5.0}, map[string]interface{}{"x": "t"}}},
				}, nil
			},
			"maybeRows": func(p rocket.ResolveParams) (interface{}, error) {
				return []interface{}{
					map[string]interface{}{"id": "1", "name": "a"},
					map[string]interface{}{"id": "2"},
					map[string]interface{}{"id": "3", "name": "c"},
				}, nil
			},
			"wraps": func(p rocket.ResolveParams) (interface{}, error) {
				out := make([]interface{}, 4)
				for i := range out {
					out[i] = map[string]interface{}{"id": fmt.Sprint(i), "inner": map[string]interface{}{}}
				}
				return out, nil
			},
			"things": func(p rocket.ResolveParams) (interface{}, error) {
				return []interface{}{
					map[string]interface{}{"__typename": "Slowish", "id": "a"},
					map[string]interface{}{"__typename": "Plain", "id": "b", "v": "v"},
					map[string]interface{}{"__typename": "Slowish", "id": "c"},
					map[string]interface{}{"__typename": "Slowish", "id": "d"},
				}, nil
			},
			"plain": func(p rocket.ResolveParams) (interface{}, error) {
				return []interface{}{
					map[string]interface{}{"id": "1", "v": "one"},
					map[string]interface{}{"id": "2", "v": "PANIC"},
					map[string]interface{}{"id": "3", "v": "three"},
				}, nil
			},
		},
		types: map[string]map[string]rocket.FieldResolveFn{
			"Row": {
				"slow": slow,
				"fail": func(p rocket.ResolveParams) (interface{}, error) {
					src, _ := p.Source.(map[string]interface{})
					time.Sleep(5 * time.Millisecond)
					if src["id"] != "1" {
						return nil, fmt.Errorf("fail %v", src["id"])
					}
					return "ok", nil
				},
				"ref": func(p rocket.ResolveParams) (interface{}, error) {
					src, _ := p.Source.(map[string]interface{})
					return map[string]interface{}{"id": src["id"]}, nil
				},
			},
			"Inner":   {"slow": slow},
			"Slowish": {"slow": slow},
		},
	}
	cfg.SchemaSDL = inlineSDL
	if cfg.Scalars == nil {
		cfg.Scalars = map[string]rocket.ScalarSerializeFn{
			"String": func(v interface{}) (interface{}, error) {
				if v == "PANIC" {
					panic(errors.New("serializer exploded"))
				}
				return rocket.SerializeString(v)
			},
		}
	}
	s, err := rocket.BuildSchema(cfg, m)
	if err != nil {
		t.Fatalf("BuildSchema: %v", err)
	}
	return s
}

func TestInlineExecution(t *testing.T) {
	cases := []struct {
		name, query, want string
	}{
		{
			// sub and subs reach no resolver (inline); slow, fail and ref do.
			// Errors come in response order whatever finished first; a panic
			// in an inline object is recovered at that object's field, as its
			// goroutine recovered it; a non-null violation in an inline list
			// item nulls the list, one in an inline object nulls the object.
			name:  "mixed rows: errors, panics and nulls keep their paths",
			query: `{ rows { id fail sub { x y } subs { x y } slow ref { id } } }`,
			want: `{"errors":[` +
				`{"message":"fail 2","locations":[{"line":1,"column":13}],"path":["rows",1,"fail"]},` +
				`{"message":"serializer exploded","locations":[{"line":1,"column":18}],"path":["rows",1,"sub"]},` +
				`{"message":"serializer exploded","locations":[{"line":1,"column":30}],"path":["rows",1,"subs",1]},` +
				`{"message":"fail 3","locations":[{"line":1,"column":13}],"path":["rows",2,"fail"]},` +
				`{"message":"Cannot return null for non-nullable field Sub.y.","locations":[{"line":1,"column":26}],"path":["rows",2,"sub","y"]},` +
				`{"message":"Cannot return null for non-nullable field Sub.y.","locations":[{"line":1,"column":39}],"path":["rows",2,"subs",1,"y"]}],` +
				`"data":{"rows":[` +
				`{"id":"1","fail":"ok","sub":{"x":"x1","y":1},"subs":[{"x":"p","y":1},{"x":"q","y":2}],"slow":"s","ref":{"id":"1"}},` +
				`{"id":"2","fail":null,"sub":null,"subs":null,"slow":"s","ref":{"id":"2"}},` +
				`{"id":"3","fail":null,"sub":null,"subs":null,"slow":"s","ref":{"id":"3"}}]}}`,
		},
		{
			name:  "a non-null violation in an inline list item bubbles through the list",
			query: `{ maybeRows { id name } }`,
			want:  `{"errors":[{"message":"Cannot return null for non-nullable field Row.name.","locations":[{"line":1,"column":18}],"path":["maybeRows",1,"name"]}],"data":{"maybeRows":[{"id":"1","name":"a"},null,{"id":"3","name":"c"}]}}`,
		},
		{
			name:  "a panic in an inline list item nulls that item",
			query: `{ plain { id v } }`,
			want:  `{"errors":[{"message":"serializer exploded","locations":[{"line":1,"column":3}],"path":["plain",1]}],"data":{"plain":[{"id":"1","v":"one"},null,{"id":"3","v":"three"}]}}`,
		},
		{
			name:  "a non-null violation in an inline object nulls the object",
			query: `{ rows { id sub { y } } plain { id } }`,
			want:  `{"errors":[{"message":"Cannot return null for non-nullable field Sub.y.","locations":[{"line":1,"column":19}],"path":["rows",2,"sub","y"]}],"data":{"rows":[{"id":"1","sub":{"y":1}},{"id":"2","sub":{"y":2}},{"id":"3","sub":null}],"plain":[{"id":"1"},{"id":"2"},{"id":"3"}]}}`,
		},
		{
			name:  "abstract items, some with a resolver",
			query: `{ things { __typename ... on Plain { id v } ... on Slowish { id slow } } }`,
			want:  `{"data":{"things":[{"__typename":"Slowish","id":"a","slow":"s"},{"__typename":"Plain","id":"b","v":"v"},{"__typename":"Slowish","id":"c","slow":"s"},{"__typename":"Slowish","id":"d","slow":"s"}]}}`,
		},
	}
	s := newInlineSchema(t, rocket.Config{}, &gauge{})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Repeated: concurrent work finishes in a different order each time.
			for i := 0; i < 20; i++ {
				res := s.ExecuteRequest(context.Background(), rocket.Request{Query: tc.query})
				if got := body(t, res); got != tc.want {
					t.Fatalf("run %d:\ngot  %s\nwant %s", i, got, tc.want)
				}
			}
		})
	}
}

// Work that may block still overlaps: list items whose resolver is reached
// through default-resolved objects, items of a union, sibling resolvers.
func TestInlineExecutionKeepsBlockingWorkConcurrent(t *testing.T) {
	cases := []struct {
		name, query string
		n           int32
	}{
		{"resolver behind default-resolved objects", `{ wraps { id inner { slow } } }`, 4},
		{"union items with a resolver on one member", `{ things { ... on Slowish { slow } ... on Plain { v } } }`, 3},
		{"resolver fields of list items", `{ rows { slow sub { x } } }`, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := &gauge{}
			s := newInlineSchema(t, rocket.Config{Scalars: map[string]rocket.ScalarSerializeFn{}}, g)
			res := s.ExecuteRequest(context.Background(), rocket.Request{Query: tc.query})
			if len(res.Errors) > 0 {
				t.Fatalf("errors: %s", body(t, res))
			}
			if g.peak != tc.n {
				t.Errorf("peak concurrency %d, want %d (all at once)", g.peak, tc.n)
			}
		})
	}
}

// Config.DefaultResolverSourceOnly: the default resolver gets no path or
// return type; registered resolvers still get them; Args are still coerced
// for fields that define arguments.
func TestDefaultResolverSourceOnly(t *testing.T) {
	sdl := `type Query { obj: Obj }
type Obj { a: String b(n: Int = 3): String c: String }`
	for _, sourceOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("sourceOnly=%v", sourceOnly), func(t *testing.T) {
			var seen []string
			record := make(chan string, 16)
			m := &execModule{
				query: map[string]rocket.FieldResolveFn{
					"obj": func(p rocket.ResolveParams) (interface{}, error) {
						return map[string]interface{}{"a": "A", "b": "B"}, nil
					},
				},
				types: map[string]map[string]rocket.FieldResolveFn{
					"Obj": {"c": func(p rocket.ResolveParams) (interface{}, error) {
						record <- fmt.Sprintf("c path=%v type=%s", p.Info.Path, p.Info.ReturnType)
						return "C", nil
					}},
				},
			}
			s, err := rocket.BuildSchema(rocket.Config{
				SchemaSDL:                 sdl,
				DefaultResolverSourceOnly: sourceOnly,
				DefaultFieldResolver: func(p rocket.ResolveParams) (interface{}, error) {
					record <- fmt.Sprintf("%s path=%v type=%s args=%v", p.Info.FieldName, p.Info.Path, p.Info.ReturnType, p.Args)
					src, _ := p.Source.(map[string]interface{})
					return src[p.Info.FieldName], nil
				},
			}, m)
			if err != nil {
				t.Fatal(err)
			}
			res := s.Execute(context.Background(), `{ obj { a b c } }`, nil, "")
			if got := body(t, res); got != `{"data":{"obj":{"a":"A","b":"B","c":"C"}}}` {
				t.Fatalf("got %s", got)
			}
			close(record)
			for r := range record {
				seen = append(seen, r)
			}
			got := strings.Join(sortedStrings(seen), "\n")
			want := "a path=[obj a] type=String args=map[]\nb path=[obj b] type=String args=map[n:3]\nc path=[obj c] type=String"
			if sourceOnly {
				want = "a path=[] type= args=map[]\nb path=[] type= args=map[n:3]\nc path=[obj c] type=String"
			}
			if got != want {
				t.Errorf("resolver params:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func sortedStrings(in []string) []string {
	out := append([]string(nil), in...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
