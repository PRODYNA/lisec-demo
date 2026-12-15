package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEnrichOrders(t *testing.T) {
	orderCalls, productCalls := 0, 0
	orderAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		orderCalls++
		var request struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if request.Variables["item0"] != "origin-1" || request.Variables["item1"] != "origin-2" || !strings.Contains(request.Query, "amount") {
			t.Errorf("unexpected order query: %+v", request)
		}
		_, _ = w.Write([]byte(`{"data":{"item0":{"id":"origin-1","productId":"SKU","amount":4},"item1":{"id":"origin-2","productId":"changed","amount":5}}}`))
	}))
	defer orderAPI.Close()
	productAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		productCalls++
		_, _ = w.Write([]byte(`{"data":{"item0":{"id":"product-source","productId":"SKU","name":"Gadget","deleted":false}}}`))
	}))
	defer productAPI.Close()
	orders := []order{
		{OriginID: "origin-1", Product: &product{OriginID: "product-source"}, ProductOriginID: "SKU"},
		{OriginID: "origin-2", Product: &product{OriginID: "product-source"}, ProductOriginID: "SKU"},
	}

	if err := enrichOrders(context.Background(), orderAPI.URL, productAPI.URL, orders); err != nil {
		t.Fatal(err)
	}
	if orderCalls != 1 || productCalls != 1 || *orders[0].Amount != 4 || orders[0].ProductName != "Gadget" || *orders[1].Amount != 5 || orders[1].ProductName != "Unresolved product" {
		t.Fatalf("unexpected enrichment: %+v (calls %d/%d)", orders, orderCalls, productCalls)
	}
}

func TestEnrichOrdersStaleProduct(t *testing.T) {
	orderAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"item0":{"id":"origin","productId":"SKU","amount":2}}}`))
	}))
	defer orderAPI.Close()
	for _, response := range []string{
		`{"data":{"item0":{"id":"source","productId":"changed","name":"Gadget","deleted":false}}}`,
		`{"data":{"item0":{"id":"source","productId":"SKU","name":"Gadget","deleted":true}}}`,
	} {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(response))
		}))
		orders := []order{{OriginID: "origin", Product: &product{OriginID: "source"}, ProductOriginID: "SKU"}}
		err := enrichOrders(context.Background(), orderAPI.URL, api.URL, orders)
		api.Close()
		if err != nil || orders[0].ProductName != "Unresolved product" {
			t.Fatalf("stale product was shown: %+v, %v", orders, err)
		}
	}
}

func TestEnrichOrdersUnavailable(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer api.Close()
	orders := []order{{OriginID: "source"}}
	if err := enrichOrders(context.Background(), api.URL, api.URL, orders); err == nil || orders[0].Amount != nil || orders[0].ProductName != "Unavailable" {
		t.Fatalf("source failure was not surfaced: %+v, %v", orders, err)
	}
}
