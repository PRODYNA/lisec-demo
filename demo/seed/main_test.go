package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSeedTrigger(t *testing.T) {
	for _, tt := range []struct {
		name, method, site, message string
		runErr                      error
		status                      int
		called                      bool
	}{
		{"GET", http.MethodGet, "", "", nil, http.StatusMethodNotAllowed, false},
		{"cross-origin", http.MethodPost, "cross-site", "Cross-origin seed requests", nil, http.StatusForbidden, false},
		{"success", http.MethodPost, "same-origin", "Demo data seeded.", nil, http.StatusOK, true},
		{"sibling host", http.MethodPost, "same-site", "Demo data seeded.", nil, http.StatusOK, true},
		{"existing data", http.MethodPost, "", "Nothing was changed.", errSourceNotEmpty, http.StatusOK, true},
		{"concurrent trigger", http.MethodPost, "", "already in progress", errSeedInProgress, http.StatusConflict, true},
		{"failure", http.MethodPost, "", "Seeding failed.", errors.New("internal details"), http.StatusInternalServerError, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := routes(func(ctx context.Context) error {
				called = true
				if _, ok := ctx.Deadline(); !ok {
					t.Error("seed context has no deadline")
				}
				return tt.runErr
			}, "/seed/api")
			req := httptest.NewRequest(tt.method, "/seed/api", nil)
			if tt.site != "" {
				req.Header.Set("Sec-Fetch-Site", tt.site)
			}
			req.Header.Set("Origin", "https://democomp.demo.example.com")
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if allowed := resp.Header().Get("Access-Control-Allow-Origin"); (tt.site == "same-site") != (allowed != "") {
				t.Errorf("Access-Control-Allow-Origin %q for Sec-Fetch-Site %q", allowed, tt.site)
			}
			if credentials := resp.Header().Get("Access-Control-Allow-Credentials"); (tt.site == "same-site") != (credentials == "true") {
				t.Errorf("Access-Control-Allow-Credentials %q for Sec-Fetch-Site %q", credentials, tt.site)
			}
			if resp.Code != tt.status || called != tt.called || !strings.Contains(resp.Body.String(), tt.message) || strings.Contains(resp.Body.String(), "internal details") {
				t.Fatalf("status=%d called=%t body=%q", resp.Code, called, resp.Body.String())
			}
		})
	}
}

func TestNewPlan(t *testing.T) {
	p, err := newPlan()
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Customers) != 5 || len(p.Products) != 5 || len(p.Orders) != 10 {
		t.Fatalf("unexpected plan sizes: %+v", p)
	}
	customers, products, pairs := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, c := range p.Customers {
		customers[c.Email] = true
	}
	for _, p := range p.Products {
		products[p.ProductID] = true
	}
	for _, o := range p.Orders {
		key := o.Email + "/" + o.ProductID
		if !customers[o.Email] || !products[o.ProductID] || pairs[key] || o.Amount < 1 || o.Amount > 5 {
			t.Fatalf("invalid order: %+v", o)
		}
		pairs[key] = true
	}
	if len(customers) != 5 || len(products) != 5 {
		t.Fatal("duplicate customers or products")
	}
}

func TestSeedResumesAfterMutationFailure(t *testing.T) {
	var customers []customer
	var products []product
	var orders []order
	var prices []price
	fail := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string          `json:"query"`
			Variables json.RawMessage `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		var data any
		switch {
		case strings.Contains(request.Query, "createCustomer"):
			var c customer
			_ = json.Unmarshal(request.Variables, &c)
			customers = append(customers, c)
			data = map[string]any{"createCustomer": c}
		case strings.Contains(request.Query, "createProduct"):
			var p product
			_ = json.Unmarshal(request.Variables, &p)
			products = append(products, p)
			prices = append(prices, price{ID: p.ProductID + "-price", Productnumber: p.ProductID})
			data = map[string]any{"createProduct": p}
		case strings.Contains(request.Query, "updatePrice"):
			var input struct {
				ID    string  `json:"id"`
				Price float64 `json:"price"`
			}
			if err := json.Unmarshal(request.Variables, &input); err != nil {
				t.Error(err)
			}
			for i := range prices {
				if prices[i].ID == input.ID {
					prices[i].Price, prices[i].Defined = input.Price, true
					data = map[string]any{"updatePrice": prices[i]}
				}
			}
		case strings.Contains(request.Query, "createOrder"):
			var o order
			_ = json.Unmarshal(request.Variables, &o)
			orders = append(orders, o)
			if fail {
				fail = false
				http.Error(w, "response lost", http.StatusServiceUnavailable)
				return
			}
			data = map[string]any{"createOrder": o}
		case strings.Contains(request.Query, "customers"):
			data = map[string]any{"customers": customers}
		case strings.Contains(request.Query, "products"):
			data = map[string]any{"products": products}
		case strings.Contains(request.Query, "orders"):
			data = map[string]any{"orders": orders}
		case strings.Contains(request.Query, "prices"):
			data = map[string]any{"prices": prices}
		default:
			http.Error(w, "unexpected query", http.StatusBadRequest)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	p, err := newPlan()
	if err != nil {
		t.Fatal(err)
	}
	a := api{customer: server.URL, product: server.URL, order: server.URL, pricing: server.URL, client: server.Client()}
	if err := a.seed(context.Background(), p, source{}); err == nil {
		t.Fatal("expected failure after committed order")
	}
	listed, err := a.source(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if listed.empty() {
		t.Fatal("the first run's records are not listed")
	}
	if err := a.seed(context.Background(), p, listed); err != nil {
		t.Fatal(err)
	}
	if len(customers) != 5 || len(products) != 5 || len(orders) != 10 {
		t.Fatal(fmt.Sprintf("resume duplicated or missed records: %d %d %d", len(customers), len(products), len(orders)))
	}
	for i, price := range prices {
		if price.Defined != (i < 2) {
			t.Errorf("product %d: defined=%v, expected only first two prices defined", i, price.Defined)
		}
	}
}
