package types

import (
	"bytes"

	"github.com/jest-cloud/rocket/internal/jsjson"
)

// Result represents the result of a GraphQL operation.
//
// Data is the executed data, an ordered map (*rocket.OrderedMap) in selection
// order, or nil. Executed says whether execution started: an executed
// operation whose data is nil (a non-null root field failed) has
// `"data": null` in its response, while a request that failed before
// execution (parse, validation, variables) has no data key at all.
//
// Encode a Result with its MarshalJSON method: it writes `errors` before
// `data`, as graphql-js and Apollo do, with JSON.stringify's escaping and
// number text.
type Result struct {
	Data     interface{}
	Errors   []Error
	Executed bool
}

// MarshalJSON writes {"errors":[...],"data":...}, omitting errors when there
// are none and data when the operation never executed.
func (r *Result) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	if len(r.Errors) > 0 {
		b.WriteString(`"errors":[`)
		for i := range r.Errors {
			if i > 0 {
				b.WriteByte(',')
			}
			eb, err := r.Errors[i].MarshalJSON()
			if err != nil {
				return nil, err
			}
			b.Write(eb)
		}
		b.WriteByte(']')
	}
	if r.Executed || r.Data != nil {
		if len(r.Errors) > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"data":`)
		db, err := jsjson.MarshalJS(r.Data)
		if err != nil {
			return nil, err
		}
		b.Write(db)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// Error represents a GraphQL error in graphql-js's toJSON key order.
type Error struct {
	Message    string                 `json:"message"`
	Locations  []Location             `json:"locations,omitempty"`
	Path       []interface{}          `json:"path,omitempty"`
	Extensions map[string]interface{} `json:"extensions,omitempty"`
	// Err is the error a resolver returned (or the error the executor
	// raised), for hosts that format errors themselves. Not serialized.
	Err error `json:"-"`
}

// MarshalJSON writes message, locations, path, extensions (graphql-js's
// GraphQLError.toJSON order), omitting the empty ones.
func (e Error) MarshalJSON() ([]byte, error) {
	o := jsjson.NewOrderedMap(4)
	o.Set("message", e.Message)
	if len(e.Locations) > 0 {
		locs := make([]interface{}, len(e.Locations))
		for i, l := range e.Locations {
			lo := jsjson.NewOrderedMap(2)
			lo.Set("line", l.Line)
			lo.Set("column", l.Column)
			locs[i] = lo
		}
		o.Set("locations", locs)
	}
	if len(e.Path) > 0 {
		o.Set("path", e.Path)
	}
	if len(e.Extensions) > 0 {
		o.Set("extensions", e.Extensions)
	}
	return jsjson.MarshalJS(o)
}

// Location is a source location (1-based line and column) of a field node.
type Location struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}
