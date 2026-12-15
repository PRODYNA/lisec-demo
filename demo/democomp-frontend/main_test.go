package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRenderHistory(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if !strings.Contains(request.Query, "orders { originId productOriginId deleted product { originId } }") || strings.Contains(request.Query, "customerId") {
			t.Errorf("unexpected DemoComp query: %s", request.Query)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"currentCustomers":[{"id":"123","originIds":["origin-1","origin-3"],"email":"<script>alert(1)</script>","deleted":false,"orders":[{"originId":"order-source","product":{"originId":"source-a"},"productOriginId":"SKU-1","deleted":false},{"originId":"deleted-order","product":null,"productOriginId":"SKU-1","deleted":true}]},{"id":"456","originIds":["origin-2"],"email":"deleted@example.com","deleted":true,"orders":[]}],"products":[{"id":"a","originId":"source-a","productId":"SKU-1","deleted":false},{"id":"b","originId":"source-b","productId":"SKU-2","deleted":true}]}}`))
	}))
	defer api.Close()
	customerAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if request.Variables["item0"] != "origin-1" || request.Variables["item1"] != "origin-3" || request.Variables["item2"] != "origin-2" || !strings.Contains(request.Query, "name email phone updatedAt deleted") {
			t.Errorf("unexpected customer query: %+v", request)
		}
		_, _ = w.Write([]byte(`{"data":{"item0":{"id":"origin-1","name":"<Alice>","email":"alice@example.com","phone":"123","updatedAt":"2026-01-01","deleted":false},"item1":{"id":"origin-3","name":"Bob","email":"bob@example.com","phone":"456","updatedAt":"2026-01-02","deleted":true},"item2":{"id":"origin-2","name":"Carol","email":"carol@example.com","phone":"789","updatedAt":"2026-01-03","deleted":true}}}`))
	}))
	defer customerAPI.Close()
	orderAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"item0":{"id":"order-source","productId":"SKU-1","amount":7},"item1":{"id":"deleted-order","productId":"SKU-1","amount":5}}}`))
	}))
	defer orderAPI.Close()
	productAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"item0":{"id":"source-a","productId":"SKU-1","name":"<Widget>","deleted":false}}}`))
	}))
	defer productAPI.Close()
	recorder := httptest.NewRecorder()
	render(context.Background(), recorder, api.URL, customerAPI.URL, orderAPI.URL, productAPI.URL, "/custom")
	body := recorder.Body.String()
	for _, expected := range []string{
		`&lt;script&gt;alert(1)&lt;/script&gt;`,
		`new URL("/custom" + "/api/graphql", window.location.href)`,
		`subscription { customerHistoryChanged { id } }`,
		`graphql-ws@5.16.2/+esm`,
		`id="history-panel"`,
		`id="seed-demo">Seed demo data</button>`,
		`id="seed-status" role="status"`,
		`fetch("\/seed/api", { method: "POST", credentials: "include" })`,
		`<h2>Customers</h2>`,
		`deleted@example.com`,
		`origin-1`,
		`origin-2`,
		`origin-3`,
		`class="source-value customer-value"`,
		`Name: &lt;Alice&gt;`,
		`Email: alice@example.com`,
		`Phone: 123`,
		`Updated: 2026-01-01`,
		`Name: Bob`,
		`Name: Carol`,
		`(deleted)`,
		`order-source`,
		`class="source-value order-value">Quantity: 7`,
		`class="source-value product-value">Product: &lt;Widget&gt;`,
		`<h2>Products</h2>`,
		`class="identifier entity-status entity-active">123 <span>(active)</span>`,
		`class="identifier entity-status entity-deleted">456 <span>(deleted)</span>`,
		`class="identifier entity-status entity-active">Order order-source <span>(active)</span>`,
		`class="identifier entity-status entity-deleted">Order deleted-order <span>(deleted)</span>`,
		`class="entity-status entity-active">SKU-1 <span>(active)</span>`,
		`class="entity-status entity-deleted">SKU-2 <span>(deleted)</span>`,
		`SKU-1`,
		`SKU-2`,
		`subscription { productChanged { id } }`,
		`subscription { orderChanged { id } }`,
		`hx-get="/custom/history/123"`,
		`hx-get="/custom/history/456"`,
		`/assets/demo.css`,
		`DemoComp service architecture`, `DemoComp frontend`, `DemoComp backend`,
		`Customer service`, `Product service`, `Order service`, `Frontend: GraphQL source details`,
		`PostgreSQL: democomp schema`, `customer: id UUID PK`, `customer_origin: origin_id UUID PK`,
		`customer_history: id BIGSERIAL PK`, `product: id UUID PK`, `order: id UUID PK`,
		`Pricing service`, `Backend: GraphQL pricing status`, `Defined status only`,
		`price: source_id UUID PK, productnumber TEXT UNIQUE`, `defined BOOLEAN DEFAULT FALSE`,
		`price.productnumber = product.product_id`, `Product.priceDefined`, `productChanged`,
		`The frontend does not call the pricing API.`,
		`ASB topics: customer, product, pricing, order, democomp`, `event_outbox: sequence BIGSERIAL PK`, `CloudEvents 1.0`, `"type": "com.democomp.product.updated.v1"`, `"source": "urn:democomp:democomp"`, `"traceparent": "00-..."`,
		`"data": {"id": "&lt;record UUID&gt;"}`, `Publish DemoComp events`,
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("missing %q", expected)
		}
	}
	if strings.Contains(body, "<script>alert(1)</script>") {
		t.Fatal("customer email was not escaped")
	}
	if strings.Contains(body, "order-local") || strings.Contains(body, "quantity 3") {
		t.Fatal("order overview contains internal ID or projected quantity")
	}
	if strings.Contains(body, "<h2>Deleted customers</h2>") || strings.Contains(body, "<h2>Deleted products</h2>") || strings.Count(body, "<h2>Customers</h2>") != 1 || strings.Count(body, "<h2>Products</h2>") != 1 {
		t.Fatal("customer or product lists are not combined")
	}
}

func TestRenderHistoryAPIError(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer api.Close()
	recorder := httptest.NewRecorder()
	render(context.Background(), recorder, api.URL, api.URL, api.URL, api.URL, "/democomp")
	if !strings.Contains(recorder.Body.String(), "Customers, orders and products could not be loaded") {
		t.Fatal("missing API error")
	}
}

func TestProductsWithoutCustomers(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"currentCustomers":[],"products":[{"id":"a","productId":"SKU-1","deleted":false}]}}`))
	}))
	defer api.Close()
	recorder := httptest.NewRecorder()
	render(context.Background(), recorder, api.URL, api.URL, api.URL, api.URL, "/democomp")
	if !strings.Contains(recorder.Body.String(), "SKU-1") {
		t.Fatal("product missing when customer list is empty")
	}
}

func TestCustomerHistoryRoute(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}
		if request.Variables["id"] != "123" || !strings.Contains(request.Query, "customerHistory(customerId:$id)") {
			t.Errorf("unexpected query: %+v", request)
		}
		_, _ = w.Write([]byte(`{"data":{"customerHistory":[{"email":"<script>alert(1)</script>","operation":"updated"},{"email":"original@example.com","operation":"created"}]}}`))
	}))
	defer api.Close()
	recorder := httptest.NewRecorder()
	routes(api.URL, api.URL, api.URL, api.URL, "/custom").ServeHTTP(recorder, httptest.NewRequest("GET", "/custom/history/123", nil))
	body := recorder.Body.String()
	for _, expected := range []string{"original@example.com", "updated", "created", "&lt;script&gt;alert(1)&lt;/script&gt;"} {
		if !strings.Contains(body, expected) {
			t.Errorf("missing %q in %s", expected, body)
		}
	}
}

func TestCustomerHistoryRouteError(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer api.Close()
	recorder := httptest.NewRecorder()
	routes(api.URL, api.URL, api.URL, api.URL, "/custom").ServeHTTP(recorder, httptest.NewRequest("GET", "/custom/history/123", nil))
	if !strings.Contains(recorder.Body.String(), "History could not be loaded") {
		t.Fatal("missing history error")
	}
}
