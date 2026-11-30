package rocket

// Input values: graphql-js 16's getVariableValues/coerceInputValue (request
// variables), getArgumentValues/valueFromAST (field arguments) and
// valueFromASTUntyped (custom scalar literals).
//
// Go representation of input values: Int is int64, Float float64, String,
// ID and enum values string, Boolean bool, input objects map[string]interface{}
// (a field the client left out is absent; an explicit null is a nil value),
// lists []interface{}. Custom scalars keep the JSON value (numbers float64).

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

// numberLiteral is an Int or Float literal's text with its sign (the parser
// keeps the minus apart from the digits).
func numberLiteral(doc *ast.Document, v ast.Value) string {
	switch v.Kind {
	case ast.ValueKindInteger:
		iv := doc.IntValues[v.Ref]
		if iv.Negative {
			return "-" + doc.Input.ByteSliceString(iv.Raw)
		}
		return doc.Input.ByteSliceString(iv.Raw)
	case ast.ValueKindFloat:
		fv := doc.FloatValues[v.Ref]
		if fv.Negative {
			return "-" + doc.Input.ByteSliceString(fv.Raw)
		}
		return doc.Input.ByteSliceString(fv.Raw)
	}
	return doc.ValueContentString(v)
}

// stringValue is a string literal's value: escapes processed, block strings
// dedented.
func stringValue(doc *ast.Document, ref int) string {
	raw := doc.StringValueContentString(ref)
	if doc.StringValueIsBlockString(ref) {
		return blockStringValue(raw)
	}
	return unescapeGraphQLString(raw)
}

// unescapeGraphQLString processes the escapes of a quoted GraphQL string.
func unescapeGraphQLString(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		switch s[i] {
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'u':
			r, n := readUnicodeEscape(s[i+1:])
			if n == 0 {
				b.WriteString(`\u`)
				continue
			}
			i += n
			if utf16.IsSurrogate(r) && strings.HasPrefix(s[i+1:], `\u`) {
				if r2, n2 := readUnicodeEscape(s[i+3:]); n2 > 0 {
					if pair := utf16.DecodeRune(r, r2); pair != utf8.RuneError {
						r = pair
						i += 2 + n2
					}
				}
			}
			b.WriteRune(r)
		default: // \" \\ \/
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func readUnicodeEscape(s string) (rune, int) {
	if strings.HasPrefix(s, "{") {
		end := strings.IndexByte(s, '}')
		if end < 0 {
			return 0, 0
		}
		v, err := strconv.ParseUint(s[1:end], 16, 32)
		if err != nil {
			return 0, 0
		}
		return rune(v), end + 1
	}
	if len(s) < 4 {
		return 0, 0
	}
	v, err := strconv.ParseUint(s[:4], 16, 32)
	if err != nil {
		return 0, 0
	}
	return rune(v), 4
}

// blockStringValue is the spec's BlockStringValue: common indentation and
// blank leading/trailing lines removed, \""" unescaped.
func blockStringValue(raw string) string {
	raw = strings.ReplaceAll(raw, `\"""`, `"""`)
	lines := strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(raw), "\n")
	common := -1
	for i, line := range lines {
		if i == 0 {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if indent < len(line) && (common < 0 || indent < common) {
			common = indent
		}
	}
	if common > 0 {
		for i := 1; i < len(lines); i++ {
			if len(lines[i]) >= common {
				lines[i] = lines[i][common:]
			} else {
				lines[i] = ""
			}
		}
	}
	for len(lines) > 0 && strings.TrimLeft(lines[0], " \t") == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimLeft(lines[len(lines)-1], " \t") == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

// valueFromAST is graphql-js valueFromAST: the value of a literal (which may
// contain variables) at type t; ok is false for an invalid value or a
// missing variable.
func (s *schemaIndex) valueFromAST(doc *ast.Document, v ast.Value, t *typeRef, vars map[string]interface{}) (interface{}, bool) {
	if v.Kind == ast.ValueKindVariable {
		val, ok := vars[doc.VariableValueNameString(v.Ref)]
		if !ok {
			return nil, false
		}
		if val == nil && t.nonNull {
			return nil, false
		}
		return val, true
	}
	if t.nonNull {
		if v.Kind == ast.ValueKindNull {
			return nil, false
		}
		return s.valueFromAST(doc, v, t.of, vars)
	}
	if v.Kind == ast.ValueKindNull {
		return nil, true
	}
	if t.list {
		if v.Kind != ast.ValueKindList {
			item, ok := s.valueFromAST(doc, v, t.of, vars)
			if !ok {
				return nil, false
			}
			return []interface{}{item}, true
		}
		refs := doc.ListValues[v.Ref].Refs
		out := make([]interface{}, 0, len(refs))
		for _, ref := range refs {
			item := doc.Value(ref)
			if s.missingVariable(doc, item, vars) {
				if t.of.nonNull {
					return nil, false
				}
				out = append(out, nil)
				continue
			}
			iv, ok := s.valueFromAST(doc, item, t.of, vars)
			if !ok {
				return nil, false
			}
			out = append(out, iv)
		}
		return out, true
	}
	td := s.types[t.name]
	if td == nil {
		return nil, false
	}
	switch td.kind {
	case kindInputObject:
		if v.Kind != ast.ValueKindObject {
			return nil, false
		}
		given := map[string]ast.Value{}
		for _, ref := range doc.ObjectValues[v.Ref].Refs {
			given[doc.ObjectFieldNameString(ref)] = doc.ObjectFieldValue(ref)
		}
		out := make(map[string]interface{}, len(td.inputFields))
		for _, f := range td.inputFields {
			fv, present := given[f.name]
			if !present || s.missingVariable(doc, fv, vars) {
				if f.hasDefault {
					if dv, ok := s.valueFromAST(s.doc, f.defaultValue, f.typ, nil); ok {
						out[f.name] = dv
					}
				} else if f.typ.nonNull {
					return nil, false
				}
				continue
			}
			val, ok := s.valueFromAST(doc, fv, f.typ, vars)
			if !ok {
				return nil, false
			}
			out[f.name] = val
		}
		return out, true
	case kindEnum:
		if v.Kind != ast.ValueKindEnum {
			return nil, false
		}
		name := doc.EnumValueNameString(v.Ref)
		if !td.enumSet[name] {
			return nil, false
		}
		return name, true
	case kindScalar:
		return s.parseLiteral(doc, v, td.name, vars)
	}
	return nil, false
}

func (s *schemaIndex) missingVariable(doc *ast.Document, v ast.Value, vars map[string]interface{}) bool {
	if v.Kind != ast.ValueKindVariable {
		return false
	}
	_, ok := vars[doc.VariableValueNameString(v.Ref)]
	return !ok
}

// parseLiteral is a scalar's parseLiteral.
func (s *schemaIndex) parseLiteral(doc *ast.Document, v ast.Value, scalar string, vars map[string]interface{}) (interface{}, bool) {
	switch scalar {
	case "Int":
		if v.Kind != ast.ValueKindInteger {
			return nil, false
		}
		n, err := strconv.ParseInt(numberLiteral(doc, v), 10, 64)
		if err != nil || n > math.MaxInt32 || n < math.MinInt32 {
			return nil, false
		}
		return n, true
	case "Float":
		if v.Kind != ast.ValueKindInteger && v.Kind != ast.ValueKindFloat {
			return nil, false
		}
		f, err := strconv.ParseFloat(numberLiteral(doc, v), 64)
		if err != nil {
			return nil, false
		}
		return f, true
	case "String":
		if v.Kind != ast.ValueKindString {
			return nil, false
		}
		return stringValue(doc, v.Ref), true
	case "Boolean":
		if v.Kind != ast.ValueKindBoolean {
			return nil, false
		}
		return bool(doc.BooleanValue(v.Ref)), true
	case "ID":
		switch v.Kind {
		case ast.ValueKindString:
			return stringValue(doc, v.Ref), true
		case ast.ValueKindInteger:
			return numberLiteral(doc, v), true
		}
		return nil, false
	}
	return valueFromASTUntyped(doc, v, vars), true
}

// valueFromASTUntyped is graphql-js valueFromASTUntyped (custom scalars'
// default parseLiteral).
func valueFromASTUntyped(doc *ast.Document, v ast.Value, vars map[string]interface{}) interface{} {
	switch v.Kind {
	case ast.ValueKindNull:
		return nil
	case ast.ValueKindInteger, ast.ValueKindFloat:
		f, _ := strconv.ParseFloat(numberLiteral(doc, v), 64)
		return f
	case ast.ValueKindString:
		return stringValue(doc, v.Ref)
	case ast.ValueKindBoolean:
		return bool(doc.BooleanValue(v.Ref))
	case ast.ValueKindEnum:
		return doc.EnumValueNameString(v.Ref)
	case ast.ValueKindList:
		refs := doc.ListValues[v.Ref].Refs
		out := make([]interface{}, len(refs))
		for i, ref := range refs {
			out[i] = valueFromASTUntyped(doc, doc.Value(ref), vars)
		}
		return out
	case ast.ValueKindObject:
		out := map[string]interface{}{}
		for _, ref := range doc.ObjectValues[v.Ref].Refs {
			out[doc.ObjectFieldNameString(ref)] = valueFromASTUntyped(doc, doc.ObjectFieldValue(ref), vars)
		}
		return out
	case ast.ValueKindVariable:
		return vars[doc.VariableValueNameString(v.Ref)]
	}
	return nil
}

// argumentValues is graphql-js getArgumentValues for one field node.
func (s *schemaIndex) argumentValues(doc *ast.Document, defs []*inputValueDef, argRefs []int, vars map[string]interface{}) (map[string]interface{}, error) {
	out := make(map[string]interface{}, len(defs))
	for _, def := range defs {
		var node ast.Value
		found := false
		for _, ref := range argRefs {
			if doc.ArgumentNameString(ref) == def.name {
				node, found = doc.ArgumentValue(ref), true
				break
			}
		}
		if !found {
			if def.hasDefault {
				if dv, ok := s.valueFromAST(s.doc, def.defaultValue, def.typ, nil); ok {
					out[def.name] = dv
				}
			} else if def.typ.nonNull {
				return nil, fmt.Errorf("Argument \"%s\" of required type \"%s\" was not provided.", def.name, def.typ)
			}
			continue
		}
		if node.Kind == ast.ValueKindVariable {
			name := doc.VariableValueNameString(node.Ref)
			val, ok := vars[name]
			if !ok {
				if def.hasDefault {
					if dv, ok := s.valueFromAST(s.doc, def.defaultValue, def.typ, nil); ok {
						out[def.name] = dv
					}
				} else if def.typ.nonNull {
					return nil, fmt.Errorf("Argument \"%s\" of required type \"%s\" was provided the variable \"$%s\" which was not provided a runtime value.", def.name, def.typ, name)
				}
				continue
			}
			if val == nil && def.typ.nonNull {
				return nil, fmt.Errorf("Argument \"%s\" of non-null type \"%s\" must not be null.", def.name, def.typ)
			}
			out[def.name] = val
			continue
		}
		if node.Kind == ast.ValueKindNull && def.typ.nonNull {
			return nil, fmt.Errorf("Argument \"%s\" of non-null type \"%s\" must not be null.", def.name, def.typ)
		}
		val, ok := s.valueFromAST(doc, node, def.typ, vars)
		if !ok {
			printed, _ := doc.PrintValueBytes(node, nil)
			return nil, fmt.Errorf("Argument \"%s\" has invalid value %s.", def.name, printed)
		}
		out[def.name] = val
	}
	return out, nil
}

// coerceVariables is graphql-js getVariableValues: the coerced variables or
// every error, worded as graphql-js words them.
func (s *schemaIndex) coerceVariables(doc *ast.Document, opRef int, inputs map[string]interface{}) (map[string]interface{}, []string) {
	out := map[string]interface{}{}
	var errs []string
	op := doc.OperationDefinitions[opRef]
	for _, ref := range op.VariableDefinitions.Refs {
		vd := doc.VariableDefinitions[ref]
		name := doc.VariableValueNameString(vd.VariableValue.Ref)
		t := s.typeRefOf(doc, vd.Type)
		if td := s.types[t.namedType()]; td == nil || td.isComposite() {
			errs = append(errs, fmt.Sprintf("Variable \"$%s\" expected value of type \"%s\" which cannot be used as an input type.", name, t))
			continue
		}
		val, present := inputs[name]
		if !present {
			if vd.DefaultValue.IsDefined {
				if dv, ok := s.valueFromAST(doc, vd.DefaultValue.Value, t, nil); ok {
					out[name] = dv
				}
			} else if t.nonNull {
				errs = append(errs, fmt.Sprintf("Variable \"$%s\" of required type \"%s\" was not provided.", name, t))
			}
			continue
		}
		if val == nil && t.nonNull {
			errs = append(errs, fmt.Sprintf("Variable \"$%s\" of non-null type \"%s\" must not be null.", name, t))
			continue
		}
		coerced := s.coerceInput(val, t, nil, func(path []interface{}, invalid interface{}, msg string) {
			prefix := fmt.Sprintf("Variable \"$%s\" got invalid value %s", name, inspect(invalid))
			if len(path) > 0 {
				prefix += fmt.Sprintf(" at \"%s%s\"", name, printPath(path))
			}
			errs = append(errs, prefix+"; "+msg)
		})
		out[name] = coerced
	}
	return out, errs
}

func printPath(path []interface{}) string {
	var b strings.Builder
	for _, p := range path {
		switch x := p.(type) {
		case int:
			fmt.Fprintf(&b, "[%d]", x)
		default:
			fmt.Fprintf(&b, ".%v", x)
		}
	}
	return b.String()
}

// coerceInput is graphql-js coerceInputValue for a JSON value.
func (s *schemaIndex) coerceInput(v interface{}, t *typeRef, path []interface{}, fail func(path []interface{}, invalid interface{}, msg string)) interface{} {
	if t.nonNull {
		if v == nil {
			fail(path, v, fmt.Sprintf("Expected non-nullable type \"%s\" not to be null.", t))
			return nil
		}
		return s.coerceInput(v, t.of, path, fail)
	}
	if v == nil {
		return nil
	}
	if t.list {
		if list, ok := v.([]interface{}); ok {
			out := make([]interface{}, len(list))
			for i, item := range list {
				out[i] = s.coerceInput(item, t.of, appendPath(path, i), fail)
			}
			return out
		}
		return []interface{}{s.coerceInput(v, t.of, path, fail)}
	}
	td := s.types[t.name]
	if td == nil {
		return v
	}
	switch td.kind {
	case kindInputObject:
		m, ok := v.(map[string]interface{})
		if !ok {
			fail(path, v, fmt.Sprintf("Expected type \"%s\" to be an object.", td.name))
			return nil
		}
		out := make(map[string]interface{}, len(td.inputFields))
		known := map[string]bool{}
		for _, f := range td.inputFields {
			known[f.name] = true
			fv, present := m[f.name]
			if !present {
				if f.hasDefault {
					if dv, ok := s.valueFromAST(s.doc, f.defaultValue, f.typ, nil); ok {
						out[f.name] = dv
					}
				} else if f.typ.nonNull {
					fail(path, v, fmt.Sprintf("Field \"%s\" of required type \"%s\" was not provided.", f.name, f.typ))
				}
				continue
			}
			out[f.name] = s.coerceInput(fv, f.typ, appendPath(path, f.name), fail)
		}
		for k := range m {
			if !known[k] {
				fail(path, v, fmt.Sprintf("Field \"%s\" is not defined by type \"%s\".", k, td.name))
			}
		}
		return out
	case kindEnum:
		str, ok := v.(string)
		if !ok {
			fail(path, v, fmt.Sprintf("Enum \"%s\" cannot represent non-string value: %s.", td.name, inspect(v)))
			return nil
		}
		if !td.enumSet[str] {
			fail(path, v, fmt.Sprintf("Value \"%s\" does not exist in \"%s\" enum.", str, td.name))
			return nil
		}
		return str
	case kindScalar:
		out, msg := parseValue(td.name, v)
		if msg != "" {
			fail(path, v, msg)
			return nil
		}
		return out
	}
	return v
}

func appendPath(path []interface{}, el interface{}) []interface{} {
	return append(path[:len(path):len(path)], el)
}

// parseValue is a built-in scalar's parseValue (custom scalars keep the
// value); the message is graphql-js's for an invalid value.
func parseValue(scalar string, v interface{}) (interface{}, string) {
	switch scalar {
	case "Int":
		f, isNum := toFloat(v)
		if !isNum || f != math.Trunc(f) || math.IsInf(f, 0) {
			return nil, "Int cannot represent non-integer value: " + inspect(v)
		}
		if f > math.MaxInt32 || f < math.MinInt32 {
			return nil, "Int cannot represent non 32-bit signed integer value: " + inspect(v)
		}
		return int64(f), ""
	case "Float":
		f, isNum := toFloat(v)
		if !isNum || math.IsInf(f, 0) || math.IsNaN(f) {
			return nil, "Float cannot represent non numeric value: " + inspect(v)
		}
		return f, ""
	case "String":
		if str, ok := v.(string); ok {
			return str, ""
		}
		return nil, "String cannot represent a non string value: " + inspect(v)
	case "Boolean":
		if b, ok := v.(bool); ok {
			return b, ""
		}
		return nil, "Boolean cannot represent a non boolean value: " + inspect(v)
	case "ID":
		if str, ok := v.(string); ok {
			return str, ""
		}
		if f, isNum := toFloat(v); isNum && f == math.Trunc(f) && !math.IsInf(f, 0) {
			return FormatJSNumber(f), ""
		}
		return nil, "ID cannot represent value: " + inspect(v)
	}
	return v, ""
}

// toFloat reads a Go number as a JS number.
func toFloat(v interface{}) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint8:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	}
	return 0, false
}
