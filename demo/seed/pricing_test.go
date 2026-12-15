package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSeedPricesWaitsForProjectionAndResumes(t *testing.T) {
	products := []product{{ProductID: "one"}, {ProductID: "two"}, {ProductID: "three"}, {ProductID: "four"}, {ProductID: "five"}}
	prices := []price{
		{ID: "p1", Productnumber: "one"}, {ID: "p2", Productnumber: "two"},
		{ID: "p3", Productnumber: "three"}, {ID: "p4", Productnumber: "four"},
		{ID: "p5", Productnumber: "five"},
	}
	lists, updates := 0, 0
	loseResponse := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string `json:"query"`
			Variables struct {
				ID    string  `json:"id"`
				Price float64 `json:"price"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		var data any
		if strings.Contains(request.Query, "updatePrice") {
			updates++
			for i := range prices {
				if prices[i].ID == request.Variables.ID {
					prices[i].Price, prices[i].Defined = request.Variables.Price, true
					data = map[string]any{"updatePrice": prices[i]}
				}
			}
			if loseResponse {
				loseResponse = false
				http.Error(w, "response lost after commit", http.StatusServiceUnavailable)
				return
			}
		} else {
			lists++
			if lists == 1 {
				data = map[string]any{"prices": []price{}}
			} else {
				data = map[string]any{"prices": prices}
			}
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	a := api{pricing: server.URL, client: server.Client()}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := a.seedPrices(ctx, products); err == nil {
		t.Fatal("expected lost mutation response to fail seed")
	}
	if err := a.seedPrices(ctx, products); err != nil {
		t.Fatal(err)
	}
	if err := a.seedPrices(ctx, products); err != nil {
		t.Fatal(err)
	}
	if lists < 4 || updates != 2 {
		t.Fatalf("must wait for projection and never repeat committed mutations: lists=%d updates=%d", lists, updates)
	}
	for i, p := range prices {
		if p.Defined != (i < 2) {
			t.Errorf("price %d: defined=%v", i, p.Defined)
		}
		if i < 2 && p.Price != float64((i+1)*10)+0.99 {
			t.Errorf("price %d: unexpected value %v", i, p.Price)
		}
	}
}

func TestSeedPricesFailure(t *testing.T) {
	for _, tt := range []struct {
		name, list, update, expected string
	}{
		{"API error", `{"errors":[{"message":"offline"}]}`, "", "list seed prices"},
		{"conflict", `{"data":{"prices":[{"id":"p","productnumber":"one","defined":true,"price":999}]}}`, "", "conflicts"},
		{"missing ID", `{"data":{"prices":[{"productnumber":"one","defined":false}]}}`, "", "no ID"},
		{"missing mutation", `{"data":{"prices":[{"id":"p","productnumber":"one","defined":false}]}}`, `{"data":{"updatePrice":null}}`, "no record"},
		{"wrong mutation", `{"data":{"prices":[{"id":"p","productnumber":"one","defined":false}]}}`, `{"data":{"updatePrice":{"id":"other","productnumber":"one","defined":true,"price":10.99}}}`, "unexpected"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Query string `json:"query"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				body := tt.list
				if strings.Contains(request.Query, "updatePrice") {
					if tt.update == "" {
						t.Error("must not mutate existing or invalid price")
					}
					body = tt.update
				}
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			a := api{pricing: server.URL, client: server.Client()}
			err := a.seedPrices(context.Background(), []product{{ProductID: "one"}, {ProductID: "two"}})
			if err == nil || !strings.Contains(err.Error(), tt.expected) {
				t.Fatalf("expected %q, got %v", tt.expected, err)
			}
		})
	}
}

func TestSeedPricesProjectionWaitRespectsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"prices":[]}}`))
		cancel()
	}))
	defer server.Close()
	a := api{pricing: server.URL, client: server.Client()}
	if err := a.seedPrices(ctx, []product{{ProductID: "one"}, {ProductID: "two"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled wait, got %v", err)
	}
}

func TestSeedWaitReadyIncludesPricing(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"data":{"__typename":"Query"}}`))
	}))
	defer server.Close()
	a := api{customer: server.URL, product: server.URL, order: server.URL, pricing: server.URL, client: server.Client()}
	if err := a.waitReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 4 {
		t.Fatalf("expected all four APIs checked, got %d", calls)
	}
}
