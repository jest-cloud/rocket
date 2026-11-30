package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/jest-cloud/rocket/internal/jsjson"
	"github.com/jest-cloud/rocket/internal/types"
)

// Schema is the interface that the handler needs
// This avoids importing rocket package to prevent cycles
type Schema interface {
	Execute(ctx context.Context, query string, variables map[string]interface{}, operationName string) *types.Result
	GetContextBuilder() func(r *http.Request) context.Context
}

// Request represents a GraphQL HTTP request
type Request struct {
	Query         string                 `json:"query"`
	Variables     map[string]interface{} `json:"variables"`
	OperationName string                 `json:"operationName"`
}

func writeErrors(w http.ResponseWriter, status int, message string) {
	b, _ := jsjson.MarshalJS(map[string]interface{}{
		"errors": []interface{}{map[string]interface{}{"message": message}},
	})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

// Handler creates an HTTP handler for GraphQL requests
// Works with both net/http and Gin (via gin.WrapH)
func Handler(schema Schema) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Recover from panics to prevent empty responses
		defer func() {
			if err := recover(); err != nil {
				writeErrors(w, http.StatusInternalServerError, fmt.Sprintf("Internal server error: %v", err))
			}
		}()

		// Only allow POST and GET
		if r.Method != http.MethodPost && r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		var req Request

		// Handle POST requests
		if r.Method == http.MethodPost {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeErrors(w, http.StatusBadRequest, fmt.Sprintf("Failed to parse request: %v", err))
				return
			}
		}

		// Handle GET requests (for playground)
		if r.Method == http.MethodGet {
			req.Query = r.URL.Query().Get("query")
			req.OperationName = r.URL.Query().Get("operationName")
			if raw := r.URL.Query().Get("variables"); raw != "" {
				if err := json.Unmarshal([]byte(raw), &req.Variables); err != nil {
					writeErrors(w, http.StatusBadRequest, fmt.Sprintf("Failed to parse variables: %v", err))
					return
				}
			}
		}

		// Build context using ContextBuilder if provided, otherwise use request context
		ctx := r.Context()
		if contextBuilder := schema.GetContextBuilder(); contextBuilder != nil {
			ctx = contextBuilder(r)
		}

		// Execute the query/mutation
		result := schema.Execute(ctx, req.Query, req.Variables, req.OperationName)

		// Send response
		b, err := result.MarshalJSON()
		if err != nil {
			writeErrors(w, http.StatusInternalServerError, fmt.Sprintf("Failed to encode response: %v", err))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(append(b, '\n'))
	}
}
