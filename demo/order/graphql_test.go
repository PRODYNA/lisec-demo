package main

import (
	"bytes"
	"demo/order/graph"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/99designs/gqlgen/graphql/handler"
)

func TestOrderSchemaAndValidation(t *testing.T) {
	server := handler.NewDefaultServer(graph.NewExecutableSchema(graph.Config{Resolvers: &graph.Resolver{}}))
	for _, tt := range []struct {
		name       string
		body       string
		wantErrors bool
	}{
		{"introspection", `{"query":"{ __type(name:\"Order\") { fields { name } } }"}`, false},
		{"zero amount", `{"query":"mutation { createOrder(email:\"a@example.com\",productId:\"SKU\",amount:0) { id } }"}`, true},
		{"empty email", `{"query":"mutation { createOrder(email:\" \",productId:\"SKU\",amount:1) { id } }"}`, true},
		{"negative update", `{"query":"mutation { updateOrder(id:\"1\",amount:-1) { id } }"}`, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/graphql", bytes.NewBufferString(tt.body))
			req.Header.Set("Content-Type", "application/json")
			resp := httptest.NewRecorder()
			server.ServeHTTP(resp, req)
			var result struct {
				Data struct {
					Type struct {
						Fields []struct{ Name string }
					} `json:"__type"`
				} `json:"data"`
				Errors []json.RawMessage `json:"errors"`
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if (len(result.Errors) > 0) != tt.wantErrors || (!tt.wantErrors && len(result.Data.Type.Fields) != 5) {
				t.Fatalf("unexpected result: %s", resp.Body.String())
			}
		})
	}
}
