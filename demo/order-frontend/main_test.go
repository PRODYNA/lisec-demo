package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestOrderFormAndCreate(t *testing.T) {
	orderAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string                 `json:"query"`
			Variables map[string]interface{} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if strings.Contains(request.Query, "availableProducts") {
			_, _ = w.Write([]byte(`{"data":{"availableProducts":[{"productId":"SKU-1","name":"<Widget>","price":12.345}]}}`))
			return
		}
		if strings.Contains(request.Query, "createOrder") {
			if request.Variables["productId"] != "SKU-1" || request.Variables["amount"] != float64(3) || request.Variables["email"] != "a@example.com" {
				t.Errorf("unexpected mutation variables: %+v", request.Variables)
			}
			_, _ = w.Write([]byte(`{"data":{"createOrder":{"id":"order-1"}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"orders":[{"id":"order-1","email":"a@example.com","productId":"SKU-1","amount":3}]}}`))
	}))
	defer orderAPI.Close()
	handler := routes(orderAPI.URL, "/custom")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest("GET", "/custom", nil))
	for _, expected := range []string{`value="SKU-1"`, `&lt;Widget&gt;`, `12.345`, `a@example.com`, `order-1`} {
		if !strings.Contains(recorder.Body.String(), expected) {
			t.Errorf("missing %q", expected)
		}
		for _, expected := range []string{
			`<svg viewBox="0 0 1000 560" role="img"`, `Order service architecture`,
			`Order frontend`, `Order backend`, `Product service`, `Pricing service`, `GraphQL: products`,
			`GraphQL: availableProducts`, `Prices and defined status`,
			`M 325 235 V 205 H 125 V 155`, `M 420 235 V 155`,
			`defined=true`, `not stored order snapshots`,
			`PostgreSQL: order schema`, `"order"."order"`, `id          UUID PRIMARY KEY`,
			`email       TEXT NOT NULL`, `product_id  TEXT NOT NULL`, `amount      INTEGER NOT NULL`,
			`CHECK (amount &gt; 0)`, `deleted     BOOLEAN NOT NULL`, `Service Bus topic: order`,
			`CloudEvents 1.0`, `"type": "com.democomp.order.created.v1"`, `"source": "urn:democomp:order"`, `"data": {"id": "&lt;order UUID&gt;"}`, `"traceparent": "00-..."`,
			`<code>created</code>`, `<code>updated</code>`, `<code>deleted</code>`,
		} {
			if !strings.Contains(recorder.Body.String(), expected) {
				t.Errorf("missing architecture diagram detail %q", expected)
			}
		}
		if got := strings.Count(recorder.Body.String(), `class="product-source" name="productId"`); got != 2 {
			t.Errorf("expected both product selectors to use the product theme, got %d", got)
		}
	}
	form := url.Values{"email": {"a@example.com"}, "productId": {"SKU-1"}, "amount": {"3"}}
	req := httptest.NewRequest("POST", "/custom/create", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if strings.Contains(recorder.Body.String(), "operation failed") {
		t.Fatalf("create failed: %s", recorder.Body.String())
	}
}

func TestProductFailureAndInvalidQuantity(t *testing.T) {
	orderAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if strings.Contains(request.Query, "createOrder") {
			t.Error("invalid order was submitted")
		}
		if strings.Contains(request.Query, "availableProducts") {
			_, _ = w.Write([]byte(`{"errors":[{"message":"pricing unavailable"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"orders":[]}}`))
	}))
	defer orderAPI.Close()
	form := url.Values{"email": {"a@example.com"}, "productId": {"SKU"}, "amount": {"0"}}
	req := httptest.NewRequest("POST", "/order/create", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	routes(orderAPI.URL, "/order").ServeHTTP(recorder, req)
	for _, expected := range []string{"Products could not be loaded", "order operation failed"} {
		if !strings.Contains(recorder.Body.String(), expected) {
			t.Errorf("missing %q", expected)
		}
	}
}
