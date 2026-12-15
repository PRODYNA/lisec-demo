package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCustomerSourceUnavailable(t *testing.T) {
	for _, response := range []string{
		`{"data":{"item0":null}}`,
		`{"data":{"item0":{"id":"wrong"}}}`,
	} {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(response))
		}))
		customers := []customer{{OriginIDs: []string{"source"}}}
		err := enrichCustomers(context.Background(), api.URL, customers)
		api.Close()
		if err == nil || len(customers[0].SourceCustomers) != 1 || !customers[0].SourceCustomers[0].Unavailable || customers[0].SourceCustomers[0].ID != "source" {
			t.Fatalf("missing source not surfaced: %+v, %v", customers, err)
		}
	}
}

func TestCustomerServiceErrorAndNoOrigins(t *testing.T) {
	calls := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer api.Close()
	customers := []customer{{}, {OriginIDs: []string{"source"}}}
	if err := enrichCustomers(context.Background(), api.URL, customers[:1]); err != nil || calls != 0 {
		t.Fatalf("unexpected request for email-only customer: %v, %d calls", err, calls)
	}
	if err := enrichCustomers(context.Background(), api.URL, customers); err == nil || !customers[1].SourceCustomers[0].Unavailable {
		t.Fatalf("service failure not surfaced: %v", err)
	}
}

func TestRenderCustomerServiceError(t *testing.T) {
	projection := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"currentCustomers":[{"id":"local","originIds":["source"],"email":"x@example.com","deleted":false}],"products":[],"orders":[]}}`))
	}))
	defer projection.Close()
	unavailable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer unavailable.Close()
	recorder := httptest.NewRecorder()
	render(context.Background(), recorder, projection.URL, unavailable.URL, unavailable.URL, unavailable.URL, "/democomp")
	if body := recorder.Body.String(); !strings.Contains(body, "Some customer details could not be loaded") || !strings.Contains(body, "source</span><br>Unavailable") {
		t.Fatalf("missing failure message: %s", body)
	}
}
