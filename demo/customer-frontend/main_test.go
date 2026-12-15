package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestRenderCustomers(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"customers":[{"id":"123","name":"<script>alert(1)</script>","email":"a@example.com","phone":"123"}]}}`))
	}))
	defer api.Close()
	recorder := httptest.NewRecorder()
	render(context.Background(), recorder, api.URL, "/custom", nil)
	body := recorder.Body.String()
	for _, expected := range []string{
		`&lt;script&gt;alert(1)&lt;/script&gt;`,
		`hx-post="/custom/create"`,
		`hx-post="/custom/delete/123"`,
		`hx-post="/custom/update/123"`,
		`value="&lt;script&gt;alert(1)&lt;/script&gt;"`,
		`/assets/demo.css`,
		`<svg viewBox="0 0 1000 480" role="img"`,
		`Customer service architecture`, `Customer frontend`, `Customer backend`, `GraphQL`,
		`PostgreSQL: customer schema`, `customer.customer`, `id          UUID PRIMARY KEY`,
		`name        TEXT NOT NULL`, `email       TEXT NOT NULL`, `phone       TEXT NOT NULL`,
		`updated_at  TIMESTAMPTZ NOT NULL`, `deleted     BOOLEAN NOT NULL`, `Service Bus topic: customer`,
		`CloudEvents 1.0`, `"type": "com.democomp.customer.created.v1"`, `"source": "urn:democomp:customer"`, `"data": {"id": "&lt;customer UUID&gt;"}`, `"traceparent": "00-..."`,
		`<code>created</code>`, `<code>updated</code>`, `<code>deleted</code>`,
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("missing %q", expected)
		}
	}
	if strings.Contains(body, "<script>alert(1)</script>") {
		t.Fatal("customer name was not escaped")
	}
}

func TestUpdateCustomer(t *testing.T) {
	var got map[string]interface{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string                 `json:"query"`
			Variables map[string]interface{} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(request.Query, "updateCustomer") {
			got = request.Variables
			_, _ = w.Write([]byte(`{"data":{"updateCustomer":{"id":"123"}}}`))
		} else {
			_, _ = w.Write([]byte(`{"data":{"customers":[]}}`))
		}
	}))
	defer api.Close()
	form := url.Values{"name": {"Edited"}, "email": {"new@example.com"}, "phone": {"456"}}
	req := httptest.NewRequest(http.MethodPost, "/custom/update/123", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	routes(api.URL, "/custom").ServeHTTP(recorder, req)
	want := map[string]interface{}{"id": "123", "name": "Edited", "email": "new@example.com", "phone": "456"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("update variables = %#v, want %#v", got, want)
	}
	if strings.Contains(recorder.Body.String(), "customer operation failed") {
		t.Fatal("successful update reported an error")
	}
}

func TestUpdateCustomerFailurePreservesInput(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if strings.Contains(request.Query, "updateCustomer") {
			_, _ = w.Write([]byte(`{"errors":[{"message":"update failed"}]}`))
		} else {
			_, _ = w.Write([]byte(`{"data":{"customers":[{"id":"123","name":"Original","email":"a@example.com","phone":"123"}]}}`))
		}
	}))
	defer api.Close()
	form := url.Values{"name": {"Attempted"}, "email": {"new@example.com"}, "phone": {"456"}}
	req := httptest.NewRequest(http.MethodPost, "/custom/update/123", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	routes(api.URL, "/custom").ServeHTTP(recorder, req)
	for _, expected := range []string{"The customer operation failed", `value="Attempted"`, `class="customer-edit" open`} {
		if !strings.Contains(recorder.Body.String(), expected) {
			t.Errorf("missing %q", expected)
		}
	}
}

func TestRenderCustomerAPIError(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer api.Close()
	recorder := httptest.NewRecorder()
	render(context.Background(), recorder, api.URL, "/customer", nil)
	if !strings.Contains(recorder.Body.String(), "Customers could not be loaded") {
		t.Fatal("missing API error")
	}
}
