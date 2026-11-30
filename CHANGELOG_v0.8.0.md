# Rocket v0.8.0

Upstreams the fork that Fiddle's Go services ran as `rocket-local` (fiddle-mono
`apps/backend-notification/rocket-local`) from February to November 2026. Nine
production Go services (backend-fulfillment, -template, -account, -reporting,
-integration, -integration-accounting, -emailer, -apps, -notification) ran this
code before it was released here.

## Breaking changes

- New spec-compliant executor (`executor.go`, `values.go`, `serialize.go`,
  `schemaindex.go`, `introspection.go`, `federation.go`) replaces
  `internal/execution`, `internal/datasource` and `internal/federation`.
- `ModuleResolvers` gains `EntityResolvers() map[string]EntityResolveFn`
  (Apollo Federation `_entities`). Return `nil` if you don't use federation.
- `proof-of-concept/` is removed.

## Executor

- A graphql-js 16 style executor on graphql-go-tools' parser and validator:
  operation selection, CollectFields with aliases, fragments and
  `@skip`/`@include`, serial mutations, CompleteValue with non-null bubbling,
  lists, abstract types, leaf serializers with graphql-js messages, per-field
  errors with `path` and `locations` in response order, `__typename` only when
  selected, and introspection.
- Federation: `@apollo/subgraph` `_entities` semantics with per-type entity
  resolvers.
- Subscriptions run each event through the same execution path.
- JSON output matches `JSON.stringify` for numbers and strings
  (`internal/jsjson`), so Go services can replace Node ones byte for byte.
- Performance: selections that reach no resolver run inline, the last
  concurrent field or list item runs on the calling goroutine, and the
  per-execution plan cache is read without a lock.

## WebSocket

- `graphql-transport-ws`: no crash on a closed connection; auth failures answer
  `UNAUTHENTICATED` so clients refresh expired tokens.

## Examples

- `examples/context` and `examples/subscriptions` build against the new
  interface.
