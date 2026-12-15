package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func cloudEventFixture(source, entity, operation, id string) string {
	return fmt.Sprintf(`{"specversion":"1.0","id":"event-123","source":"urn:democomp:%s","type":"com.democomp.%s.%s.v1","subject":"%s/%s","time":"2026-11-22T12:00:00Z","datacontenttype":"application/json","data":{"id":"%s"}}`, source, entity, operation, entity, id, id)
}

func TestDecodeCustomerEvent(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
		bad  bool
	}{
		{"new", cloudEventFixture("customer", "customer", "deleted", "123"), "deleted", false},
		{"proprietary", `{"eventType":"deleted","entityType":"customer","id":"123"}`, "", true},
		{"legacy", `{"operation":"created","id":"123","customer":{"name":"Old"}}`, "", true},
		{"missing id", `{"eventType":"created","entityType":"customer"}`, "", true},
		{"wrong entity", `{"eventType":"created","entityType":"other","id":"123"}`, "", true},
		{"wrong event", `{"eventType":"ignored","entityType":"customer","id":"123"}`, "", true},
		{"malformed", `{`, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			event, err := decodeCustomerEvent([]byte(tt.data))
			if (err != nil) != tt.bad || (!tt.bad && event.EventType != tt.want) {
				t.Fatalf("got %+v, error %v", event, err)
			}
		})
	}
}

func TestCloudEventContract(t *testing.T) {
	for _, field := range []string{"specversion", "id", "source", "type", "subject", "time", "datacontenttype", "data"} {
		t.Run(field, func(t *testing.T) {
			var fields map[string]interface{}
			if err := json.Unmarshal([]byte(cloudEventFixture("customer", "customer", "created", "123")), &fields); err != nil {
				t.Fatal(err)
			}
			fields[field] = "invalid"
			if field == "id" {
				fields[field] = ""
			}
			data, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := decodeCustomerEvent(data); err == nil {
				t.Fatalf("accepted invalid %s: %s", field, data)
			}
			delete(fields, field)
			data, err = json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := decodeCustomerEvent(data); err == nil {
				t.Fatalf("accepted missing %s: %s", field, data)
			}
		})
	}
}

func TestFetchCustomer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Variables["id"] != "123" {
			t.Errorf("unexpected request: %+v, %v", request, err)
		}
		if strings.Contains(request.Query, "name") || strings.Contains(request.Query, "phone") || !strings.Contains(request.Query, "email") {
			t.Errorf("unexpected customer fields: %s", request.Query)
		}
		_, _ = w.Write([]byte(`{"data":{"customer":{"email":"a@example.com"}}}`))
	}))
	defer server.Close()
	t.Setenv("CUSTOMER_API_URL", server.URL)
	customer, err := fetchCustomer(context.Background(), "123")
	if err != nil || customer.Email != "a@example.com" {
		t.Fatalf("unexpected customer: %+v, %v", customer, err)
	}
}
