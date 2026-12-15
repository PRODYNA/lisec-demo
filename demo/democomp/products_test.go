package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeProductEvent(t *testing.T) {
	for _, test := range []struct {
		data  string
		valid bool
	}{
		{cloudEventFixture("product", "product", "created", "123"), true},
		{cloudEventFixture("product", "product", "deleted", "123"), true},
		{cloudEventFixture("customer", "product", "created", "123"), false},
		{cloudEventFixture("product", "product", "unknown", "123"), false},
		{cloudEventFixture("product", "product", "created", ""), false},
		{`{"id":"123","entityType":"product","eventType":"created"}`, false},
		{`{"id":"123","entityType":"customer","eventType":"created"}`, false},
		{`{"entityType":"product","eventType":"created"}`, false},
		{`{"id":"123","entityType":"product","eventType":"unknown"}`, false},
		{`{`, false},
	} {
		_, err := decodeProductEvent([]byte(test.data))
		if (err == nil) != test.valid {
			t.Errorf("decode %s: %v", test.data, err)
		}
	}
}

func TestFetchProductOnlyRequestsIdentifier(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if strings.Contains(request.Query, "name") || request.Variables["id"] != "123" {
			t.Errorf("unexpected product request: %+v", request)
		}
		_, _ = w.Write([]byte(`{"data":{"product":{"id":"123","productId":"SKU-1","deleted":false}}}`))
	}))
	defer server.Close()
	t.Setenv("PRODUCT_API_URL", server.URL)
	product, err := fetchProduct(context.Background(), "123")
	if err != nil || product.ProductID != "SKU-1" || product.Deleted {
		t.Fatalf("unexpected product: %+v, %v", product, err)
	}
}

func TestFetchProductAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	t.Setenv("PRODUCT_API_URL", server.URL)
	if _, err := fetchProduct(context.Background(), "123"); err == nil {
		t.Fatal("expected API error")
	}
}
