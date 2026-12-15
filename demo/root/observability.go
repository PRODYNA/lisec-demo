package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"demo/root/internal/telemetry"
)

// observabilityPath is OpenObserve's path on the host browsers reach it at:
// /observability on the landing page's host, or empty when it has its own
// hostname (PUBLIC_URL_OBSERVABILITY or PUBLIC_URL_PATTERN).
func observabilityPath() string {
	public := telemetry.PublicURL("observability")
	if u, err := url.Parse(public); err == nil && u.Host != "" {
		return strings.TrimRight(u.Path, "/")
	}
	return public
}

// observabilityPatterns are the ServeMux patterns of OpenObserve's entry and
// sign-in pages, which the root release's observability-login route sends
// here: below /observability on this host, or on OpenObserve's own hostname.
func observabilityPatterns() []string {
	public := telemetry.PublicURL("observability")
	if u, err := url.Parse(public); err == nil && u.Host != "" {
		base := u.Host + strings.TrimRight(u.Path, "/")
		return []string{base + "/{$}", base + "/login", base + "/web/login", base + "/web/"}
	}
	return []string{public, public + "/", public + "/login", public + "/web/login"}
}

var observabilitySession = template.Must(template.New("observability").Funcs(telemetry.LinkFuncs()).Funcs(telemetry.SignInFuncs()).Parse(telemetry.UserBadge(telemetry.PublicLinks(`<script>
try {
  const user = {{.User}};
  const encoded = btoa(String.fromCharCode(...new TextEncoder().encode(JSON.stringify(user))));
  localStorage.setItem("userInfo", encoded);
  localStorage.setItem("currentuser", JSON.stringify(JSON.stringify(user)));
  if ({{.Redirect}}) location.replace("/observability/web/");
} catch (error) {
  console.error("Could not initialize OpenObserve session", error);
  window.addEventListener("DOMContentLoaded", () => {
    document.body.textContent = "Could not initialize OpenObserve. Enable browser storage and try again.";
  });
}
</script>`))))

func observabilityHandler(endpoint, email, password string) http.HandlerFunc {
	client := &http.Client{Timeout: 10 * time.Second}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		fail := func(err error) {
			slog.ErrorContext(r.Context(), "OpenObserve automatic login failed", "error", err)
			http.Error(w, "Could not sign in to the local OpenObserve demo. Check the root service logs.", http.StatusBadGateway)
		}
		body, err := json.Marshal(map[string]string{"name": email, "password": password})
		if err != nil {
			fail(err)
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint+"/auth/login", bytes.NewReader(body))
		if err != nil {
			fail(err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		response, err := client.Do(req)
		if err != nil {
			fail(err)
			return
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			fail(fmt.Errorf("login returned HTTP %d", response.StatusCode))
			return
		}
		var result struct {
			Status bool `json:"status"`
		}
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
			fail(err)
			return
		}
		if !result.Status {
			fail(fmt.Errorf("OpenObserve rejected demo login"))
			return
		}
		var authCookie *http.Cookie
		for _, cookie := range response.Cookies() {
			if cookie.Name == "auth_tokens" {
				authCookie = cookie
				break
			}
		}
		if authCookie == nil {
			fail(fmt.Errorf("login did not return an authentication cookie"))
			return
		}
		user := map[string]any{
			"given_name": email, "name": email, "email": email, "family_name": "",
			"auth_time": time.Now().Unix(), "exp": time.Now().Add(30 * 24 * time.Hour).Unix(),
		}
		web := observabilityPath() + "/web/"
		redirect := !strings.HasPrefix(r.URL.Path, web) || r.URL.Path == web+"login"
		var script bytes.Buffer
		if err := observabilitySession.Execute(&script, struct {
			User     map[string]any
			Redirect bool
		}{user, redirect}); err != nil {
			fail(err)
			return
		}
		page := []byte("<!doctype html><html><head><meta charset=\"utf-8\">" + script.String() +
			"</head><body><p>Opening OpenObserve...</p><noscript>Enable JavaScript to open OpenObserve.</noscript></body></html>")
		if !redirect {
			req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, endpoint+"/web/", nil)
			if err != nil {
				fail(err)
				return
			}
			shell, err := client.Do(req)
			if err != nil {
				fail(err)
				return
			}
			defer shell.Body.Close()
			if shell.StatusCode != http.StatusOK {
				fail(fmt.Errorf("dashboard returned HTTP %d", shell.StatusCode))
				return
			}
			page, err = io.ReadAll(io.LimitReader(shell.Body, 4<<20))
			if err != nil {
				fail(err)
				return
			}
			if !bytes.Contains(page, []byte("<head>")) {
				fail(fmt.Errorf("dashboard HTML is missing its head element"))
				return
			}
			page = bytes.Replace(page, []byte("<head>"), append([]byte("<head>"), script.Bytes()...), 1)
		}
		authCookie.Path = observabilityPath()
		if authCookie.Path == "" {
			authCookie.Path = "/"
		}
		authCookie.Domain = ""
		authCookie.HttpOnly = true
		authCookie.Secure = r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
		http.SetCookie(w, authCookie)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
	}
}

// openWithoutSignIn are root's requests outside the Microsoft Entra sign-in:
// its stylesheet, which the other hosts load, and OpenObserve's sign-in pages,
// which have OpenObserve's own login and are out of the sign-in cookie's reach
// when OpenObserve has its own hostname.
func openWithoutSignIn(r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/assets/") {
		return true
	}
	public := telemetry.PublicURL("observability")
	if u, err := url.Parse(public); err == nil && u.Host != "" {
		return r.Host == u.Host
	}
	return r.URL.Path == public || strings.HasPrefix(r.URL.Path, public+"/")
}
