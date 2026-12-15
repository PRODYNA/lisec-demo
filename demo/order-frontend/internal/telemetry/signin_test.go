package telemetry

import (
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func signInApp() http.Handler {
	return SignIn(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), "", func(r *http.Request) bool { return strings.HasPrefix(r.URL.Path, "/assets/") })
}

func TestSignInDisabled(t *testing.T) {
	previous := authSettings
	authSettings = func() authConfig { return authConfig{} }
	t.Cleanup(func() { authSettings = previous })
	for path, want := range map[string]int{"/": http.StatusNoContent, "/auth/me": http.StatusNoContent} {
		response := httptest.NewRecorder()
		signInApp().ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != want {
			t.Errorf("%s: status %d, want %d", path, response.Code, want)
		}
	}
}

func TestSignInRequiredForPagesAndCalls(t *testing.T) {
	useAuth(t)
	page := httptest.NewRequest(http.MethodGet, "https://customer.demo.example.com/?x=1", nil)
	page.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	signInApp().ServeHTTP(response, page)
	if response.Code != http.StatusFound || !strings.HasPrefix(response.Header().Get("Location"), "/auth/login?return=") {
		t.Fatalf("page: status %d, Location %q", response.Code, response.Header().Get("Location"))
	}
	call := httptest.NewRecorder()
	signInApp().ServeHTTP(call, httptest.NewRequest(http.MethodPost, "/api/graphql", nil))
	if call.Code != http.StatusUnauthorized {
		t.Fatalf("call: status %d", call.Code)
	}
	open := httptest.NewRecorder()
	signInApp().ServeHTTP(open, httptest.NewRequest(http.MethodGet, "/assets/demo.css", nil))
	if open.Code != http.StatusNoContent {
		t.Fatalf("open request: status %d", open.Code)
	}
}

func TestSignInFlow(t *testing.T) {
	sign := useAuth(t)
	t.Setenv("AUTH_CLIENT_SECRET", "test-secret")
	t.Setenv("AUTH_COOKIE_DOMAIN", "demo.example.com")
	accessToken := sign(map[string]any{"oid": "user-1", "azp": testAudience, "scp": "access_as_user", "name": "Ada Lovelace", "preferred_username": "ada@example.com"})
	var form url.Values
	entra := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		form = r.PostForm
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": accessToken, "expires_in": 3600})
	}))
	defer entra.Close()
	previous := entraBase
	entraBase = entra.URL + "/"
	t.Cleanup(func() { entraBase = previous })

	login := httptest.NewRecorder()
	signInApp().ServeHTTP(login, httptest.NewRequest(http.MethodGet, "https://customer.demo.example.com/auth/login?return="+url.QueryEscape("https://order.demo.example.com/x"), nil))
	location, _ := url.Parse(login.Header().Get("Location"))
	query := location.Query()
	if login.Code != http.StatusFound || query.Get("code_challenge_method") != "S256" || query.Get("client_id") != testAudience ||
		query.Get("redirect_uri") != "https://customer.demo.example.com/auth/callback" || !strings.Contains(query.Get("scope"), "api://"+testAudience+"/access_as_user") {
		t.Fatalf("login redirect %d %s", login.Code, location)
	}
	stateCookie := login.Result().Cookies()[0]

	wrong := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "https://customer.demo.example.com/auth/callback?code=c&state=other", nil)
	r.AddCookie(stateCookie)
	signInApp().ServeHTTP(wrong, r)
	if wrong.Code != http.StatusBadRequest {
		t.Fatalf("wrong state: status %d", wrong.Code)
	}

	callback := httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodGet, "https://customer.demo.example.com/auth/callback?code=the-code&state="+query.Get("state"), nil)
	r.AddCookie(stateCookie)
	signInApp().ServeHTTP(callback, r)
	if callback.Code != http.StatusFound || callback.Header().Get("Location") != "https://order.demo.example.com/x" {
		t.Fatalf("callback: status %d, Location %q", callback.Code, callback.Header().Get("Location"))
	}
	if form.Get("code") != "the-code" || form.Get("code_verifier") == "" || form.Get("client_secret") != "test-secret" {
		t.Fatalf("token request %v", form)
	}
	var session *http.Cookie
	for _, c := range callback.Result().Cookies() {
		if c.Name == AuthCookie {
			session = c
		}
	}
	if session == nil || session.Value != accessToken || session.Domain != "demo.example.com" || !session.HttpOnly || !session.Secure {
		t.Fatalf("session cookie %+v", session)
	}

	me := httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodGet, "/auth/me", nil)
	r.AddCookie(session)
	signInApp().ServeHTTP(me, r)
	var user User
	if me.Code != http.StatusOK || json.NewDecoder(me.Body).Decode(&user) != nil || user.Name != "Ada Lovelace" || user.Username != "ada@example.com" {
		t.Fatalf("me: status %d, user %+v", me.Code, user)
	}
}

func TestSignInReturnStaysOnTheStage(t *testing.T) {
	useAuth(t)
	t.Setenv("AUTH_COOKIE_DOMAIN", "demo.example.com")
	r := httptest.NewRequest(http.MethodGet, "https://customer.demo.example.com/auth/login", nil)
	if got := allowedReturn(r, "https://evil.example.com/"); got != "https://customer.demo.example.com/" {
		t.Fatalf("foreign return address kept: %s", got)
	}
	if got := allowedReturn(r, "https://pricing.demo.example.com/p"); got != "https://pricing.demo.example.com/p" {
		t.Fatalf("stage return address changed: %s", got)
	}
}

func TestUserBadge(t *testing.T) {
	t.Setenv("MAIN_PATH", "/customer")
	page := template.Must(template.New("p").Funcs(SignInFuncs()).Parse(UserBadge(`<nav><a href="/">x</a></nav>`)))
	var out strings.Builder
	if err := page.Execute(&out, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`class="demo-user" hidden`, `href="/customer/auth/logout"`, `fetch("/customer/auth" + "/me"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s in %s", want, out.String())
		}
	}
}
