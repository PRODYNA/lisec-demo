package main

import (
	"bytes"
	"demo/product/graph"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/99designs/gqlgen/graphql/handler"
)

func TestProductIntrospection(t *testing.T) {
	server := handler.NewDefaultServer(graph.NewExecutableSchema(graph.Config{Resolvers: &graph.Resolver{}}))
	req := httptest.NewRequest("POST", "/graphql", bytes.NewBufferString(`{"query":"{ __type(name:\"Product\") { fields { name } } }"}`))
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
	if len(result.Errors) != 0 || len(result.Data.Type.Fields) != 4 {
		t.Fatalf("unexpected introspection: %s", resp.Body.String())
	}
}
