// Package rocket provides developer-friendly GraphQL patterns for Go
// Bringing a modern, DX-focused approach to GraphQL development in Golang
package rocket

import (
	"context"
	httphandler "net/http"

	"github.com/jest-cloud/rocket/internal/compiler"
	"github.com/jest-cloud/rocket/internal/jsjson"
	"github.com/jest-cloud/rocket/internal/registry"
	"github.com/jest-cloud/rocket/internal/types"
)

// ResolveParams contains all the information for resolving a field
// Re-exported from internal/types for public API
type ResolveParams = types.ResolveParams

// ResolveInfo contains metadata about the field being resolved
// Re-exported from internal/types for public API
type ResolveInfo = types.ResolveInfo

// FieldResolveFn is a function that resolves a field value
// Re-exported from internal/types for public API
type FieldResolveFn = types.FieldResolveFn

// SubscriptionResolveFn is a function that resolves a subscription field
// It returns a channel that emits values over time
// Re-exported from internal/types for public API
type SubscriptionResolveFn = types.SubscriptionResolveFn

// EntityResolveFn is a function that resolves an entity from its representation
// Used for GraphQL Federation __resolveReference
// Re-exported from internal/types for public API
type EntityResolveFn = types.EntityResolveFn

// ModuleResolvers is the interface that all module resolvers must implement
// Re-exported from internal/types for public API
type ModuleResolvers = types.ModuleResolvers

// Request is one GraphQL request (query, operation name, variables).
type Request = types.Request

// Location is a source location of a field node in an error.
type Location = types.Location

// OrderedMap is a JSON object in insertion order; executed data is made of
// them.
type OrderedMap = jsjson.OrderedMap

// NewOrderedMap returns an empty OrderedMap with room for n keys.
var NewOrderedMap = jsjson.NewOrderedMap

// KeyedObject is an ordered object from the host's value model; the default
// resolver reads its fields and the writer keeps its key order.
type KeyedObject = jsjson.KeyedObject

// MarshalJS encodes a value as JSON.stringify would: no HTML escaping, raw
// U+2028/U+2029, JS number text, ordered objects.
var MarshalJS = jsjson.MarshalJS

// QuoteJS is JSON.stringify for a string.
var QuoteJS = jsjson.QuoteJS

// FormatJSNumber is Number.prototype.toString.
var FormatJSNumber = jsjson.FormatJSNumber

// Config holds configuration for building a GraphQL schema
type Config struct {
	SchemaPath       string                                       // Path to the compiled schema.graphql file
	SchemaSDL        string                                       // The schema itself; used when SchemaPath is empty
	EnablePlayground bool                                         // Enable GraphQL playground (default: false)
	ContextBuilder   func(r *httphandler.Request) context.Context // Optional: Build custom context per-request (Apollo-style pattern)
	Federation       FederationConfig                             // Federation configuration

	// Scalars overrides how a scalar serializes output values, by scalar
	// name, built-ins included (SerializeInt and the rest are graphql-js's
	// rules over Go values; a host can wrap them). A custom scalar without
	// an entry serializes as itself (graphql-js's default).
	Scalars map[string]ScalarSerializeFn

	// ResolveType names the object type of a value in an abstract (union or
	// interface) position. Returning "" falls back to the value's
	// `__typename` key, then to the Go struct's type name.
	ResolveType func(value interface{}, abstractType string) string

	// DefaultFieldResolver resolves fields without a registered resolver.
	// nil uses Rocket's: map key, KeyedObject key, then struct field (json
	// or bson tag, or the PascalCase name) or method.
	DefaultFieldResolver FieldResolveFn

	// DefaultResolverSourceOnly says DefaultFieldResolver reads only Source,
	// Context, Info.FieldName and Info.ParentType (as Rocket's own does), and
	// Args only of fields that define arguments. Default-resolved fields then
	// skip building Info.Path, Info.ReturnType, Info.VariableValues and an
	// empty Args map, which otherwise cost an allocation or more per field.
	DefaultResolverSourceOnly bool

	// IsNull reports host values that mean null besides Go nils (a JS
	// `undefined` in a JS-value port).
	IsNull func(value interface{}) bool

	// PanicStack appends the stack to the error of a resolver that panics.
	PanicStack bool
}

// FederationConfig holds federation-specific configuration
type FederationConfig struct {
	Enabled     bool   // Enable GraphQL Federation support
	ServiceName string // Optional: Name of this subgraph (for debugging/tracing)
}

// Config defaults
const (
	DefaultPreserveOrder = true
)

// ResolverRegistry holds all resolvers stitched together
// Re-exported from internal/registry for public API
type ResolverRegistry = registry.ResolverRegistry

// NewResolverRegistry creates a new registry by merging module resolvers
// Re-exported from internal/registry for public API
var NewResolverRegistry = registry.NewResolverRegistry

// SchemaCompiler compiles multiple .graphql files into a single schema
// Re-exported from internal/compiler for public API
type SchemaCompiler = compiler.SchemaCompiler

// NewSchemaCompiler creates a new schema compiler
// Re-exported from internal/compiler for public API
var NewSchemaCompiler = compiler.NewSchemaCompiler
