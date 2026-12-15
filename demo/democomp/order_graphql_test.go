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

func TestOrderGraphQLWebSocketSubscription(t *testing.T) {
	events := &graph.OrderEvents{}
	server := handler.NewDefaultServer(graph.NewExecutableSchema(graph.Config{Resolvers: &graph.Resolver{OrderEvents: events}}))
	httpServer := httptest.NewServer(telemetry.Handler(graphQLHandler(server, http.NotFoundHandler())))
	defer httpServer.Close()
	dialer := websocket.Dialer{Subprotocols: []string{"graphql-transport-ws"}}
	conn, _, err := dialer.Dial("ws"+strings.TrimPrefix(httpServer.URL, "http")+"/graphql", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.WriteJSON(map[string]interface{}{"type": "connection_init"}); err != nil {
		t.Fatal(err)
	}
	var response map[string]json.RawMessage
	if err := conn.ReadJSON(&response); err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteJSON(map[string]interface{}{
		"id": "1", "type": "subscribe",
		"payload": map[string]string{"query": `subscription { orderChanged { id originId productOriginId deleted } }`},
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
				events.Publish(&model.Order{ID: "local", OriginID: "source", CustomerID: "customer", ProductOriginID: "SKU"})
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
	if string(response["type"]) != `"next"` || !bytes.Contains(response["payload"], []byte(`"id":"local","originId":"source","productOriginId":"SKU","deleted":false`)) {
		t.Fatalf("unexpected subscription result: %s", response["payload"])
	}
}
