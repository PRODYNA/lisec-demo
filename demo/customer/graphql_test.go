package main

import (
	"bytes"
	"demo/customer/graph"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/99designs/gqlgen/graphql/handler"
)

func TestSchemaIntrospection(t *testing.T) {
	server := handler.NewDefaultServer(graph.NewExecutableSchema(graph.Config{Resolvers: &graph.Resolver{}}))
	request := httptest.NewRequest("POST", "/graphql", bytes.NewBufferString(`{"query":"{ __schema { queryType { name } mutationType { name } } __type(name: \"Customer\") { fields { name } } }"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	var result struct {
		Data struct {
			Schema struct {
				QueryType    struct{ Name string } `json:"queryType"`
				MutationType struct{ Name string } `json:"mutationType"`
			} `json:"__schema"`
			Type struct{ Fields []struct{ Name string } } `json:"__type"`
		} `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Errors) != 0 || result.Data.Schema.QueryType.Name != "Query" || result.Data.Schema.MutationType.Name != "Mutation" || len(result.Data.Type.Fields) != 6 {
		t.Fatalf("unexpected introspection response: %s", response.Body.String())
	}
}

func TestRejectsUnknownFields(t *testing.T) {
	server := handler.NewDefaultServer(graph.NewExecutableSchema(graph.Config{Resolvers: &graph.Resolver{}}))
	request := httptest.NewRequest("POST", "/graphql", bytes.NewBufferString(`{"query":"{ nonexistent }"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	var result struct {
		Errors []json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Errors) == 0 {
		t.Fatalf("unknown field accepted: %s", response.Body.String())
	}
}
