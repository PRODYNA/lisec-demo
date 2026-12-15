package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeOrderEvent(t *testing.T) {
	for _, tt := range []struct {
		payload string
		valid   bool
	}{
		{cloudEventFixture("order", "order", "created", "123"), true},
		{cloudEventFixture("order", "order", "updated", "123"), true},
		{cloudEventFixture("order", "order", "deleted", "123"), true},
		{cloudEventFixture("product", "order", "created", "123"), false},
		{cloudEventFixture("order", "order", "unknown", "123"), false},
		{cloudEventFixture("order", "order", "created", ""), false},
		{`{"id":"123","entityType":"order","eventType":"created"}`, false},
		{`{"id":"123","entityType":"product","eventType":"created"}`, false},
		{`{"entityType":"order","eventType":"created"}`, false},
		{`{"id":"123","entityType":"order","eventType":"unknown"}`, false},
		{`{`, false},
	} {
		_, err := decodeOrderEvent([]byte(tt.payload))
		if (err == nil) != tt.valid {
			t.Errorf("decode %s: %v", tt.payload, err)
		}
	}
}

func TestFetchOrder(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if !strings.Contains(request.Query, "deleted") || strings.Contains(request.Query, "amount") {
			t.Errorf("unexpected request: %+v", request)
		}
		_, _ = w.Write([]byte(`{"data":{"order":{"id":"123","email":"a@example.com","productId":"SKU","deleted":true}}}`))
	}))
	defer server.Close()
	t.Setenv("ORDER_API_URL", server.URL)
	order, err := fetchOrder(context.Background(), "123")
	if err != nil || order.Email != "a@example.com" || order.ProductID != "SKU" || !order.Deleted {
		t.Fatalf("unexpected order: %+v, %v", order, err)
	}
	if _, err := fetchOrder(context.Background(), "wrong"); err == nil {
		t.Fatal("expected mismatch error")
	}
}
