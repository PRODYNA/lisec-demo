package main

import (
	"bytes"
	"demo/democomp/graph"
	"demo/democomp/graph/model"
	"demo/democomp/internal/telemetry"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/gorilla/websocket"
)

func TestSchemaIntrospection(t *testing.T) {
	server := handler.NewDefaultServer(graph.NewExecutableSchema(graph.Config{Resolvers: &graph.Resolver{}}))
	request := httptest.NewRequest("POST", "/graphql", bytes.NewBufferString(`{"query":"{ __schema { queryType { name } } __type(name: \"CustomerHistory\") { fields { name } } }"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	var result struct {
		Data struct {
			Schema struct {
				QueryType struct{ Name string } `json:"queryType"`
			} `json:"__schema"`
			Type struct{ Fields []struct{ Name string } } `json:"__type"`
		} `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Errors) != 0 || result.Data.Schema.QueryType.Name != "Query" || len(result.Data.Type.Fields) != 7 {
		t.Fatalf("unexpected introspection response: %s", response.Body.String())
	}
}

func TestOrderForeignKeysAreNotGraphQLFields(t *testing.T) {
	server := handler.NewDefaultServer(graph.NewExecutableSchema(graph.Config{Resolvers: &graph.Resolver{}}))
	for _, field := range []string{"customerId", "productId", "amount"} {
		payload, err := json.Marshal(map[string]string{"query": "{ orders { " + field + " } }"})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(payload))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		var result struct {
			Errors []json.RawMessage `json:"errors"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || len(result.Errors) == 0 {
			t.Fatalf("field %s unexpectedly accepted: %s (%v)", field, response.Body.String(), err)
		}
	}
}

func TestGraphQLWebSocketSubscription(t *testing.T) {
	events := &graph.HistoryEvents{}
	server := handler.NewDefaultServer(graph.NewExecutableSchema(graph.Config{Resolvers: &graph.Resolver{Events: events}}))
	httpServer := httptest.NewServer(telemetry.Handler(graphQLHandler(server, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("playground"))
	}))))
	defer httpServer.Close()

	dialer := websocket.Dialer{Subprotocols: []string{"graphql-transport-ws"}}
	conn, _, err := dialer.Dial("ws"+strings.TrimPrefix(httpServer.URL, "http")+"/graphql", nil)
	if err != nil {
		t.Fatal(err)
	}

	defer conn.Close()
	if conn.Subprotocol() != "graphql-transport-ws" {
		t.Fatalf("unexpected subprotocol %q", conn.Subprotocol())
	}
	if err := conn.WriteJSON(map[string]interface{}{"type": "connection_init"}); err != nil {
		t.Fatal(err)
	}
	var response map[string]json.RawMessage
	if err := conn.ReadJSON(&response); err != nil {
		t.Fatal(err)
	}
	if string(response["type"]) != `"connection_ack"` {
		t.Fatalf("unexpected handshake: %s", response["type"])
	}
	if err := conn.WriteJSON(map[string]interface{}{
		"id": "1", "type": "subscribe",
		"payload": map[string]string{"query": `subscription { customerHistoryChanged { id customerId originId email operation } }`},
	}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				events.Publish(&model.CustomerHistory{ID: "42", CustomerID: "local", OriginID: "source", Email: "a@example.com", Operation: "updated"})
			case <-done:
				return
			}
		}
	}()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := conn.ReadJSON(&response); err != nil {
		t.Fatal(err)
	}
	if string(response["type"]) != `"next"` || !bytes.Contains(response["payload"], []byte(`"id":"42","customerId":"local","originId":"source","email":"a@example.com","operation":"updated"`)) {
		t.Fatalf("unexpected subscription result: %s", response["payload"])
	}
}
