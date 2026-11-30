package types

import (
	"context"
)

// FieldResolveFn is a function that resolves a field value
type FieldResolveFn func(p ResolveParams) (interface{}, error)

// SubscriptionResolveFn is a function that resolves a subscription field
// It returns a channel that emits values over time
type SubscriptionResolveFn func(p ResolveParams) (<-chan interface{}, error)

// EntityResolveFn is a function that resolves an entity from its representation
// Used for GraphQL Federation __resolveReference
type EntityResolveFn func(p ResolveParams, representation map[string]interface{}) (interface{}, error)

// ResolveParams contains all the information for resolving a field
type ResolveParams struct {
	Source  interface{}
	Args    map[string]interface{}
	Context context.Context
	Info    ResolveInfo
}

// ResolveInfo contains metadata about the field being resolved
type ResolveInfo struct {
	FieldName string
	// Path is the response path of the field: response keys (aliases) and
	// list indexes, as graphql-js's info.path gives them.
	Path       []interface{}
	ParentType string
	// ReturnType is the field's type as SDL prints it, e.g. "[Item!]!".
	ReturnType string
	// SelectionSet is unused by the executor (kept for API compatibility).
	SelectionSet interface{}
	// VariableValues are the operation's coerced variables.
	VariableValues map[string]interface{}
}

// Request is one GraphQL request.
type Request struct {
	Query         string
	OperationName string
	Variables     map[string]interface{}
	// Prevalidated says the host already validated the document against
	// the same schema and coerced Variables (graphql-js getVariableValues),
	// so Rocket executes without validating or coercing again.
	Prevalidated bool
}

// ModuleResolvers is the interface that all module resolvers must implement
// This provides a clean, modular approach to organizing resolvers
type ModuleResolvers interface {
	QueryResolvers() map[string]FieldResolveFn
	MutationResolvers() map[string]FieldResolveFn
	SubscriptionResolvers() map[string]SubscriptionResolveFn
	TypeResolvers() map[string]map[string]FieldResolveFn
	EntityResolvers() map[string]EntityResolveFn // Federation entity resolvers
}
