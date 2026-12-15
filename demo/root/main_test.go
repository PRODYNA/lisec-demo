package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestLandingOpenObserve(t *testing.T) {
	response := httptest.NewRecorder()
	landingHandler()(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d", response.Code)
	}
	for _, expected := range []string{
		`href="/observability"`, "Automatic demo login",
	} {
		if !strings.Contains(response.Body.String(), expected) {
			t.Errorf("landing page missing %q", expected)
		}
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Error("landing page must not be cached")
	}
	notFound := httptest.NewRecorder()
	landingHandler()(notFound, httptest.NewRequest(http.MethodGet, "/missing", nil))
	if notFound.Code != http.StatusNotFound {
		t.Errorf("unknown path status = %d", notFound.Code)
	}
}

func TestArchitectureOverviews(t *testing.T) {
	for _, expected := range []string{
		`id="system-overview-title"`, `id="graphql-overview-title"`,
		`id="journey-overview-title"`, `id="data-overview-title"`,
		"Azure Service Bus", "DemoComp service", "customer_origin", "customer_history",
		"Pricing frontend", "Pricing service", "Edit prices and look up product names",
		"Fetch changed products after consuming events", "Pricing also consumes product events",
		"Logical link by product number", "no monetary value",
		"event_outbox", "optional product FK", "no foreign key", "GraphQL",
	} {
		if !strings.Contains(page, expected) {
			t.Errorf("architecture overview missing %q", expected)
		}
	}
	if strings.Contains(page, "mermaid") {
		t.Error("landing page should not depend on Mermaid")
	}
	if strings.Contains(page, "Pricing frontend / service") {
		t.Error("pricing frontend and backend must have separate dependency rows")
	}
}

func TestApplicationColors(t *testing.T) {
	for _, app := range []string{"customer", "product", "pricing", "order", "democomp", "messages"} {
		source, err := os.ReadFile("../" + app + "-frontend/main.go")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(source), `<body data-app="`+app+`">`) ||
			!strings.Contains(style, `body[data-app="`+app+`"]`) {
			t.Errorf("%s is missing its application theme", app)
		}
		if !strings.Contains(style, `body[data-app="product"] { background: var(--product-background); }`) ||
			!strings.Contains(style, `select.product-source { background-color: var(--product-background);`) {
			t.Error("product selectors must use the product application's background color")
		}
	}
}
