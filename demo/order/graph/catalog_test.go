package graph

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAvailableProductsOnlyDefinedPrices(t *testing.T) {
	products := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"products":[{"productId":"undefined","name":"Hidden"},{"productId":"paid","name":"Paid"},{"productId":"free","name":"Free"},{"productId":"missing","name":"Missing"}]}}`))
	}))
	defer products.Close()
	pricing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"prices":[{"productnumber":"undefined","price":100,"defined":false},{"productnumber":"paid","price":12.345,"defined":true},{"productnumber":"free","price":0,"defined":true}]}}`))
	}))
	defer pricing.Close()
	t.Setenv("PRODUCT_API_URL", products.URL)
	t.Setenv("PRICING_API_URL", pricing.URL)
	got, err := loadAvailableProducts(context.Background())
	if err != nil || len(got) != 2 || got[0].ProductID != "paid" || got[0].Price != 12.345 || got[1].ProductID != "free" || got[1].Price != 0 {
		t.Fatalf("unexpected catalog: %+v, %v", got, err)
	}
}

func TestAvailableProductsReportsSourceFailures(t *testing.T) {
	for _, body := range []string{`{"errors":[{"message":"offline"}]}`, `{"data":null}`, `{`} {
		t.Run(body, func(t *testing.T) {
			products := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"data":{"products":[]}}`))
			}))
			defer products.Close()
			pricing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer pricing.Close()
			t.Setenv("PRODUCT_API_URL", products.URL)
			t.Setenv("PRICING_API_URL", pricing.URL)
			if _, err := loadAvailableProducts(context.Background()); err == nil || !strings.Contains(err.Error(), "load pricing") {
				t.Fatalf("expected pricing error, got %v", err)
			}
		})
	}
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer source.Close()
	t.Setenv("PRODUCT_API_URL", source.URL)
	if _, err := loadAvailableProducts(context.Background()); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("expected product HTTP error, got %v", err)
	}
}
