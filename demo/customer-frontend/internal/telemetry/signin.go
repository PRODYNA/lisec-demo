package telemetry

// Sign-in of a frontend with Microsoft Entra ID (authorization code flow with
// PKCE), with AUTH_ENABLED=true. The frontend proves its identity with its
// Workload Identity token as a federated credential (AZURE_FEDERATED_TOKEN_FILE)
// or, for local tests, AUTH_CLIENT_SECRET. The access token goes into the
// cookie AuthCookie for AUTH_COOKIE_DOMAIN, so one sign-in covers every host
// of the stage, and the APIs check it from there (RequireAuth).

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

const (
	stateCookie = "demo_signin"
	signInPath  = "/auth"
)

// signInSettings are the frontend's additional AUTH_* settings.
func signInSettings() (clientID, userScope, cookieDomain string) {
	c := authSettings()
	clientID = c.audience
	userScope = strings.TrimSpace(os.Getenv("AUTH_USER_SCOPE"))
	if userScope == "" && clientID != "" {
		userScope = "api://" + clientID + "/access_as_user"
	}
	return clientID, userScope, strings.TrimSpace(os.Getenv("AUTH_COOKIE_DOMAIN"))
}

// entraBase is Microsoft Entra's login host (a variable for the tests).
var entraBase = "https://login.microsoftonline.com/"

func entraURL(endpoint string) string {
	return entraBase + authSettings().tenant + "/oauth2/v2.0/" + endpoint
}

// externalURL is the URL the browser used, behind the Gateway's TLS.
func externalURL(r *http.Request, path string) string {
	scheme := "https"
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		scheme = proto
	} else if r.TLS == nil && strings.HasPrefix(r.Host, "localhost") {
		scheme = "http"
	}
	return scheme + "://" + r.Host + path
}

func randomString() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// SignIn serves the sign-in endpoints below basePath+"/auth" and, with
// AUTH_ENABLED, lets every other request through only with a valid token in
// the sign-in cookie (each check a span "auth.check"): page requests go to the
// sign-in, others get 401. Health checks and requests for which open returns
// true stay open. Without AUTH_ENABLED it changes nothing.
func SignIn(next http.Handler, basePath string, open func(*http.Request) bool) http.Handler {
	if next == nil {
		next = http.DefaultServeMux
	}
	base := strings.TrimRight(basePath, "/") + signInPath
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !AuthEnabled() {
			if r.URL.Path == base+"/me" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		switch r.URL.Path {
		case base + "/login":
			startSignIn(w, r, base)
			return
		case base + "/callback":
			finishSignIn(w, r, base)
			return
		case base + "/logout":
			signOut(w, r)
			return
		case base + "/me":
			currentUser(w, r)
			return
		}
		if !traceRequest(r) || (open != nil && open(r)) {
			next.ServeHTTP(w, r)
			return
		}
		ctx, err := checkToken(r)
		if err != nil {
			if r.Method == http.MethodGet && strings.Contains(r.Header.Get("Accept"), "text/html") {
				http.Redirect(w, r, base+"/login?return="+url.QueryEscape(externalURL(r, r.URL.RequestURI())), http.StatusFound)
				return
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="democomp"`)
			http.Error(w, "Authentication required.", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// signInState travels in a short-lived cookie from the login to the callback.
type signInState struct {
	State    string `json:"s"`
	Verifier string `json:"v"`
	Return   string `json:"r"`
}

// allowedReturn keeps the return address on this stage's hosts.
func allowedReturn(r *http.Request, target string) string {
	u, err := url.Parse(target)
	if err != nil || target == "" {
		return externalURL(r, "/")
	}
	if u.Host == "" {
		return externalURL(r, u.RequestURI())
	}
	_, _, domain := signInSettings()
	if u.Host == r.Host || (domain != "" && (u.Host == domain || strings.HasSuffix(u.Host, "."+domain))) {
		return u.String()
	}
	return externalURL(r, "/")
}

func startSignIn(w http.ResponseWriter, r *http.Request, base string) {
	clientID, scope, _ := signInSettings()
	state := signInState{State: randomString(), Verifier: randomString(), Return: allowedReturn(r, r.URL.Query().Get("return"))}
	data, _ := json.Marshal(state)
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Value: base64.RawURLEncoding.EncodeToString(data), Path: base,
		MaxAge: 600, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	challenge := sha256.Sum256([]byte(state.Verifier))
	query := url.Values{
		"client_id":             {clientID},
		"response_type":         {"code"},
		"redirect_uri":          {externalURL(r, base+"/callback")},
		"response_mode":         {"query"},
		"scope":                 {"openid profile offline_access " + scope},
		"state":                 {state.State},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}
	http.Redirect(w, r, entraURL("authorize")+"?"+query.Encode(), http.StatusFound)
}

// clientCredential is how the frontend proves its identity at the token
// endpoint: its Workload Identity token, or a secret for local tests.
func clientCredential() (url.Values, error) {
	if secret := strings.TrimSpace(os.Getenv("AUTH_CLIENT_SECRET")); secret != "" {
		return url.Values{"client_secret": {secret}}, nil
	}
	file := os.Getenv("AZURE_FEDERATED_TOKEN_FILE")
	if file == "" {
		return nil, fmt.Errorf("neither AZURE_FEDERATED_TOKEN_FILE (Workload Identity) nor AUTH_CLIENT_SECRET is set")
	}
	assertion, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read the federated token: %w", err)
	}
	return url.Values{
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
		"client_assertion":      {strings.TrimSpace(string(assertion))},
	}, nil
}

// tokenClient calls Microsoft Entra's token endpoint: traced, but without the
// bearer token Transport would add.
var tokenClient = &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport), Timeout: 15 * time.Second}

func finishSignIn(w http.ResponseWriter, r *http.Request, base string) {
	fail := func(status int, message string, err error) {
		if err != nil {
			slog.ErrorContext(r.Context(), "sign-in failed", "error", err)
		}
		http.Error(w, message, status)
	}
	cookie, err := r.Cookie(stateCookie)
	if err != nil {
		fail(http.StatusBadRequest, "The sign-in expired. Please try again.", nil)
		return
	}
	data, _ := base64.RawURLEncoding.DecodeString(cookie.Value)
	var state signInState
	if json.Unmarshal(data, &state) != nil || state.State == "" || r.URL.Query().Get("state") != state.State {
		fail(http.StatusBadRequest, "The sign-in does not match. Please try again.", nil)
		return
	}
	if message := r.URL.Query().Get("error_description"); message != "" {
		fail(http.StatusUnauthorized, "Microsoft Entra ID refused the sign-in.", fmt.Errorf("%s", message))
		return
	}
	clientID, scope, domain := signInSettings()
	form, err := clientCredential()
	if err != nil {
		fail(http.StatusInternalServerError, "The sign-in is not configured.", err)
		return
	}
	form.Set("client_id", clientID)
	form.Set("grant_type", "authorization_code")
	form.Set("code", r.URL.Query().Get("code"))
	form.Set("redirect_uri", externalURL(r, base+"/callback"))
	form.Set("code_verifier", state.Verifier)
	form.Set("scope", "openid profile offline_access "+scope)
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, entraURL("token"), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := tokenClient.Do(req)
	if err != nil {
		fail(http.StatusBadGateway, "Microsoft Entra ID is not reachable.", err)
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var token struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error_description"`
	}
	if json.Unmarshal(body, &token) != nil || token.AccessToken == "" {
		fail(http.StatusBadGateway, "Microsoft Entra ID did not issue a token.", fmt.Errorf("token endpoint HTTP %d: %s", resp.StatusCode, token.Error))
		return
	}
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Path: base, MaxAge: -1, HttpOnly: true, Secure: true})
	http.SetCookie(w, &http.Cookie{Name: AuthCookie, Value: token.AccessToken, Path: "/", Domain: domain,
		MaxAge: token.ExpiresIn, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, state.Return, http.StatusFound)
}

func signOut(w http.ResponseWriter, r *http.Request) {
	_, _, domain := signInSettings()
	http.SetCookie(w, &http.Cookie{Name: AuthCookie, Path: "/", Domain: domain, MaxAge: -1, HttpOnly: true, Secure: true})
	back := PublicRootURL()
	if back == "" {
		back = externalURL(r, "/")
	} else {
		back += "/"
	}
	http.Redirect(w, r, entraURL("logout")+"?post_logout_redirect_uri="+url.QueryEscape(back), http.StatusFound)
}

// currentUser tells the page who is signed in, after checking the token.
func currentUser(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, err := checkToken(r)
	if err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	user := userFrom(ctx)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(user)
}

// UserBadge adds the signed-in user's name and a sign-out link to the page's
// navigation. It asks the frontend's /auth/me when the page loads, so it shows
// nothing without AUTH_ENABLED.
func UserBadge(html string) string {
	badge := `<span class="demo-user" hidden><span class="demo-user-name"></span> <a class="demo-user-signout" href="{{authPath}}/logout">Sign out</a></span>
<script>
fetch({{authPath}} + "/me", {credentials: "same-origin", cache: "no-store"}).then(r => r.status === 200 ? r.json() : null).then(user => {
  if (!user) return;
  for (const badge of document.querySelectorAll(".demo-user")) {
    badge.querySelector(".demo-user-name").textContent = user.name || user.username;
    badge.hidden = false;
  }
}).catch(() => {});
</script>`
	return strings.Replace(html, "</nav>", badge+"</nav>", 1)
}

// SignInFuncs are the template functions UserBadge refers to.
func SignInFuncs() template.FuncMap {
	return template.FuncMap{"authPath": func() string {
		return strings.TrimRight(strings.TrimSpace(os.Getenv("MAIN_PATH")), "/") + signInPath
	}}
}
