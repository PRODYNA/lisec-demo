package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestProductEditAndEscaping(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(request.Query, "updateProduct") {
			if request.Variables["id"] != "123" || request.Variables["productId"] != "SKU-2" || request.Variables["name"] != "Updated" {
				t.Errorf("unexpected variables: %+v", request.Variables)
			}
			_, _ = w.Write([]byte(`{"data":{"updateProduct":{"id":"123"}}}`))
		} else {
			_, _ = w.Write([]byte(`{"data":{"products":[{"id":"123","productId":"SKU-2","name":"<script>alert(1)</script>"}]}}`))
		}
	}))
	defer api.Close()
	form := url.Values{"productId": {"SKU-2"}, "name": {"Updated"}}
	req := httptest.NewRequest("POST", "/custom/update/123", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp := httptest.NewRecorder()
	routes(api.URL, "/custom").ServeHTTP(resp, req)
	if !strings.Contains(resp.Body.String(), "&lt;script&gt;alert(1)&lt;/script&gt;") || strings.Contains(resp.Body.String(), "<script>alert(1)</script>") {
		t.Fatalf("unsafe or missing product name: %s", resp.Body.String())
	}
	for _, expected := range []string{
		`<svg viewBox="0 0 1000 410" role="img"`,
		`Product frontend`, `Product backend`, `GraphQL`, `PostgreSQL: product schema`,
		`product.product`, `id          UUID PRIMARY KEY`, `product_id  TEXT NOT NULL`,
		`name        TEXT NOT NULL`, `deleted     BOOLEAN NOT NULL`, `Service Bus topic: product`,
		`CloudEvents 1.0`, `"type": "com.democomp.product.created.v1"`, `"source": "urn:democomp:product"`, `"data": {"id": "&lt;product UUID&gt;"}`, `"traceparent": "00-..."`,
		`<code>created</code>`, `<code>updated</code>`, `<code>deleted</code>`,
	} {
		if !strings.Contains(resp.Body.String(), expected) {
			t.Errorf("missing architecture diagram detail %q", expected)
		}
	}
}

func TestProductAPIError(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer api.Close()
	resp := httptest.NewRecorder()
	routes(api.URL, "/product").ServeHTTP(resp, httptest.NewRequest("GET", "/product", nil))
	if !strings.Contains(resp.Body.String(), "Products could not be loaded") {
		t.Fatal("missing API error")
	}
}
