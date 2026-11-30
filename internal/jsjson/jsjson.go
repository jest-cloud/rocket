// Package jsjson is Rocket's response writer (gap R13).
package jsjson

// The response writer. A GraphQL server in Node writes its response
// with JSON.stringify, and clients that compare bytes (caches, signatures,
// the federation router's goldens) see the difference from encoding/json:
//
//   - no HTML escaping (<, >, & stay raw) and U+2028/U+2029 stay raw;
//   - \b and \f use their short escapes, other control characters \u00xx;
//   - numbers print as Number.prototype.toString prints them (1234567, not
//     1.234567e+06; 1e+21, not 1e21);
//   - object keys keep insertion order. Executed results are *OrderedMap in
//     selection order; a plain Go map has no order, so its keys are sorted
//     (what encoding/json did before).

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// OrderedMap is a JSON object that keeps insertion order. Executed results
// (Result.Data and every object in it) are OrderedMaps in selection order.
type OrderedMap struct {
	keys []string
	vals []interface{}
}

// NewOrderedMap returns an empty map with room for n keys.
func NewOrderedMap(n int) *OrderedMap {
	return &OrderedMap{keys: make([]string, 0, n), vals: make([]interface{}, 0, n)}
}

// Set adds a key, or replaces its value in place.
func (m *OrderedMap) Set(k string, v interface{}) {
	for i, x := range m.keys {
		if x == k {
			m.vals[i] = v
			return
		}
	}
	m.keys = append(m.keys, k)
	m.vals = append(m.vals, v)
}

// Append adds a key the map does not have yet (no duplicate check).
func (m *OrderedMap) Append(k string, v interface{}) {
	m.keys = append(m.keys, k)
	m.vals = append(m.vals, v)
}

// Get returns a value and whether the key exists.
func (m *OrderedMap) Get(k string) (interface{}, bool) {
	if m == nil {
		return nil, false
	}
	for i, x := range m.keys {
		if x == k {
			return m.vals[i], true
		}
	}
	return nil, false
}

// Keys returns the keys in order.
func (m *OrderedMap) Keys() []string {
	if m == nil {
		return nil
	}
	return append([]string(nil), m.keys...)
}

// Len is the number of keys.
func (m *OrderedMap) Len() int {
	if m == nil {
		return 0
	}
	return len(m.keys)
}

// MarshalJSON writes the map as JSON.stringify would.
func (m *OrderedMap) MarshalJSON() ([]byte, error) { return MarshalJS(m) }

// ToMap converts the map (and nested OrderedMaps) to plain Go maps, for
// callers that want map[string]interface{} and don't care about order.
func (m *OrderedMap) ToMap() map[string]interface{} {
	if m == nil {
		return nil
	}
	out := make(map[string]interface{}, len(m.keys))
	for i, k := range m.keys {
		out[k] = plainValue(m.vals[i])
	}
	return out
}

func plainValue(v interface{}) interface{} {
	switch x := v.(type) {
	case *OrderedMap:
		return x.ToMap()
	case []interface{}:
		out := make([]interface{}, len(x))
		for i, item := range x {
			out[i] = plainValue(item)
		}
		return out
	}
	return v
}

// KeyedObject is an ordered object from the host's value model (for example
// a JS-object port). The default resolver reads fields with Get, and the
// writer prints its keys in Keys order.
type KeyedObject interface {
	Get(key string) (interface{}, bool)
	Keys() []string
}

// MarshalJS encodes v as JSON.stringify would (see the file comment).
func MarshalJS(v interface{}) ([]byte, error) {
	var b bytes.Buffer
	if err := appendJS(&b, v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func appendJS(b *bytes.Buffer, v interface{}) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
		return nil
	case string:
		b.WriteString(QuoteJS(x))
		return nil
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
		return nil
	case int:
		b.WriteString(strconv.FormatInt(int64(x), 10))
		return nil
	case int32:
		b.WriteString(strconv.FormatInt(int64(x), 10))
		return nil
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
		return nil
	case float64:
		b.WriteString(jsonNumber(x))
		return nil
	case float32:
		b.WriteString(jsonNumber(float64(x)))
		return nil
	case json.RawMessage:
		if x == nil {
			b.WriteString("null")
			return nil
		}
		b.Write(x)
		return nil
	case json.Number:
		b.WriteString(x.String())
		return nil
	case *OrderedMap:
		if x == nil {
			b.WriteString("null")
			return nil
		}
		b.WriteByte('{')
		for i, k := range x.keys {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(QuoteJS(k))
			b.WriteByte(':')
			if err := appendJS(b, x.vals[i]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
		return nil
	case []interface{}:
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := appendJS(b, item); err != nil {
				return err
			}
		}
		b.WriteByte(']')
		return nil
	case map[string]interface{}:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(QuoteJS(k))
			b.WriteByte(':')
			if err := appendJS(b, x[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
		return nil
	case time.Time:
		// JSON.stringify(date) is date.toISOString().
		b.WriteString(QuoteJS(x.UTC().Format("2006-01-02T15:04:05.000Z")))
		return nil
	case json.Marshaler:
		rv := reflect.ValueOf(x)
		if (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Map || rv.Kind() == reflect.Slice) && rv.IsNil() {
			b.WriteString("null")
			return nil
		}
		out, err := x.MarshalJSON()
		if err != nil {
			return err
		}
		b.Write(out)
		return nil
	case KeyedObject:
		rv := reflect.ValueOf(x)
		if rv.Kind() == reflect.Pointer && rv.IsNil() {
			b.WriteString("null")
			return nil
		}
		b.WriteByte('{')
		for i, k := range x.Keys() {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(QuoteJS(k))
			b.WriteByte(':')
			val, _ := x.Get(k)
			if err := appendJS(b, val); err != nil {
				return err
			}
		}
		b.WriteByte('}')
		return nil
	}
	return appendReflect(b, reflect.ValueOf(v))
}

func appendReflect(b *bytes.Buffer, rv reflect.Value) error {
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface:
		if rv.IsNil() {
			b.WriteString("null")
			return nil
		}
		return appendJS(b, rv.Elem().Interface())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		b.WriteString(strconv.FormatInt(rv.Int(), 10))
		return nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		b.WriteString(strconv.FormatUint(rv.Uint(), 10))
		return nil
	case reflect.Float32, reflect.Float64:
		b.WriteString(jsonNumber(rv.Float()))
		return nil
	case reflect.String:
		b.WriteString(QuoteJS(rv.String()))
		return nil
	case reflect.Bool:
		return appendJS(b, rv.Bool())
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			b.WriteString("null")
			return nil
		}
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			break // []byte: base64, as encoding/json writes it
		}
		b.WriteByte('[')
		for i := 0; i < rv.Len(); i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := appendJS(b, rv.Index(i).Interface()); err != nil {
				return err
			}
		}
		b.WriteByte(']')
		return nil
	case reflect.Map:
		if rv.IsNil() {
			b.WriteString("null")
			return nil
		}
		if rv.Type().Key().Kind() != reflect.String {
			break
		}
		keys := rv.MapKeys()
		sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(QuoteJS(k.String()))
			b.WriteByte(':')
			if err := appendJS(b, rv.MapIndex(k).Interface()); err != nil {
				return err
			}
		}
		b.WriteByte('}')
		return nil
	case reflect.Invalid:
		b.WriteString("null")
		return nil
	}
	// Structs and anything else: encoding/json's rules for the shape, with
	// JSON.stringify's escaping.
	var enc bytes.Buffer
	e := json.NewEncoder(&enc)
	e.SetEscapeHTML(false)
	if err := e.Encode(rv.Interface()); err != nil {
		return err
	}
	b.Write(rawLineSeparators(bytes.TrimSuffix(enc.Bytes(), []byte("\n"))))
	return nil
}

// rawLineSeparators rewrites encoding/json's   and   escapes to
// the raw characters, walking escapes left to right so an escaped backslash
// followed by "u2028" is left alone.
func rawLineSeparators(b []byte) []byte {
	if !bytes.Contains(b, []byte(`\u202`)) {
		return b
	}
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		if b[i] != '\\' || i+1 >= len(b) {
			out = append(out, b[i])
			continue
		}
		if b[i+1] == 'u' && i+5 < len(b) && string(b[i+2:i+5]) == "202" && (b[i+5] == '8' || b[i+5] == '9') {
			if b[i+5] == '8' {
				out = append(out, " "...)
			} else {
				out = append(out, " "...)
			}
			i += 5
			continue
		}
		out = append(out, b[i], b[i+1])
		i++
	}
	return out
}

// jsonNumber is JSON.stringify(number): null for NaN and ±Infinity.
func jsonNumber(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "null"
	}
	return FormatJSNumber(f)
}

// FormatJSNumber is Number.prototype.toString for a float64: fixed notation
// for 1e-6 <= |f| < 1e21, otherwise exponent notation without a leading
// zero in the exponent ("1e+21", "1.5e-7"); "NaN", "Infinity", "-Infinity".
func FormatJSNumber(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		return "0" // also -0
	}
	if a := math.Abs(f); a >= 1e-6 && a < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	s := strconv.FormatFloat(f, 'e', -1, 64)
	mant, exp, _ := strings.Cut(s, "e")
	return mant + "e" + exp[:1] + strings.TrimLeft(exp[1:], "0")
}

// QuoteJS is JSON.stringify for a string: \" \\ \b \f \n \r \t, other control
// characters as lowercase \u00xx, everything else raw (U+2028 and U+2029
// included). Invalid UTF-8, which a JS string cannot hold, becomes U+FFFD.
func QuoteJS(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' && c < utf8.RuneSelf {
			b.WriteByte(c)
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20:
			const hex = "0123456789abcdef"
			b.WriteString(`\u00`)
			b.WriteByte(hex[r>>4])
			b.WriteByte(hex[r&0xf])
		default:
			b.WriteRune(r) // utf8.RuneError for invalid bytes
		}
	}
	b.WriteByte('"')
	return b.String()
}
