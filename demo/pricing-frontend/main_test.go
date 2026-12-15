package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestPricesShowProductNamesAndSave(t *testing.T) {
	updates := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string                 `json:"query"`
			Variables map[string]interface{} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if strings.Contains(request.Query, "updatePrice") {
			updates++
			if request.Variables["id"] != "price-1" || request.Variables["price"] != float64(0) {
				t.Errorf("unexpected variables: %+v", request.Variables)
			}
			_, _ = w.Write([]byte(`{"data":{"updatePrice":{"id":"price-1","defined":true}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"prices":[{"id":"price-1","productnumber":"SKU","price":0,"defined":false}]}}`))
	}))
	defer api.Close()
	names := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if !strings.Contains(request.Query, "productId name") {
			t.Errorf("names must be queried from product API: %s", request.Query)
		}
		_, _ = w.Write([]byte(`{"data":{"products":[{"productId":"unrelated","name":"Wrong name"},{"productId":"SKU","name":"<Widget>"}]}}`))
	}))
	defer names.Close()
	h := routes(api.URL, names.URL, "/custom")
	response := httptest.NewRecorder()
	h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/custom", nil))
	for _, text := range []string{"SKU", "&lt;Widget&gt;", "Not defined", `value=""`, `/custom/update/price-1`} {
		if !strings.Contains(response.Body.String(), text) {
			t.Errorf("missing %q: %s", text, response.Body.String())
		}
	}
	if strings.Contains(response.Body.String(), "Wrong name") {
		t.Fatal("joined product names by position instead of number")
	}
	for _, text := range []string{
		`Pricing service architecture`, `Pricing frontend`, `Pricing backend`, `Product service`,
		`GraphQL: product names`, `GraphQL: prices / save`, `GraphQL: product by ID`,
		`M 120 120 V 35 H 445 V 80`, `M 120 208 V 365 H 340`,
		`Service Bus topic: product`, `subscription pricing on topic product`, `Service Bus topic: pricing`,
		`PostgreSQL: pricing schema`, `price: id UUID PK, productnumber TEXT UNIQUE`,
		`price DOUBLE PRECISION DEFAULT 0`, `defined BOOLEAN DEFAULT FALSE`,
		`product: id UUID PK`, `stream_sequence BIGINT`, `event_outbox: sequence BIGSERIAL PK`,
		`price_id UUID FK`, `trace_context JSONB`, `defined=true`,
		`"type": "com.democomp.price.updated.v1"`, `"source": "urn:democomp:pricing"`,
		`"data": {"id": "&lt;price UUID&gt;"}`, `democomp-pricing`,
		`not a cross-service database foreign key`,
	} {
		if !strings.Contains(response.Body.String(), text) {
			t.Errorf("missing pricing architecture detail %q", text)
		}
	}
	form := url.Values{"price": {"0"}}
	req := httptest.NewRequest(http.MethodPost, "/custom/update/price-1", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response = httptest.NewRecorder()
	h.ServeHTTP(response, req)
	if updates != 1 || strings.Contains(response.Body.String(), "could not be saved") {
		t.Fatalf("zero price was not saved: %s", response.Body.String())
	}
}

func TestInvalidPricesAndProductFailure(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if strings.Contains(request.Query, "updatePrice") {
			t.Error("invalid price reached mutation")
		}
		_, _ = w.Write([]byte(`{"data":{"prices":[{"id":"p","productnumber":"SKU","price":1.25,"defined":true}]}}`))
	}))
	defer api.Close()
	names := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "offline", http.StatusServiceUnavailable)
	}))
	defer names.Close()
	for _, value := range []string{"", "NaN", "+Inf", "abc", "1e999"} {
		t.Run(value, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/pricing/update/p", strings.NewReader(url.Values{"price": {value}}.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			response := httptest.NewRecorder()
			routes(api.URL, names.URL, "/pricing").ServeHTTP(response, req)
			for _, text := range []string{"could not be saved", "Product names could not be loaded", "Product name unavailable", "SKU", `value="1.25"`} {
				if !strings.Contains(response.Body.String(), text) {
					t.Errorf("missing %q: %s", text, response.Body.String())
				}
			}
		})
	}
}
