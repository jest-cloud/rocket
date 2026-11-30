package rocket

// The executor: graphql-js 16's execute() over a document graphql-go-tools
// parsed (gaps R3, R5-R12). It follows the spec's algorithms:
//
//   - ExecuteOperation picks the operation by name; query fields run
//     concurrently (graphql-js's async resolvers start together), mutation
//     root fields one after another.
//   - CollectFields applies @skip/@include, fragment spreads and inline
//     fragments with their type conditions, and merges fields by response
//     key (alias or name) in first-appearance order.
//   - ExecuteField coerces arguments (getArgumentValues), calls the field's
//     resolver or the default resolver, and completes the value.
//   - CompleteValue enforces non-null ("Cannot return null for non-nullable
//     field T.f."), walks lists, resolves abstract types, serializes leaves
//     and recurses into objects.
//
// A field error is recorded once, with the field's response path and the
// locations of its field nodes; the field becomes null, and a null in a
// non-null position propagates to the nearest nullable field or list item,
// as graphql-js propagates the thrown error. Errors are reported in response
// order (graphql-js's order for synchronous resolvers; with concurrent
// resolvers it is otherwise nondeterministic).
//
// Concurrency: sibling fields with a resolver, and the items of a list of
// objects, run concurrently, so dataloaders batch across them as they do
// across a Node tick. Resolvers must be goroutine-safe.
//
// Only work that may block gets a goroutine (see objectPlan): a field with a
// resolver, or an object value whose selection reaches one. A selection of
// default-resolved fields only (an object's scalars, a list of plain
// objects) runs inline, in the goroutine that completes its parent, and of
// the fields or list items that do get a goroutine, the last runs inline
// too, since its parent would otherwise only wait. Inline work keeps the
// panic recovery its own goroutine had, so the result, errors and paths are
// the same either way.

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"

	"github.com/jest-cloud/rocket/internal/resolver"
	"github.com/jest-cloud/rocket/internal/types"
)

// pathNode is one step of a response path; ord is the step's position in
// response order (field position among its siblings, or the list index).
type pathNode struct {
	parent *pathNode
	key    string
	index  int
	isIdx  bool
	ord    int
}

func (p *pathNode) field(key string, ord int) *pathNode {
	return &pathNode{parent: p, key: key, ord: ord}
}

func (p *pathNode) slice() []interface{} {
	depth := 0
	for n := p; n != nil; n = n.parent {
		depth++
	}
	if depth == 0 {
		return nil
	}
	out := make([]interface{}, depth)
	for n := p; n != nil; n = n.parent {
		depth--
		if n.isIdx {
			out[depth] = n.index
		} else {
			out[depth] = n.key
		}
	}
	return out
}

func (p *pathNode) order() []int {
	var out []int
	for n := p; n != nil; n = n.parent {
		out = append(out, n.ord)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

type recordedError struct {
	err   types.Error
	order []int
	seq   int
}

// execution is one operation's execution context.
type execution struct {
	ctx       context.Context
	schema    *Schema
	doc       *ast.Document
	opRef     int
	fragments map[string]int
	vars      map[string]interface{}

	mu     sync.Mutex
	errors []recordedError

	// plans is read without a lock: the items of a list start together and
	// all look up the same plan, and a mutex there made them queue and wake
	// each other. A new plan copies the map (an execution has a few plans);
	// planMu orders those copies.
	planMu sync.Mutex
	plans  atomic.Pointer[map[planKey]*objectPlan]
}

func (s *Schema) newExecution(ctx context.Context, doc *ast.Document, opRef int, vars map[string]interface{}) *execution {
	e := &execution{ctx: ctx, schema: s, doc: doc, opRef: opRef, fragments: map[string]int{}, vars: vars}
	for i := range doc.FragmentDefinitions {
		e.fragments[doc.FragmentDefinitionNameString(i)] = i
	}
	if e.vars == nil {
		e.vars = map[string]interface{}{}
	}
	return e
}

// fieldError records an error at path for the given field nodes.
func (e *execution) fieldError(err error, nodes []int, path *pathNode) {
	te := types.Error{Message: err.Error(), Path: path.slice(), Err: err}
	for _, n := range nodes {
		pos := e.doc.Fields[n].Position
		te.Locations = append(te.Locations, types.Location{Line: int(pos.LineStart), Column: int(pos.CharStart)})
	}
	var ext ExtendedError
	if errors.As(err, &ext) {
		te.Extensions = ext.Extensions()
	}
	e.mu.Lock()
	e.errors = append(e.errors, recordedError{err: te, order: path.order(), seq: len(e.errors)})
	e.mu.Unlock()
}

// sortedErrors returns the errors in response order.
func (e *execution) sortedErrors() []types.Error {
	e.mu.Lock()
	defer e.mu.Unlock()
	errs := append([]recordedError(nil), e.errors...)
	sort.SliceStable(errs, func(i, j int) bool {
		a, b := errs[i].order, errs[j].order
		for k := 0; k < len(a) && k < len(b); k++ {
			if a[k] != b[k] {
				return a[k] < b[k]
			}
		}
		if len(a) != len(b) {
			return len(a) < len(b)
		}
		return errs[i].seq < errs[j].seq
	})
	out := make([]types.Error, len(errs))
	for i, r := range errs {
		out[i] = r.err
	}
	return out
}

// collectedField is one response key and the field nodes merged into it.
type collectedField struct {
	key   string
	name  string
	nodes []int
}

// collectFields is the spec's CollectFields for selectionSet on objectType.
func (e *execution) collectFields(objectType *typeDef, selectionSet int, out []*collectedField, index map[string]*collectedField, visited map[string]bool) []*collectedField {
	doc := e.doc
	for _, selRef := range doc.SelectionSets[selectionSet].SelectionRefs {
		sel := doc.Selections[selRef]
		switch sel.Kind {
		case ast.SelectionKindField:
			f := doc.Fields[sel.Ref]
			if !e.shouldInclude(f.HasDirectives, f.Directives.Refs) {
				continue
			}
			key := doc.FieldAliasOrNameString(sel.Ref)
			if cf := index[key]; cf != nil {
				cf.nodes = append(cf.nodes, sel.Ref)
				continue
			}
			cf := &collectedField{key: key, name: doc.FieldNameString(sel.Ref), nodes: []int{sel.Ref}}
			index[key] = cf
			out = append(out, cf)
		case ast.SelectionKindInlineFragment:
			frag := doc.InlineFragments[sel.Ref]
			if !e.shouldInclude(frag.HasDirectives, frag.Directives.Refs) {
				continue
			}
			if frag.TypeCondition.Type != ast.InvalidRef && !e.typeConditionMatches(doc.InlineFragmentTypeConditionNameString(sel.Ref), objectType) {
				continue
			}
			if frag.HasSelections {
				out = e.collectFields(objectType, frag.SelectionSet, out, index, visited)
			}
		case ast.SelectionKindFragmentSpread:
			spread := doc.FragmentSpreads[sel.Ref]
			if !e.shouldInclude(spread.HasDirectives, spread.Directives.Refs) {
				continue
			}
			name := doc.FragmentSpreadNameString(sel.Ref)
			if visited[name] {
				continue
			}
			visited[name] = true
			fragRef, ok := e.fragments[name]
			if !ok {
				continue
			}
			if !e.typeConditionMatches(string(doc.FragmentDefinitionTypeName(fragRef)), objectType) {
				continue
			}
			out = e.collectFields(objectType, doc.FragmentDefinitions[fragRef].SelectionSet, out, index, visited)
		}
	}
	return out
}

func (e *execution) typeConditionMatches(condition string, objectType *typeDef) bool {
	if condition == objectType.name {
		return true
	}
	ct := e.schema.index.typ(condition)
	return ct != nil && ct.isAbstract() && ct.possibleSet[objectType.name]
}

// shouldInclude applies @skip and @include.
func (e *execution) shouldInclude(has bool, directiveRefs []int) bool {
	if !has {
		return true
	}
	doc := e.doc
	for _, d := range directiveRefs {
		name := doc.DirectiveNameString(d)
		if name != "skip" && name != "include" {
			continue
		}
		v, ok := doc.DirectiveArgumentValueByName(d, []byte("if"))
		if !ok {
			continue
		}
		cond, _ := e.schema.index.valueFromAST(doc, v, &typeRef{nonNull: true, of: &typeRef{name: "Boolean"}}, e.vars)
		b, _ := cond.(bool)
		if name == "skip" && b {
			return false
		}
		if name == "include" && !b {
			return false
		}
	}
	return true
}

// subfields collects the selection sets of all field nodes on objectType.
func (e *execution) subfields(objectType *typeDef, nodes []int) []*collectedField {
	var out []*collectedField
	index := map[string]*collectedField{}
	visited := map[string]bool{}
	for _, n := range nodes {
		f := e.doc.Fields[n]
		if f.HasSelections {
			out = e.collectFields(objectType, f.SelectionSet, out, index, visited)
		}
	}
	return out
}

// objectPlan is how the fields of one selection on one object type execute:
// the collected fields, their definitions and resolvers, and for each
// whether it may block and whether it runs under its own panic recovery. One
// execution builds it once per (object type, parent field), and every object
// completed there (each item of a list) reuses it.
type objectPlan struct {
	fields  []*collectedField
	entries []planEntry
	// last is the last blocking field (it runs inline), -1 when none.
	last      int
	nBlocking int
}

type planEntry struct {
	fd    *fieldDef // nil for __typename, the introspection meta fields and undefined fields
	fn    FieldResolveFn
	hasFn bool // a resolver is registered for the field
	// blocking: the field has a resolver, or its value is an object whose
	// selection reaches one (blockingValue). Only these run concurrently.
	blocking bool
	// guarded: the field has a resolver or a composite value; it runs under
	// recoverField, as it did when every such field had its own goroutine.
	guarded bool
}

type planKey struct {
	td *typeDef
	cf *collectedField
}

// maxPlanDepth bounds how deep blockingValue looks into a selection; past
// it a value counts as blocking (it then runs in its own goroutine, as every
// object value did before plans).
const maxPlanDepth = 32

// newPlan classifies fields on objectType.
func (e *execution) newPlan(objectType *typeDef, fields []*collectedField, depth int) *objectPlan {
	p := &objectPlan{fields: fields, entries: make([]planEntry, len(fields)), last: -1}
	for i, f := range fields {
		en := &p.entries[i]
		en.fn, en.hasFn = e.schema.fieldResolver(objectType.name, f.name)
		var composite *typeDef
		if f.name != "__typename" {
			en.fd = objectType.field(f.name)
		}
		if en.fd != nil {
			if td := e.schema.index.typ(en.fd.typ.namedType()); td != nil && td.isComposite() {
				composite = td
			}
		}
		en.guarded = en.hasFn || composite != nil
		en.blocking = en.hasFn || (composite != nil && e.blockingValue(composite, f, depth+1))
		if en.blocking {
			p.nBlocking++
			p.last = i
		}
	}
	return p
}

// objectPlan returns the plan for cf's selection on the object type td.
func (e *execution) objectPlan(td *typeDef, cf *collectedField, depth int) *objectPlan {
	key := planKey{td: td, cf: cf}
	if m := e.plans.Load(); m != nil {
		if p := (*m)[key]; p != nil {
			return p
		}
	}
	p := e.newPlan(td, e.subfields(td, cf.nodes), depth)
	e.planMu.Lock()
	defer e.planMu.Unlock()
	var old map[planKey]*objectPlan
	if m := e.plans.Load(); m != nil {
		old = *m
	}
	if q := old[key]; q != nil {
		return q
	}
	next := make(map[planKey]*objectPlan, len(old)+1)
	for k, v := range old {
		next[k] = v
	}
	next[key] = p
	e.plans.Store(&next)
	return p
}

// blockingValue says whether completing cf's value of the composite type td
// may block: whether the selection on any object type the value can be
// reaches a resolver.
func (e *execution) blockingValue(td *typeDef, cf *collectedField, depth int) bool {
	if depth > maxPlanDepth {
		return true
	}
	if td.kind == kindObject {
		return e.objectPlan(td, cf, depth).nBlocking > 0
	}
	for _, name := range td.possible {
		if pt := e.schema.index.typ(name); pt != nil && pt.kind == kindObject && e.objectPlan(pt, cf, depth).nBlocking > 0 {
			return true
		}
	}
	return false
}

// executeFields executes the plan's fields on source of objectType. It
// returns the ordered result, or thrown when a non-null field failed (the
// object is then null in its parent).
func (e *execution) executeFields(objectType *typeDef, source interface{}, p *objectPlan, path *pathNode, serial bool) (*OrderedMap, bool) {
	fields := p.fields
	r := &fieldsRun{e: e, objectType: objectType, source: source, p: p,
		paths: make([]pathNode, len(fields)), results: make([]fieldResult, len(fields))}
	for i, f := range fields {
		r.paths[i] = pathNode{parent: path, key: f.key, ord: i}
	}
	if serial || len(fields) == 1 {
		for i := range fields {
			r.run(i)
		}
	} else {
		// The blocking fields start first, all but the last in their own
		// goroutines; the last runs here. Then the rest, inline.
		for i := range fields {
			if p.entries[i].blocking && i != p.last {
				r.wg.Add(1)
				go r.spawn(i)
			}
		}
		if p.last >= 0 {
			r.guarded(p.last)
		}
		for i := range fields {
			switch en := &p.entries[i]; {
			case en.blocking:
			case en.guarded:
				r.guarded(i)
			default:
				r.run(i)
			}
		}
		r.wg.Wait()
	}
	out := NewOrderedMap(len(fields))
	for i, f := range fields {
		res := &r.results[i]
		if res.thrown {
			return nil, true
		}
		if res.present {
			out.Append(f.key, res.value)
		}
	}
	return out, false
}

// fieldsRun is one executeFields call: its fields' paths and results.
type fieldsRun struct {
	e          *execution
	objectType *typeDef
	source     interface{}
	p          *objectPlan
	paths      []pathNode
	results    []fieldResult
	wg         sync.WaitGroup
}

type fieldResult struct {
	value   interface{}
	present bool
	thrown  bool
}

func (r *fieldsRun) run(i int) {
	res := &r.results[i]
	res.value, res.present, res.thrown = r.e.executeField(r.objectType, r.source, r.p.fields[i], &r.p.entries[i], &r.paths[i])
}

// guarded runs field i under the panic recovery a field's goroutine has.
func (r *fieldsRun) guarded(i int) {
	defer r.e.recoverField(r.p.fields[i].nodes, &r.paths[i], &r.results[i].thrown, &r.results[i].present)
	r.run(i)
}

func (r *fieldsRun) spawn(i int) {
	defer r.wg.Done()
	r.guarded(i)
}

// recoverField turns a panic in a field's goroutine into a field error.
func (e *execution) recoverField(nodes []int, path *pathNode, thrown, present *bool) {
	if r := recover(); r != nil {
		e.fieldError(panicError(r), nodes, path)
		*present = true
	}
}

func panicError(r interface{}) error {
	if err, ok := r.(error); ok {
		return err
	}
	return fmt.Errorf("%v", r)
}

// executeField is the spec's ExecuteField. present is false for a field
// that is not defined on the type (validation prevents it).
func (e *execution) executeField(objectType *typeDef, source interface{}, cf *collectedField, en *planEntry, path *pathNode) (value interface{}, present bool, thrown bool) {
	if cf.name == "__typename" {
		return objectType.name, true, false
	}
	idx := e.schema.index
	if objectType.name == idx.query {
		switch cf.name {
		case "__schema":
			return e.completeIntrospection(introSchemaType, cf, path, idx.introspectSchema())
		case "__type":
			args, err := idx.argumentValues(e.doc, []*inputValueDef{{name: "name", typ: &typeRef{nonNull: true, of: &typeRef{name: "String"}}}}, e.doc.Fields[cf.nodes[0]].Arguments.Refs, e.vars)
			if err != nil {
				e.fieldError(err, cf.nodes, path)
				return nil, true, false
			}
			name, _ := args["name"].(string)
			return e.completeIntrospection(introTypeType, cf, path, idx.introspectType(name))
		}
	}
	fd := en.fd
	if fd == nil {
		return nil, false, false
	}
	result, err := e.resolveField(objectType, fd, en, source, cf, path)
	if err != nil {
		e.fieldError(err, cf.nodes, path)
		return nil, true, fd.typ.nonNull
	}
	out, th := e.completeValue(fd.typ, objectType, fd, cf, path, result)
	if th && !fd.typ.nonNull {
		return nil, true, false
	}
	return out, true, th
}

// resolveField coerces the arguments and calls the resolver.
//
// A field resolved by Rocket's default resolver (or by a
// Config.DefaultFieldResolver under Config.DefaultResolverSourceOnly), or
// read from an introspection value, gets only the params those read: Source,
// Context, Info.FieldName and Info.ParentType, and Args when the field
// defines arguments (their coercion errors stay field errors). Building
// Info.Path for every scalar was most of the executor's allocation.
func (e *execution) resolveField(objectType *typeDef, fd *fieldDef, en *planEntry, source interface{}, cf *collectedField, path *pathNode) (result interface{}, err error) {
	_, intro := source.(introValue)
	cfg := &e.schema.config
	lean := intro || (!en.hasFn && (cfg.DefaultFieldResolver == nil || cfg.DefaultResolverSourceOnly))
	var args map[string]interface{}
	if !lean || len(fd.args) > 0 {
		node := e.doc.Fields[cf.nodes[0]]
		if args, err = e.schema.index.argumentValues(e.doc, fd.args, node.Arguments.Refs, e.vars); err != nil {
			return nil, err
		}
	}
	params := ResolveParams{
		Source:  source,
		Args:    args,
		Context: e.ctx,
		Info:    ResolveInfo{FieldName: cf.name, ParentType: objectType.name},
	}
	if !lean {
		params.Info.Path = path.slice()
		params.Info.ReturnType = fd.returnType()
		params.Info.VariableValues = e.vars
	}
	defer func() {
		if r := recover(); r != nil {
			err = panicError(r)
			if e.schema.config.PanicStack {
				err = fmt.Errorf("%w\n%s", err, debug.Stack())
			}
		}
	}()
	if iv, ok := source.(introValue); ok {
		return iv.introField(cf.name, args), nil
	}
	if en.hasFn {
		return en.fn(params)
	}
	if cfg.DefaultFieldResolver != nil {
		return cfg.DefaultFieldResolver(params)
	}
	return resolver.DefaultFieldResolver(params)
}

// isNull is graphql-js's `result == null`: nil, a nil pointer, map, slice or
// interface, or a host value Config.IsNull recognizes (JS undefined).
func (e *execution) isNull(v interface{}) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface, reflect.Func, reflect.Chan:
		if rv.IsNil() {
			return true
		}
	}
	if e.schema.config.IsNull != nil {
		return e.schema.config.IsNull(v)
	}
	return false
}

// completeValue is the spec's CompleteValue. thrown means the value is
// invalid in this position (its error is recorded) and the null propagates
// to the nearest nullable field or list item.
func (e *execution) completeValue(t *typeRef, parent *typeDef, fd *fieldDef, cf *collectedField, path *pathNode, result interface{}) (interface{}, bool) {
	if err, ok := result.(error); ok && !e.isNull(result) {
		e.fieldError(err, cf.nodes, path)
		return nil, true
	}
	if t.nonNull {
		out, thrown := e.completeValue(t.of, parent, fd, cf, path, result)
		if thrown {
			return nil, true
		}
		if out == nil {
			e.fieldError(fmt.Errorf("Cannot return null for non-nullable field %s.%s.", parent.name, fd.name), cf.nodes, path)
			return nil, true
		}
		return out, false
	}
	if e.isNull(result) {
		return nil, false
	}
	if t.list {
		return e.completeList(t, parent, fd, cf, path, result)
	}
	td := e.schema.index.typ(t.name)
	if td == nil {
		e.fieldError(fmt.Errorf("Unknown type \"%s\".", t.name), cf.nodes, path)
		return nil, true
	}
	switch td.kind {
	case kindScalar, kindEnum:
		out, err := e.serializeLeaf(td, result)
		if err != nil {
			e.fieldError(err, cf.nodes, path)
			return nil, true
		}
		return out, false
	case kindInterface, kindUnion:
		runtime, value, err := e.resolveAbstract(td, parent, fd, result)
		if err != nil {
			e.fieldError(err, cf.nodes, path)
			return nil, true
		}
		return e.completeObject(runtime, cf, path, value)
	case kindObject:
		return e.completeObject(td, cf, path, result)
	}
	e.fieldError(fmt.Errorf("Cannot complete value of unexpected output type: \"%s\".", td.name), cf.nodes, path)
	return nil, true
}

func (e *execution) completeObject(td *typeDef, cf *collectedField, path *pathNode, value interface{}) (interface{}, bool) {
	out, thrown := e.executeFields(td, value, e.objectPlan(td, cf, 0), path, false)
	if thrown {
		return nil, true
	}
	return out, false
}

// completeList is completeListValue: items complete concurrently when they
// are objects whose selection may block (the last one inline); a failed
// non-null item fails the list.
func (e *execution) completeList(t *typeRef, parent *typeDef, fd *fieldDef, cf *collectedField, path *pathNode, result interface{}) (interface{}, bool) {
	items, ok := iterate(result)
	if !ok {
		e.fieldError(&GraphQLError{Message: fmt.Sprintf("Expected Iterable, but did not find one for field \"%s.%s\".", parent.name, fd.name)}, cf.nodes, path)
		return nil, true
	}
	out := make([]interface{}, len(items))
	thrown := make([]bool, len(items))
	paths := make([]pathNode, len(items))
	for i := range paths {
		paths[i] = pathNode{parent: path, index: i, isIdx: true, ord: i}
	}
	itemType := t.of
	run := func(i int) {
		v, th := e.completeValue(itemType, parent, fd, cf, &paths[i], items[i])
		if th && !itemType.nonNull {
			v, th = nil, false
		}
		out[i], thrown[i] = v, th
	}
	itd := e.schema.index.typ(itemType.namedType())
	if len(items) > 1 && itd != nil && itd.isComposite() {
		guarded := func(i int) {
			defer func() {
				if r := recover(); r != nil {
					e.fieldError(panicError(r), cf.nodes, &paths[i])
					out[i], thrown[i] = nil, itemType.nonNull
				}
			}()
			run(i)
		}
		if e.blockingValue(itd, cf, 0) {
			last := len(items) - 1
			var wg sync.WaitGroup
			for i := 0; i < last; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					guarded(i)
				}(i)
			}
			guarded(last)
			wg.Wait()
		} else {
			for i := range items {
				guarded(i)
			}
		}
	} else {
		for i := range items {
			run(i)
		}
	}
	for _, th := range thrown {
		if th {
			return nil, true
		}
	}
	return out, false
}

// iterate reads a Go slice or array as a JS iterable.
func iterate(v interface{}) ([]interface{}, bool) {
	if list, ok := v.([]interface{}); ok {
		return list, true
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil, false
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil, false
	}
	out := make([]interface{}, rv.Len())
	for i := range out {
		out[i] = rv.Index(i).Interface()
	}
	return out, true
}

func (e *execution) serializeLeaf(td *typeDef, v interface{}) (interface{}, error) {
	if td.kind == kindEnum {
		return serializeEnum(td, v)
	}
	if fn, ok := e.schema.config.Scalars[td.name]; ok {
		return fn(v)
	}
	if fn, ok := builtinScalars[td.name]; ok {
		return fn(v)
	}
	return identity(v)
}

// entityValue is an _entities item: the resolved entity and the
// representation's __typename (@apollo/subgraph adds that __typename to the
// result so _Entity resolves to it).
type entityValue struct {
	typename string
	value    interface{}
}

// resolveAbstract is completeAbstractValue's type resolution: Config's
// ResolveType, then graphql-js's defaultTypeResolver (`value.__typename`),
// then the Go struct's type name (Rocket's old rule).
func (e *execution) resolveAbstract(td *typeDef, parent *typeDef, fd *fieldDef, value interface{}) (*typeDef, interface{}, error) {
	var name string
	if ev, ok := value.(*entityValue); ok {
		name, value = ev.typename, ev.value
	} else if e.schema.config.ResolveType != nil {
		name = e.schema.config.ResolveType(value, td.name)
	}
	if name == "" {
		name = typenameOf(value)
	}
	if name == "" {
		if n := structTypeName(value); n != "" && td.possibleSet[n] {
			name = n
		}
	}
	if name == "" {
		return nil, nil, gqlErrorf("Abstract type \"%s\" must resolve to an Object type at runtime for field \"%s.%s\". Either the \"%s\" type should provide a \"resolveType\" function or each possible type should provide an \"isTypeOf\" function.", td.name, parent.name, fd.name, td.name)
	}
	rt := e.schema.index.typ(name)
	if rt == nil {
		return nil, nil, gqlErrorf("Abstract type \"%s\" was resolved to a type \"%s\" that does not exist inside the schema.", td.name, name)
	}
	if rt.kind != kindObject {
		return nil, nil, gqlErrorf("Abstract type \"%s\" was resolved to a non-object type \"%s\".", td.name, name)
	}
	if !td.possibleSet[name] {
		return nil, nil, gqlErrorf("Runtime Object type \"%s\" is not a possible type for \"%s\".", name, td.name)
	}
	return rt, value, nil
}

// typenameOf reads a string __typename from a map or keyed object.
func typenameOf(v interface{}) string {
	switch x := v.(type) {
	case map[string]interface{}:
		s, _ := x["__typename"].(string)
		return s
	case KeyedObject:
		got, _ := x.Get("__typename")
		s, _ := got.(string)
		return s
	}
	return ""
}

func structTypeName(v interface{}) string {
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return ""
		}
		rv = rv.Elem()
	}
	if rv.Kind() == reflect.Struct {
		return rv.Type().Name()
	}
	return ""
}
