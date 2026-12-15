package telemetry

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const (
	testTenant   = "11111111-1111-1111-1111-111111111111"
	testAudience = "22222222-2222-2222-2222-222222222222"
	testIssuer   = "https://login.microsoftonline.com/" + testTenant + "/v2.0"
)

// useAuth enables authentication with a verifier for a local signing key and
// returns a function that signs tokens with it.
func useAuth(t *testing.T, allowed ...string) func(claims map[string]any) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	apps := map[string]bool{}
	for _, a := range allowed {
		apps[a] = true
	}
	previousSettings, previousVerifier := authSettings, verifier
	authSettings = func() authConfig {
		return authConfig{enabled: true, tenant: testTenant, audience: testAudience, scope: testAudience + "/.default", allowedApps: apps}
	}
	verifier = oidc.NewVerifier(testIssuer, &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&key.PublicKey}}, &oidc.Config{ClientID: testAudience})
	t.Cleanup(func() { authSettings, verifier = previousSettings, previousVerifier })
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return func(claims map[string]any) string {
		base := map[string]any{"iss": testIssuer, "aud": testAudience, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix()}
		for k, v := range claims {
			base[k] = v
		}
		token, err := jwt.Signed(signer).Claims(base).Serialize()
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
}

func recordSpans(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	authTracer = provider.Tracer("auth")
	t.Cleanup(func() { otel.SetTracerProvider(previous); authTracer = otel.Tracer("auth") })
	return exporter
}

func authSpan(t *testing.T, exporter *tracetest.InMemoryExporter) map[string]string {
	t.Helper()
	for _, span := range exporter.GetSpans() {
		if span.Name == "auth.check" {
			attrs := map[string]string{}
			for _, kv := range span.Attributes {
				attrs[string(kv.Key)] = kv.Value.Emit()
			}
			return attrs
		}
	}
	t.Fatal("no auth.check span")
	return nil
}

func serveAuth(r *http.Request, seen *string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = TokenFrom(r.Context())
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(response, r)
	return response
}

func TestRequireAuthDisabledPassesThrough(t *testing.T) {
	previous := authSettings
	authSettings = func() authConfig { return authConfig{} }
	t.Cleanup(func() { authSettings = previous })
	var seen string
	if code := serveAuth(httptest.NewRequest(http.MethodPost, "/api/graphql", nil), &seen).Code; code != http.StatusNoContent {
		t.Fatalf("status %d", code)
	}
}

func TestRequireAuthMissingToken(t *testing.T) {
	useAuth(t)
	exporter := recordSpans(t)
	var seen string
	response := serveAuth(httptest.NewRequest(http.MethodPost, "/api/graphql", nil), &seen)
	if response.Code != http.StatusUnauthorized || response.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("status %d, WWW-Authenticate %q", response.Code, response.Header().Get("WWW-Authenticate"))
	}
	if attrs := authSpan(t, exporter); attrs["auth.result"] != "missing" || attrs["auth.token.source"] != "none" {
		t.Fatalf("span attributes %v", attrs)
	}
}

func TestRequireAuthHealthStaysOpen(t *testing.T) {
	useAuth(t)
	var seen string
	if code := serveAuth(httptest.NewRequest(http.MethodGet, "/health", nil), &seen).Code; code != http.StatusNoContent {
		t.Fatalf("status %d", code)
	}
}

func TestRequireAuthUserToken(t *testing.T) {
	sign := useAuth(t)
	exporter := recordSpans(t)
	token := sign(map[string]any{"oid": "user-1", "azp": "frontend", "scp": "access_as_user"})
	r := httptest.NewRequest(http.MethodPost, "/api/graphql", nil)
	r.AddCookie(&http.Cookie{Name: AuthCookie, Value: token})
	var seen string
	if code := serveAuth(r, &seen).Code; code != http.StatusNoContent || seen != token {
		t.Fatalf("status %d, token forwarded %t", code, seen == token)
	}
	attrs := authSpan(t, exporter)
	if attrs["auth.result"] != "accepted" || attrs["auth.token.kind"] != "user" || attrs["enduser.id"] != "user-1" || attrs["auth.token.source"] != "cookie" {
		t.Fatalf("span attributes %v", attrs)
	}
}

func TestRequireAuthAppTokens(t *testing.T) {
	sign := useAuth(t, "democomp-identity")
	for _, tt := range []struct {
		client string
		status int
	}{{"democomp-identity", http.StatusNoContent}, {"someone-else", http.StatusUnauthorized}} {
		r := httptest.NewRequest(http.MethodPost, "/api/graphql", nil)
		r.Header.Set("Authorization", "Bearer "+sign(map[string]any{"oid": "app", "azp": tt.client}))
		var seen string
		if code := serveAuth(r, &seen).Code; code != tt.status {
			t.Errorf("client %s: status %d, want %d", tt.client, code, tt.status)
		}
	}
}

func TestRequireAuthRejectsForeignAudience(t *testing.T) {
	sign := useAuth(t)
	r := httptest.NewRequest(http.MethodPost, "/api/graphql", nil)
	r.Header.Set("Authorization", "Bearer "+sign(map[string]any{"aud": "another-api", "scp": "x"}))
	var seen string
	if code := serveAuth(r, &seen).Code; code != http.StatusUnauthorized {
		t.Fatalf("status %d", code)
	}
}

func TestTransportForwardsCallersToken(t *testing.T) {
	useAuth(t)
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Get("Authorization") }))
	defer server.Close()
	req, _ := http.NewRequestWithContext(WithToken(context.Background(), "user-token"), http.MethodGet, server.URL, nil)
	response, err := (&http.Client{Transport: Transport()}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if got != "Bearer user-token" {
		t.Fatalf("Authorization %q", got)
	}
}

func TestCheckAuthSettings(t *testing.T) {
	previous := authSettings
	t.Cleanup(func() { authSettings = previous })
	authSettings = func() authConfig { return authConfig{enabled: true} }
	if CheckAuthSettings() == nil {
		t.Fatal("expected an error without tenant and audience")
	}
	authSettings = func() authConfig { return authConfig{enabled: true, tenant: "t", audience: "a"} }
	if err := CheckAuthSettings(); err != nil {
		t.Fatal(err)
	}
}
