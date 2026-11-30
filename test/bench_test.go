package rocket_test

// Executor overhead on a list shaped like backend-fulfillment's FO list: rows
// of default-resolved scalars and objects, with a few resolver fields (entity
// references, a nested object) per row and per line.
//
//	go test ./test -run '^$' -bench Executor -benchmem

import (
	"context"
	"fmt"
	"testing"

	"github.com/jest-cloud/rocket"
)

const benchSDL = `
type Query { rows(n: Int!): [Row!]! }
type Row {
  id: ID! a: String b: String c: Int d: Float e: Boolean f: String g: String h: String i: String
  sub: Sub
  ref: Ref
  lines: [Line!]!
  rates: [Rate!]
}
type Sub { x: String y: Int z: [String] }
type Ref { id: ID! name: String }
type Line { id: ID! qty: Float item: Ref unit: Ref note: String }
type Rate { id: ID! rate: Float carrier: String service: String days: Int }
`

func benchSchema(b *testing.B) *rocket.Schema {
	b.Helper()
	ref := func(p rocket.ResolveParams) (interface{}, error) {
		src, _ := p.Source.(map[string]interface{})
		return map[string]interface{}{"id": src["id"], "name": "r"}, nil
	}
	m := &execModule{
		query: map[string]rocket.FieldResolveFn{
			"rows": func(p rocket.ResolveParams) (interface{}, error) {
				n, _ := p.Args["n"].(int64)
				out := make([]interface{}, n)
				for i := range out {
					lines := make([]interface{}, 3)
					for j := range lines {
						lines[j] = map[string]interface{}{"id": fmt.Sprintf("l%d-%d", i, j), "qty": 2.0, "note": "n"}
					}
					rates := make([]interface{}, 3)
					for j := range rates {
						rates[j] = map[string]interface{}{"id": fmt.Sprintf("r%d", j), "rate": 9.5, "carrier": "ups", "service": "ground", "days": 3.0}
					}
					out[i] = map[string]interface{}{
						"id": fmt.Sprintf("row%d", i), "a": "a", "b": "b", "c": 1.0, "d": 2.5, "e": true, "f": "f", "g": "g", "h": "h", "i": "i",
						"sub":   map[string]interface{}{"x": "x", "y": 2.0, "z": []interface{}{"p", "q"}},
						"lines": lines, "rates": rates,
					}
				}
				return out, nil
			},
		},
		types: map[string]map[string]rocket.FieldResolveFn{
			"Row":  {"ref": ref},
			"Line": {"item": ref, "unit": ref},
		},
	}
	s, err := rocket.BuildSchema(rocket.Config{SchemaSDL: benchSDL}, m)
	if err != nil {
		b.Fatal(err)
	}
	return s
}

const benchQuery = `query($n: Int!) { rows(n: $n) {
  id a b c d e f g h i
  sub { x y z }
  ref { id name }
  lines { id qty note item { id } unit { id name } }
  rates { id rate carrier service days }
} }`

// A batch-detail shape: one object whose list items each have a single
// synchronous resolver (an entity reference), so every item but the last
// gets a goroutine and they all start together.
const benchItemsQuery = `query($n: Int!) { rows(n: 1) { id lines { id qty note item { id } } } }`

func BenchmarkExecutorItems(b *testing.B) {
	for _, n := range []int{3, 60} {
		b.Run(fmt.Sprintf("lines=%d", n), func(b *testing.B) {
			s := benchItemsSchema(b, n)
			vars := map[string]interface{}{"n": int64(n)}
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				res := s.ExecuteRequest(context.Background(), rocket.Request{Query: benchItemsQuery, Variables: vars, Prevalidated: true})
				if len(res.Errors) > 0 {
					b.Fatal(res.Errors)
				}
			}
		})
	}
}

func benchItemsSchema(b *testing.B, lines int) *rocket.Schema {
	b.Helper()
	ref := func(p rocket.ResolveParams) (interface{}, error) {
		src, _ := p.Source.(map[string]interface{})
		return map[string]interface{}{"id": src["id"]}, nil
	}
	m := &execModule{
		query: map[string]rocket.FieldResolveFn{
			"rows": func(p rocket.ResolveParams) (interface{}, error) {
				ls := make([]interface{}, lines)
				for j := range ls {
					ls[j] = map[string]interface{}{"id": fmt.Sprintf("l%d", j), "qty": 2.0, "note": "n"}
				}
				return []interface{}{map[string]interface{}{"id": "row0", "lines": ls}}, nil
			},
		},
		types: map[string]map[string]rocket.FieldResolveFn{"Line": {"item": ref}},
	}
	s, err := rocket.BuildSchema(rocket.Config{SchemaSDL: benchSDL}, m)
	if err != nil {
		b.Fatal(err)
	}
	return s
}

func BenchmarkExecutorList(b *testing.B) {
	for _, n := range []int{1, 25, 500} {
		b.Run(fmt.Sprintf("rows=%d", n), func(b *testing.B) {
			s := benchSchema(b)
			vars := map[string]interface{}{"n": int64(n)}
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				res := s.ExecuteRequest(context.Background(), rocket.Request{Query: benchQuery, Variables: vars, Prevalidated: true})
				if len(res.Errors) > 0 {
					b.Fatal(res.Errors)
				}
			}
		})
	}
}
