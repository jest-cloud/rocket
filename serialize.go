package rocket

// Leaf output: graphql-js 16's GraphQLInt/Float/String/Boolean/ID.serialize,
// enum serialize, and the identity serialize of a custom scalar. A refused
// value is a field error (a *GraphQLError, as graphql-js throws one), and
// the field becomes null, bubbling from a non-null position.
//
// Go values read as JS values: Go integers and floats are numbers, string
// kinds strings, bool booleans. A host whose values model JS objects (Dates,
// ObjectIds) wraps these with Config.Scalars to apply valueOf/toJSON first.

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jest-cloud/rocket/internal/jsjson"
)

// ScalarSerializeFn serializes one output value of a scalar. The result is
// written with JSON.stringify's rules (strings, numbers, booleans, nil,
// json.RawMessage written as is, maps, slices, OrderedMaps). An error fails
// the field; return a *GraphQLError for graphql-js's own wording.
type ScalarSerializeFn func(value interface{}) (interface{}, error)

// GraphQLError is an error graphql-js raises itself during execution: a leaf
// type refusing a value, an abstract type that cannot be resolved. It has no
// extensions; Apollo-style hosts render it with `exception: {message}`.
type GraphQLError struct {
	Message string
}

func (e *GraphQLError) Error() string { return e.Message }

func gqlErrorf(format string, args ...interface{}) error {
	return &GraphQLError{Message: fmt.Sprintf(format, args...)}
}

// jsKind classifies a Go value as the JS primitive it stands for.
type jsKind int

const (
	jsOther jsKind = iota
	jsNumber
	jsString
	jsBoolean
)

func jsPrimitive(v interface{}) (jsKind, float64, string, bool) {
	switch x := v.(type) {
	case string:
		return jsString, 0, x, false
	case bool:
		return jsBoolean, 0, "", x
	case json.Number:
		f, err := x.Float64()
		if err == nil {
			return jsNumber, f, "", false
		}
		return jsString, 0, x.String(), false
	}
	if f, ok := toFloat(v); ok {
		return jsNumber, f, "", false
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.String:
		return jsString, 0, rv.String(), false
	case reflect.Bool:
		return jsBoolean, 0, "", rv.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return jsNumber, float64(rv.Int()), "", false
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return jsNumber, float64(rv.Uint()), "", false
	case reflect.Float32, reflect.Float64:
		return jsNumber, rv.Float(), "", false
	}
	return jsOther, 0, "", false
}

// SerializeInt is GraphQLInt.serialize.
func SerializeInt(v interface{}) (interface{}, error) {
	kind, num, str, b := jsPrimitive(v)
	switch kind {
	case jsBoolean:
		if b {
			return int64(1), nil
		}
		return int64(0), nil
	case jsString:
		if str == "" {
			return nil, gqlErrorf("Int cannot represent non-integer value: %s", inspect(v))
		}
		num = jsNumberFromString(str)
	case jsOther:
		return nil, gqlErrorf("Int cannot represent non-integer value: %s", inspect(v))
	}
	if num != math.Trunc(num) || math.IsInf(num, 0) {
		return nil, gqlErrorf("Int cannot represent non-integer value: %s", inspect(v))
	}
	if num > math.MaxInt32 || num < math.MinInt32 {
		return nil, gqlErrorf("Int cannot represent non 32-bit signed integer value: %s", inspect(v))
	}
	return int64(num), nil
}

// SerializeFloat is GraphQLFloat.serialize.
func SerializeFloat(v interface{}) (interface{}, error) {
	kind, num, str, b := jsPrimitive(v)
	switch kind {
	case jsBoolean:
		if b {
			return float64(1), nil
		}
		return float64(0), nil
	case jsString:
		if str == "" {
			return nil, gqlErrorf("Float cannot represent non numeric value: %s", inspect(v))
		}
		num = jsNumberFromString(str)
	case jsOther:
		return nil, gqlErrorf("Float cannot represent non numeric value: %s", inspect(v))
	}
	if math.IsNaN(num) || math.IsInf(num, 0) {
		return nil, gqlErrorf("Float cannot represent non numeric value: %s", inspect(v))
	}
	return num, nil
}

// SerializeString is GraphQLString.serialize. A time.Time prints as RFC 3339
// (what encoding/json gave Rocket's callers), and a fmt.Stringer through
// String().
func SerializeString(v interface{}) (interface{}, error) {
	kind, num, str, b := jsPrimitive(v)
	switch kind {
	case jsString:
		return str, nil
	case jsBoolean:
		if b {
			return "true", nil
		}
		return "false", nil
	case jsNumber:
		if math.IsNaN(num) || math.IsInf(num, 0) {
			return nil, gqlErrorf("String cannot represent value: %s", inspect(v))
		}
		return FormatJSNumber(num), nil
	}
	switch x := v.(type) {
	case time.Time:
		return x.Format(time.RFC3339Nano), nil
	case fmt.Stringer:
		return x.String(), nil
	}
	return nil, gqlErrorf("String cannot represent value: %s", inspect(v))
}

// SerializeBoolean is GraphQLBoolean.serialize.
func SerializeBoolean(v interface{}) (interface{}, error) {
	kind, num, _, b := jsPrimitive(v)
	switch kind {
	case jsBoolean:
		return b, nil
	case jsNumber:
		if !math.IsNaN(num) && !math.IsInf(num, 0) {
			return num != 0, nil
		}
	}
	return nil, gqlErrorf("Boolean cannot represent a non boolean value: %s", inspect(v))
}

// SerializeID is GraphQLID.serialize.
func SerializeID(v interface{}) (interface{}, error) {
	kind, num, str, _ := jsPrimitive(v)
	switch kind {
	case jsString:
		return str, nil
	case jsNumber:
		if num == math.Trunc(num) && !math.IsInf(num, 0) {
			return FormatJSNumber(num), nil
		}
	}
	if s, ok := v.(fmt.Stringer); ok && kind == jsOther {
		return s.String(), nil
	}
	return nil, gqlErrorf("ID cannot represent value: %s", inspect(v))
}

// builtinScalars are graphql-js's specified scalars.
var builtinScalars = map[string]ScalarSerializeFn{
	"Int":     SerializeInt,
	"Float":   SerializeFloat,
	"String":  SerializeString,
	"Boolean": SerializeBoolean,
	"ID":      SerializeID,
}

func identity(v interface{}) (interface{}, error) { return v, nil }

// serializeEnum is GraphQLEnumType.serialize for an SDL enum (internal
// values are the names).
func serializeEnum(t *typeDef, v interface{}) (interface{}, error) {
	kind, _, str, _ := jsPrimitive(v)
	if kind == jsString && t.enumSet[str] {
		return str, nil
	}
	return nil, gqlErrorf("Enum \"%s\" cannot represent value: %s", t.name, inspect(v))
}

var jsDecimal = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$`)

// jsNumberFromString is Number(string) for a non-empty string.
func jsNumberFromString(s string) float64 {
	t := strings.TrimFunc(s, isJSWhitespace)
	if t == "" {
		return 0
	}
	switch t {
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	if len(t) > 2 && t[0] == '0' {
		base := 0
		switch t[1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 0 {
			n, err := strconv.ParseUint(t[2:], base, 64)
			if err != nil || strings.Contains(t[2:], "_") {
				return math.NaN()
			}
			return float64(n)
		}
	}
	if !jsDecimal.MatchString(t) {
		return math.NaN()
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil {
		if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
			return f
		}
		return math.NaN()
	}
	return f
}

func isJSWhitespace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// inspect is graphql-js's inspect() for the values Go code passes.
func inspect(v interface{}) string { return inspectDepth(v, 0) }

func inspectDepth(v interface{}, depth int) string {
	if v == nil {
		return "null"
	}
	kind, num, str, b := jsPrimitive(v)
	switch kind {
	case jsString:
		return jsjson.QuoteJS(str)
	case jsNumber:
		return FormatJSNumber(num)
	case jsBoolean:
		return strconv.FormatBool(b)
	}
	if ko, ok := v.(KeyedObject); ok {
		keys := ko.Keys()
		if len(keys) == 0 {
			return "{}"
		}
		if depth >= 2 {
			return "[Object]"
		}
		parts := make([]string, len(keys))
		for i, k := range keys {
			val, _ := ko.Get(k)
			parts[i] = k + ": " + inspectDepth(val, depth+1)
		}
		return "{ " + strings.Join(parts, ", ") + " }"
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface:
		if rv.IsNil() {
			return "null"
		}
		return inspectDepth(rv.Elem().Interface(), depth)
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return "null"
		}
		if rv.Len() == 0 {
			return "[]"
		}
		if depth >= 2 {
			return "[Array]"
		}
		n := rv.Len()
		parts := []string{}
		for i := 0; i < n && i < 10; i++ {
			parts = append(parts, inspectDepth(rv.Index(i).Interface(), depth+1))
		}
		if n > 10 {
			if n-10 == 1 {
				parts = append(parts, "... 1 more item")
			} else {
				parts = append(parts, fmt.Sprintf("... %d more items", n-10))
			}
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case reflect.Map:
		if rv.IsNil() {
			return "null"
		}
		if rv.Len() == 0 {
			return "{}"
		}
		if depth >= 2 {
			return "[Object]"
		}
		keys := rv.MapKeys()
		sort.Slice(keys, func(i, j int) bool { return fmt.Sprint(keys[i].Interface()) < fmt.Sprint(keys[j].Interface()) })
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = fmt.Sprint(k.Interface()) + ": " + inspectDepth(rv.MapIndex(k).Interface(), depth+1)
		}
		return "{ " + strings.Join(parts, ", ") + " }"
	}
	if s, ok := v.(fmt.Stringer); ok {
		return s.String()
	}
	return fmt.Sprintf("%v", v)
}
