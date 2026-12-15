package main

import (
	"context"
	"demo/democomp/graph/model"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func testPriceProjection(t *testing.T, ctx context.Context, server http.Handler) {
	t.Helper()
	request := func() string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query":"{products{productId priceDefined}}"} `)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		server.ServeHTTP(resp, req)
		if strings.Contains(resp.Body.String(), `"errors"`) {
			t.Fatalf("priceDefined query failed: %s", resp.Body.String())
		}
		return resp.Body.String()
	}
	if strings.Contains(request(), `"priceDefined":true`) {
		t.Fatal("products must start with undefined prices")
	}
	p := &priceData{ID: "00000000-0000-0000-0000-000000000051", Productnumber: "SKU", Defined: true}
	products, err := storePrice(ctx, p, 1)
	if err != nil || len(products) != 2 || !strings.Contains(request(), `"priceDefined":true`) {
		t.Fatalf("defined state did not reach matching products: %+v, %v", products, err)
	}
	p.Defined = false
	for _, sequence := range []uint64{1, 0} {
		products, err := storePrice(ctx, p, sequence)
		if err != nil || len(products) != 0 || !strings.Contains(request(), `"priceDefined":true`) {
			t.Fatalf("replay overwrote state: %+v, %v", products, err)
		}
	}
	p.ID, p.Productnumber, p.Defined = "00000000-0000-0000-0000-000000000052", "NOT-YET", true
	if _, err := storePrice(ctx, p, 2); err != nil {
		t.Fatalf("pricing arriving before product must be retained: %v", err)
	}
	var defined bool
	if err := db.QueryRow(ctx, `SELECT defined FROM democomp.price WHERE productnumber='NOT-YET'`).Scan(&defined); err != nil || !defined {
		t.Fatalf("out-of-order pricing was lost: %v, %v", defined, err)
	}
	product := &model.Product{ID: "00000000-0000-0000-0000-000000000053", ProductID: "NOT-YET"}
	if changed, err := storeProduct(ctx, product, 5); err != nil || !changed {
		t.Fatalf("product arriving after price failed: %v, %v", changed, err)
	}
	if !strings.Contains(request(), `"productId":"NOT-YET","priceDefined":true`) {
		t.Fatal("late product did not pick up its existing defined status")
	}
}

func TestDecodePricingEvent(t *testing.T) {
	for _, test := range []struct {
		source, entity, operation string
		valid                     bool
	}{
		{"pricing", "price", "created", true},
		{"pricing", "price", "updated", true},
		{"product", "price", "created", false},
		{"pricing", "product", "created", false},
		{"pricing", "price", "unknown", false},
	} {
		_, err := decodeChangeEvent([]byte(cloudEventFixture(test.source, test.entity, test.operation, "p")), "pricing", "price")
		if (err == nil) != test.valid {
			t.Errorf("%+v: %v", test, err)
		}
	}
}

func TestFetchPriceOnlyRequestsDefinedState(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if strings.Contains(request.Query, " price ") || !strings.Contains(request.Query, "productnumber defined") || request.Variables["id"] != "p" {
			t.Errorf("unexpected pricing request: %+v", request)
		}
		_, _ = w.Write([]byte(`{"data":{"price":{"id":"p","productnumber":"SKU","defined":true}}}`))
	}))
	defer api.Close()
	t.Setenv("PRICING_API_URL", api.URL)
	p, err := fetchPrice(context.Background(), "p")
	if err != nil || !p.Defined || p.Productnumber != "SKU" {
		t.Fatalf("unexpected price: %+v, %v", p, err)
	}
}

func TestFetchPriceFailures(t *testing.T) {
	for _, body := range []string{`{"data":{"price":null}}`, `{"data":{"price":{"id":"other","productnumber":"SKU","defined":true}}}`, `{"errors":[{"message":"offline"}]}`, `{`} {
		t.Run(body, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer api.Close()
			t.Setenv("PRICING_API_URL", api.URL)
			if _, err := fetchPrice(context.Background(), "p"); err == nil {
				t.Fatal("expected source error")
			}
		})
	}
}
