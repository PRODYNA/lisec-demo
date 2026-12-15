package main

import (
	"context"
	"demo/root/internal/telemetry"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestObservabilityRequestsDoNotCreateSpans(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("traceparent") != "" {
			t.Error("observability upstream request propagated trace context")
		}
		switch r.URL.Path {
		case "/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "auth_tokens", Value: "session"})
			w.Write([]byte(`{"status":true}`))
		case "/web/":
			w.Write([]byte("<html><head></head><body>Dashboard</body></html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	handler := telemetry.Handler(observabilityHandler(upstream.URL, "demo@example.com", "password"))
	for _, path := range []string{"/observability", "/observability/", "/observability/login",
		"/observability/web/login", "/observability/web/logs?stream=default"} {
		response := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("traceparent", "00-1234567890abcdef1234567890abcdef-1234567890abcdef-01")
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", path, response.Code)
		}
	}
	if spans := exporter.GetSpans(); len(spans) != 0 {
		t.Fatalf("observability requests created %d spans", len(spans))
	}
	telemetry.Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/observability-other", nil))
	if spans := exporter.GetSpans(); len(spans) != 1 {
		t.Fatalf("ordinary request created %d spans; want 1", len(spans))
	}
}

func TestObservabilityAutomaticLogin(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/observability/auth/login" {
			t.Errorf("unexpected login request: %s %s", r.Method, r.URL.Path)
		}
		var credentials map[string]string
		if err := json.NewDecoder(r.Body).Decode(&credentials); err != nil {
			t.Error(err)
		}
		if credentials["name"] != "demo@example.com" || credentials["password"] != "server-only-secret" {
			t.Errorf("incorrect credentials: %v", credentials)
		}
		http.SetCookie(w, &http.Cookie{Name: "auth_tokens", Value: "session-token", Path: "/", HttpOnly: true})
		w.Write([]byte(`{"status":true}`))
	}))
	defer upstream.Close()
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/observability", nil)
	request.Header.Set("X-Forwarded-Proto", "https")
	observabilityHandler(upstream.URL+"/observability", "demo@example.com", "server-only-secret")(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("login status %d: %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "server-only-secret") || strings.Contains(response.Body.String(), "session-token") {
		t.Error("credentials and session token must not appear in HTML")
	}
	for _, expected := range []string{"demo@example.com", `location.replace("\/observability/web/")`, `localStorage.setItem("userInfo"`} {
		if !strings.Contains(response.Body.String(), expected) {
			t.Errorf("missing session bootstrap %q", expected)
		}
	}
	cookies := response.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Path != "/observability" || !cookies[0].HttpOnly || !cookies[0].Secure {
		t.Fatalf("invalid session cookie: %+v", cookies)
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Error("automatic login response must not be cached")
	}
}

func TestObservabilityLoginFailures(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		body   string
	}{
		{"rejected", http.StatusUnauthorized, `{"status":false}`},
		{"invalid JSON", http.StatusOK, `invalid`},
		{"unsuccessful", http.StatusOK, `{"status":false}`},
		{"missing cookie", http.StatusOK, `{"status":true}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
				w.Write([]byte(test.body))
			}))
			defer upstream.Close()
			response := httptest.NewRecorder()
			observabilityHandler(upstream.URL, "demo@example.com", "password")(response, httptest.NewRequest(http.MethodGet, "/observability", nil))
			if response.Code != http.StatusBadGateway || len(response.Result().Cookies()) != 0 {
				t.Fatalf("failed login returned %d and cookies %v", response.Code, response.Result().Cookies())
			}

		})
	}
}

func TestObservabilityDeepLink(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "auth_tokens", Value: "session-token"})
			w.Write([]byte(`{"status":true}`))
		case "/web/":
			w.Write([]byte(`<!doctype html><html><head><script type="module" src="/observability/web/assets/app.js"></script></head><body>Dashboard</body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	response := httptest.NewRecorder()
	observabilityHandler(upstream.URL, `</script><script>alert("email")</script>`, "password")(
		response, httptest.NewRequest(http.MethodGet, "/observability/web/logs?stream=default", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("dashboard returned %d: %s", response.Code, response.Body.String())
	}
	body := response.Body.String()
	if !strings.HasPrefix(body, "<!doctype html><html><head><script>") ||
		!strings.Contains(body, `if ( false )`) && !strings.Contains(body, `if (false)`) ||
		!strings.Contains(body, "/observability/web/assets/app.js") {
		t.Errorf("dashboard must bootstrap before loading the SPA without redirecting: %s", body)
	}
	if strings.Contains(body, `</script><script>alert`) {
		t.Error("email must be escaped as JavaScript data")
	}
}

// With its own hostname, OpenObserve's sign-in pages are matched on that host
// at its root; otherwise below /observability on any host.
func TestObservabilityPatterns(t *testing.T) {
	if got := strings.Join(observabilityPatterns(), " "); got != "/observability /observability/ /observability/login /observability/web/login" {
		t.Errorf("one host: %s", got)
	}
	if observabilityPath() != "/observability" {
		t.Errorf("one host path: %q", observabilityPath())
	}
	t.Setenv("PUBLIC_URL_OBSERVABILITY", "https://observability.example.com")
	if got := strings.Join(observabilityPatterns(), " "); got != "observability.example.com/{$} observability.example.com/login observability.example.com/web/login observability.example.com/web/" {
		t.Errorf("own hostname: %s", got)
	}
	if observabilityPath() != "" {
		t.Errorf("own hostname path: %q", observabilityPath())
	}
}
