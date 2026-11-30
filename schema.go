package rocket

import (
	"context"
	"errors"
	"fmt"
	httphandler "net/http"
	"os"
	"reflect"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvalidation"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"

	"github.com/jest-cloud/rocket/internal/registry"
	"github.com/jest-cloud/rocket/internal/types"
)

// BuildSchema builds an executable GraphQL schema from SDL and module
// resolvers. This is the main entry point for Rocket.
func BuildSchema(config Config, modules ...ModuleResolvers) (*Schema, error) {
	sdl := config.SchemaSDL
	if config.SchemaPath != "" {
		b, err := os.ReadFile(config.SchemaPath)
		if err != nil {
			return nil, fmt.Errorf("failed to read schema file: %w", err)
		}
		sdl = string(b)
	}
	if sdl == "" {
		return nil, errors.New("no schema: set Config.SchemaPath or Config.SchemaSDL")
	}

	facts, err := scanSDL(sdl)
	if err != nil {
		return nil, err
	}
	prefix, suffix := preamble(facts, config.Federation.Enabled)
	full := prefix + "\n" + sdl + "\n" + suffix

	schemaDoc, report := astparser.ParseGraphqlDocumentString(full)
	if report.HasErrors() {
		return nil, fmt.Errorf("failed to parse schema: %v", report.Error())
	}
	// Built-in scalars, directives and introspection types first, then
	// extensions merged into their types.
	if err := asttransform.MergeDefinitionWithBaseSchema(&schemaDoc); err != nil {
		return nil, fmt.Errorf("failed to merge base schema: %w", err)
	}
	astnormalization.NormalizeDefinition(&schemaDoc, &report)
	if report.HasErrors() {
		return nil, fmt.Errorf("failed to normalize schema: %v", report.Error())
	}

	s := &Schema{
		config:          config,
		resolvers:       registry.NewResolverRegistry(modules...),
		schemaDoc:       &schemaDoc,
		index:           buildIndex(&schemaDoc),
		entityResolvers: map[string]EntityResolveFn{},
		serviceSDL:      sdl,
	}
	if config.Federation.Enabled {
		for _, module := range modules {
			for typename, fn := range module.EntityResolvers() {
				s.entityResolvers[typename] = fn
			}
		}
		s.resolvers.Query["_entities"] = s.entitiesResolver
		s.resolvers.Query["_service"] = serviceResolver(sdl)
	}
	return s, nil
}

// Schema represents a compiled and executable GraphQL schema
type Schema struct {
	config          Config
	resolvers       *registry.ResolverRegistry
	schemaDoc       *ast.Document
	index           *schemaIndex
	entityResolvers map[string]EntityResolveFn
	serviceSDL      string
}

// GetContextBuilder returns the context builder function if configured
// This is used by the HTTP handler to build per-request context (Apollo-style pattern)
func (s *Schema) GetContextBuilder() func(r *httphandler.Request) context.Context {
	return s.config.ContextBuilder
}

// fieldResolver returns the registered resolver for typeName.field.
func (s *Schema) fieldResolver(typeName, field string) (FieldResolveFn, bool) {
	switch typeName {
	case s.index.query:
		fn, ok := s.resolvers.Query[field]
		return fn, ok
	case s.index.mutation:
		fn, ok := s.resolvers.Mutation[field]
		return fn, ok
	}
	return s.resolvers.GetTypeResolver(typeName, field)
}

// Execute executes a GraphQL query or mutation.
func (s *Schema) Execute(ctx context.Context, query string, variables map[string]interface{}, operationName string) *Result {
	return s.ExecuteRequest(ctx, Request{Query: query, Variables: variables, OperationName: operationName})
}

// ExecuteRequest executes a query or mutation. A subscription operation is
// refused; use Subscribe.
func (s *Schema) ExecuteRequest(ctx context.Context, req Request) *Result {
	e, op, res := s.prepare(ctx, req)
	if res != nil {
		return res
	}
	if op.OperationType == ast.OperationTypeSubscription {
		return &Result{Errors: []Error{{Message: "Subscriptions must be executed over WebSocket using the /graphql/ws endpoint"}}}
	}
	return e.executeOperation(op)
}

// prepare parses and (unless the request is prevalidated) validates the
// document, picks the operation and coerces the variables.
func (s *Schema) prepare(ctx context.Context, req Request) (*execution, ast.OperationDefinition, *Result) {
	doc, report := astparser.ParseGraphqlDocumentString(req.Query)
	if report.HasErrors() {
		return nil, ast.OperationDefinition{}, &Result{Errors: reportErrors(report)}
	}
	if !req.Prevalidated {
		if errs := s.validate(req.Query, req.OperationName); len(errs) > 0 {
			return nil, ast.OperationDefinition{}, &Result{Errors: errs}
		}
	}
	opRef, msg := pickOperation(&doc, req.OperationName)
	if opRef < 0 {
		return nil, ast.OperationDefinition{}, &Result{Errors: []Error{{Message: msg}}}
	}
	vars := req.Variables
	if !req.Prevalidated {
		coerced, errs := s.index.coerceVariables(&doc, opRef, req.Variables)
		if len(errs) > 0 {
			out := &Result{}
			for _, m := range errs {
				out.Errors = append(out.Errors, Error{Message: m})
			}
			return nil, ast.OperationDefinition{}, out
		}
		vars = coerced
	}
	return s.newExecution(ctx, &doc, opRef, vars), doc.OperationDefinitions[opRef], nil
}

// validate runs graphql-go-tools' operation validator on a normalized copy
// of the document (the executor itself walks the document as written).
func (s *Schema) validate(query, operationName string) []Error {
	doc, report := astparser.ParseGraphqlDocumentString(query)
	if report.HasErrors() {
		return reportErrors(report)
	}
	norm := astnormalization.NewWithOpts(astnormalization.WithInlineFragmentSpreads())
	if operationName != "" {
		norm.NormalizeNamedOperation(&doc, s.schemaDoc, []byte(operationName), &report)
	} else {
		norm.NormalizeOperation(&doc, s.schemaDoc, &report)
	}
	if report.HasErrors() {
		return reportErrors(report)
	}
	astvalidation.DefaultOperationValidator().Validate(&doc, s.schemaDoc, &report)
	if report.HasErrors() {
		return reportErrors(report)
	}
	return nil
}

func reportErrors(report operationreport.Report) []Error {
	var out []Error
	for _, e := range report.ExternalErrors {
		ge := Error{Message: e.Message}
		for _, l := range e.Locations {
			ge.Locations = append(ge.Locations, Location{Line: int(l.Line), Column: int(l.Column)})
		}
		out = append(out, ge)
	}
	for _, e := range report.InternalErrors {
		out = append(out, Error{Message: e.Error(), Err: e})
	}
	if len(out) == 0 {
		out = append(out, Error{Message: report.Error()})
	}
	return out
}

// pickOperation is graphql-js getOperationAST with execute()'s messages.
func pickOperation(doc *ast.Document, name string) (int, string) {
	if name == "" {
		switch len(doc.OperationDefinitions) {
		case 0:
			return -1, "Must provide an operation."
		case 1:
			return 0, ""
		}
		return -1, "Must provide operation name if query contains multiple operations."
	}
	for i := range doc.OperationDefinitions {
		if doc.OperationDefinitionNameString(i) == name {
			return i, ""
		}
	}
	return -1, fmt.Sprintf("Unknown operation named \"%s\".", name)
}

// executeOperation is the spec's ExecuteQuery/ExecuteMutation.
func (e *execution) executeOperation(op ast.OperationDefinition) *Result {
	root := e.schema.index.rootType(op.OperationType)
	if root == nil {
		return &Result{Errors: []Error{{Message: fmt.Sprintf("Schema is not configured to execute %s operation.", op.OperationType)}}}
	}
	fields := e.collectFields(root, op.SelectionSet, nil, map[string]*collectedField{}, map[string]bool{})
	data, thrown := e.executeFields(root, nil, e.newPlan(root, fields, 0), nil, op.OperationType == ast.OperationTypeMutation)
	res := &Result{Executed: true, Errors: e.sortedErrors()}
	if !thrown {
		res.Data = data
	}
	return res
}

// Subscribe runs an operation over a stream. For a subscription it calls
// the field's subscribe resolver and executes the field's selection on every
// event (graphql-js subscribe/mapSourceToResponse); each Result carries its
// own errors. A query or mutation yields its one result. The immediate
// Result is non-nil when the operation failed before streaming (parse,
// validation, variables, or the subscribe resolver's error); the stream is
// then nil.
func (s *Schema) Subscribe(ctx context.Context, req Request) (<-chan *Result, *Result) {
	e, op, res := s.prepare(ctx, req)
	if res != nil {
		return nil, res
	}
	if op.OperationType != ast.OperationTypeSubscription {
		out := make(chan *Result, 1)
		out <- e.executeOperation(op)
		close(out)
		return out, nil
	}
	root := e.schema.index.rootType(ast.OperationTypeSubscription)
	if root == nil {
		return nil, &Result{Errors: []Error{{Message: "Schema is not configured to execute subscription operation."}}}
	}
	fields := e.collectFields(root, op.SelectionSet, nil, map[string]*collectedField{}, map[string]bool{})
	if len(fields) == 0 {
		return nil, &Result{Errors: []Error{{Message: "no subscription fields found"}}}
	}
	cf := fields[0]
	path := (*pathNode)(nil).field(cf.key, 0)
	fd := root.field(cf.name)
	if fd == nil {
		return nil, &Result{Errors: []Error{{Message: fmt.Sprintf("The subscription field \"%s\" is not defined.", cf.name)}}}
	}
	src, err := s.subscribeField(e, root, fd, cf, path)
	if err != nil {
		e.fieldError(err, cf.nodes, path)
		return nil, &Result{Errors: e.sortedErrors()}
	}
	out := make(chan *Result)
	go func() {
		defer close(out)
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-src:
				if !ok {
					return
				}
				r := s.executeEvent(e, root, fd, cf, path, ev)
				select {
				case out <- r:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, nil
}

func (s *Schema) subscribeField(e *execution, root *typeDef, fd *fieldDef, cf *collectedField, path *pathNode) (src <-chan interface{}, err error) {
	fn, ok := s.resolvers.GetSubscriptionResolver(cf.name)
	if !ok {
		return nil, fmt.Errorf("Subscription field \"%s\" has no resolver.", cf.name)
	}
	args, err := s.index.argumentValues(e.doc, fd.args, e.doc.Fields[cf.nodes[0]].Arguments.Refs, e.vars)
	if err != nil {
		return nil, err
	}
	defer func() {
		if r := recover(); r != nil {
			src, err = nil, panicError(r)
		}
	}()
	src, err = fn(ResolveParams{
		Args:    args,
		Context: e.ctx,
		Info: ResolveInfo{
			FieldName:      cf.name,
			Path:           path.slice(),
			ParentType:     root.name,
			ReturnType:     fd.typ.String(),
			VariableValues: e.vars,
		},
	})
	if err == nil && src == nil {
		err = fmt.Errorf("Subscription field must return Async Iterable. Received: null.")
	}
	return src, err
}

// executeEvent completes one event as the subscription field's value.
func (s *Schema) executeEvent(base *execution, root *typeDef, fd *fieldDef, cf *collectedField, path *pathNode, ev interface{}) *Result {
	e := s.newExecution(base.ctx, base.doc, base.opRef, base.vars)
	value, thrown := e.completeValue(fd.typ, root, fd, cf, path, ev)
	res := &Result{Executed: true}
	if thrown && !fd.typ.nonNull {
		value, thrown = nil, false
	}
	if !thrown {
		data := NewOrderedMap(1)
		data.Set(cf.key, value)
		res.Data = data
	}
	res.Errors = e.sortedErrors()
	return res
}

// ExecuteSubscription executes a subscription and returns a channel of each
// event's data (an *OrderedMap). Errors of individual events are dropped;
// use Subscribe to receive them.
func (s *Schema) ExecuteSubscription(ctx context.Context, query string, variables map[string]interface{}, operationName string) (<-chan interface{}, error) {
	stream, immediate := s.Subscribe(ctx, Request{Query: query, Variables: variables, OperationName: operationName})
	if immediate != nil {
		if len(immediate.Errors) > 0 {
			return nil, errors.New(immediate.Errors[0].Message)
		}
		return nil, errors.New("subscription failed")
	}
	out := make(chan interface{})
	go func() {
		defer close(out)
		for r := range stream {
			var v interface{}
			if r.Data != nil {
				v = r.Data
			}
			select {
			case out <- v:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

// Result represents the result of a GraphQL operation
// Re-exported from internal/types for public API
type Result = types.Result

// Error represents a GraphQL error
// Re-exported from internal/types for public API
type Error = types.Error

// ExtendedError lets a resolver error carry GraphQL error extensions, such as
// a machine-readable `code` clients use to decide whether to refresh a token.
type ExtendedError interface {
	error
	Extensions() map[string]interface{}
}

func isNilValue(v interface{}) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		return rv.IsNil()
	}
	return false
}
