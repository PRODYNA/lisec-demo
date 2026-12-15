package telemetry

// Optional authentication with Microsoft Entra ID, switched on with
// AUTH_ENABLED=true. The APIs check every request's JWT (RequireAuth), each
// check in its own span "auth.check". Every service keeps the request's token
// in the context and forwards it on its outgoing calls (Transport); a call
// without a user (Service Bus handler, seed, startup) gets a token of the
// service's managed identity instead, in a span "auth.token".

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/coreos/go-oidc/v3/oidc"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// AuthCookie holds the user's access token after the frontends' sign-in, for
// all hosts of the stage, so browser calls to the APIs carry it as well.
const AuthCookie = "demo_token"

type authConfig struct {
	enabled     bool
	tenant      string
	audience    string
	scope       string
	allowedApps map[string]bool
}

// authSettings reads the AUTH_* settings once, after the command line is
// parsed (the services export their flags to the environment).
var authSettings = sync.OnceValue(func() authConfig {
	c := authConfig{
		enabled:     strings.EqualFold(strings.TrimSpace(os.Getenv("AUTH_ENABLED")), "true"),
		tenant:      strings.TrimSpace(os.Getenv("AUTH_TENANT_ID")),
		audience:    strings.TrimSpace(os.Getenv("AUTH_AUDIENCE")),
		scope:       strings.TrimSpace(os.Getenv("AUTH_SCOPE")),
		allowedApps: map[string]bool{},
	}
	if c.scope == "" && c.audience != "" {
		c.scope = c.audience + "/.default"
	}
	for _, app := range strings.Split(os.Getenv("AUTH_ALLOWED_CLIENTS"), ",") {
		if app = strings.TrimSpace(app); app != "" {
			c.allowedApps[app] = true
		}
	}
	return c
})

// AuthEnabled reports whether AUTH_ENABLED is true.
func AuthEnabled() bool { return authSettings().enabled }

// CheckAuthSettings fails when authentication is enabled without the tenant
// and audience it needs, so a misconfigured service stops at startup.
func CheckAuthSettings() error {
	c := authSettings()
	if !c.enabled {
		return nil
	}
	var missing []string
	if c.tenant == "" {
		missing = append(missing, "AUTH_TENANT_ID")
	}
	if c.audience == "" {
		missing = append(missing, "AUTH_AUDIENCE")
	}
	if len(missing) > 0 {
		return fmt.Errorf("AUTH_ENABLED=true needs %s", strings.Join(missing, " and "))
	}
	return nil
}

type tokenKey struct{}

// WithToken returns ctx carrying the caller's access token for outgoing calls.
func WithToken(ctx context.Context, token string) context.Context {
	if token == "" {
		return ctx
	}
	return context.WithValue(ctx, tokenKey{}, token)
}

// TokenFrom returns the access token ctx carries, or "".
func TokenFrom(ctx context.Context) string {
	token, _ := ctx.Value(tokenKey{}).(string)
	return token
}

// requestToken is the request's token and where it came from: the
// Authorization header, the sign-in cookie, or none.
func requestToken(r *http.Request) (string, string) {
	if header := r.Header.Get("Authorization"); len(header) > 7 && strings.EqualFold(header[:7], "bearer ") {
		return strings.TrimSpace(header[7:]), "header"
	}
	if cookie, err := r.Cookie(AuthCookie); err == nil && cookie.Value != "" {
		return cookie.Value, "cookie"
	}
	return "", "none"
}

// carryToken keeps the request's token in its context, unchecked, so that the
// service forwards it; RequireAuth checks it.
func carryToken(r *http.Request) *http.Request {
	if !AuthEnabled() {
		return r
	}
	if token, _ := requestToken(r); token != "" {
		return r.WithContext(WithToken(r.Context(), token))
	}
	return r
}

var authTracer = otel.Tracer("auth")

var (
	verifierMu sync.Mutex
	verifier   *oidc.IDTokenVerifier
)

// tokenVerifier discovers Microsoft Entra's signing keys for the tenant on
// first use and keeps the verifier; a failed discovery is retried next time.
func tokenVerifier(ctx context.Context) (*oidc.IDTokenVerifier, error) {
	verifierMu.Lock()
	defer verifierMu.Unlock()
	if verifier != nil {
		return verifier, nil
	}
	c := authSettings()
	provider, err := oidc.NewProvider(context.WithoutCancel(ctx), "https://login.microsoftonline.com/"+c.tenant+"/v2.0")
	if err != nil {
		return nil, fmt.Errorf("discover Microsoft Entra ID: %w", err)
	}
	verifier = provider.Verifier(&oidc.Config{ClientID: c.audience})
	return verifier, nil
}

// tokenClaims are the claims of a Microsoft Entra v2 access token that the
// check records: a user token has scopes (scp), an app token only roles.
type tokenClaims struct {
	ObjectID      string   `json:"oid"`
	Name          string   `json:"name"`
	ClientID      string   `json:"azp"`
	Scopes        string   `json:"scp"`
	Roles         []string `json:"roles"`
	PreferredName string   `json:"preferred_username"`
}

// errAuth is a rejected or missing token; its text goes to the span, not to
// the caller.
var errAuth = errors.New("authentication failed")

// checkToken verifies the request's token in its own span "auth.check" and
// returns the context carrying it.
func checkToken(r *http.Request) (context.Context, error) {
	token, source := requestToken(r)
	ctx, span := authTracer.Start(r.Context(), "auth.check", trace.WithAttributes(
		attribute.String("auth.provider", "microsoft-entra-id"),
		attribute.String("auth.token.source", source),
		attribute.String("http.request.method", r.Method),
		attribute.String("url.path", r.URL.Path),
	))
	defer span.End()
	reject := func(result, reason string) (context.Context, error) {
		span.SetAttributes(attribute.String("auth.result", result), attribute.String("auth.reason", reason))
		span.SetStatus(codes.Error, reason)
		return ctx, fmt.Errorf("%w: %s", errAuth, reason)
	}
	if token == "" {
		return reject("missing", "no bearer token or sign-in cookie")
	}
	v, err := tokenVerifier(ctx)
	if err != nil {
		span.RecordError(err)
		return reject("error", err.Error())
	}
	verified, err := v.Verify(ctx, token)
	if err != nil {
		return reject("rejected", err.Error())
	}
	var claims tokenClaims
	if err := verified.Claims(&claims); err != nil {
		return reject("rejected", "unreadable claims: "+err.Error())
	}
	kind := "user"
	if claims.Scopes == "" {
		kind = "app"
	}
	span.SetAttributes(
		attribute.String("auth.token.kind", kind),
		attribute.String("auth.client_id", claims.ClientID),
		attribute.String("enduser.id", claims.ObjectID),
	)
	if claims.Scopes != "" {
		span.SetAttributes(attribute.String("enduser.scope", claims.Scopes))
	}
	if allowed := authSettings().allowedApps; kind == "app" && len(allowed) > 0 && !allowed[claims.ClientID] {
		return reject("rejected", "client "+claims.ClientID+" is not in AUTH_ALLOWED_CLIENTS")
	}
	span.SetAttributes(attribute.String("auth.result", "accepted"))
	ctx = context.WithValue(ctx, userKey{}, User{ID: claims.ObjectID, Name: claims.Name, Username: claims.PreferredName})
	return WithToken(ctx, token), nil
}

// User is the signed-in user of a request, from its checked token.
type User struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username"`
}

type userKey struct{}

func userFrom(ctx context.Context) User {
	user, _ := ctx.Value(userKey{}).(User)
	return user
}

// RequireAuth lets a request through only with a valid Microsoft Entra token
// when AUTH_ENABLED is true; health checks stay open. Without it, it changes
// nothing.
func RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !AuthEnabled() || !traceRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		ctx, err := checkToken(r)
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="democomp"`)
			http.Error(w, "Authentication required.", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

var (
	credentialOnce sync.Once
	credential     *azidentity.DefaultAzureCredential
	credentialErr  error
)

// serviceToken is a token of the service's own managed identity for the
// APIs, for calls that no user request started. The credential caches it.
func serviceToken(ctx context.Context) (string, error) {
	ctx, span := authTracer.Start(ctx, "auth.token", trace.WithAttributes(
		attribute.String("auth.provider", "microsoft-entra-id"),
		attribute.String("auth.token.kind", "app"),
		attribute.String("auth.scope", authSettings().scope),
	))
	defer span.End()
	credentialOnce.Do(func() { credential, credentialErr = azidentity.NewDefaultAzureCredential(nil) })
	if credentialErr != nil {
		span.RecordError(credentialErr)
		span.SetStatus(codes.Error, credentialErr.Error())
		return "", credentialErr
	}
	token, err := credential.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{authSettings().scope}})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return "", fmt.Errorf("get token of the managed identity: %w", err)
	}
	return token.Token, nil
}

// authTransport adds "Authorization: Bearer" to outgoing calls: the caller's
// token from the context, else one of the service's managed identity.
type authTransport struct{ next http.RoundTripper }

func (t authTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if !AuthEnabled() || r.Header.Get("Authorization") != "" {
		return t.next.RoundTrip(r)
	}
	token := TokenFrom(r.Context())
	if token == "" {
		var err error
		if token, err = serviceToken(r.Context()); err != nil {
			return nil, err
		}
	}
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+token)
	return t.next.RoundTrip(r)
}
