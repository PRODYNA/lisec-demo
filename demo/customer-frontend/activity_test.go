package main

import (
	"context"
	"demo/customer-frontend/internal/telemetry"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestRequestActivities(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	oldClient := client
	otel.SetTracerProvider(provider)
	client = &http.Client{Transport: telemetry.Transport()}
	t.Cleanup(func() {
		client = oldClient
		otel.SetTracerProvider(previous)
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	fail := false
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if fail {
			w.Write([]byte(`{"errors":[{"message":"private backend failure"}]}`))
			return
		}
		w.Write([]byte(`{"data":{"customers":[],"updateCustomer":{"id":"123"}}}`))
	}))
	defer api.Close()
	handler := telemetry.Handler(routes(api.URL, "/custom"))
	for _, test := range []struct {
		path, method, name, control string
		fail                        bool
	}{
		{"/custom", http.MethodGet, "View customers", "", false},
		{"/custom/create", http.MethodPost, "Create customer", "Add customer", false},
		{"/custom/update/123", http.MethodPost, "Update customer", "Save changes", false},
		{"/custom/delete/123", http.MethodPost, "Delete customer", "Delete", false},
		{"/custom/create", http.MethodPost, "Create customer", "Add customer", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fail = test.fail
			before := len(recorder.Ended())
			form := url.Values{"name": {"private-name"}, "email": {"private@example.com"}, "phone": {"private-phone"}}
			req := httptest.NewRequest(test.method, test.path, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			handler.ServeHTTP(httptest.NewRecorder(), req)
			spans := recorder.Ended()[before:]
			server := spans[len(spans)-1]
			if server.Name() != test.name {
				t.Fatalf("span name %q, want %q", server.Name(), test.name)
			}
			attrs := map[string]string{}
			for _, attr := range server.Attributes() {
				attrs[string(attr.Key)] = attr.Value.Emit()
				if strings.Contains(attr.Value.Emit(), "private") {
					t.Errorf("form or error content leaked: %v", attr)
				}
			}
			if attrs["app.ui.control"] != test.control || attrs["app.entity.type"] != "customer" {
				t.Errorf("missing activity attributes: %v", attrs)
			}
			if (server.Status().Code == codes.Error) != test.fail {
				t.Errorf("activity error status = %+v", server.Status())
			}
			if len(server.Events()) == 0 {
				t.Error("missing activity event")
			}
			for _, child := range spans[:len(spans)-1] {
				if child.Parent().SpanID() != server.SpanContext().SpanID() {
					t.Errorf("outgoing request is not a child of the activity: %s", child.Name())
				}
			}
		})
	}
}
