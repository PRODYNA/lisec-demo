package telemetry

import (
	"html/template"
	"os"
	"regexp"
	"strings"
)

// PublicURL is where browsers reach a service, without a trailing slash:
// PUBLIC_URL_<SERVICE> (e.g. PUBLIC_URL_OBSERVABILITY) if set, otherwise
// PUBLIC_URL_PATTERN with {service} replaced (e.g.
// https://{service}.demo.example.com), otherwise /<service>: one host with
// a path per service, as in the Compose setup.
func PublicURL(service string) string {
	key := "PUBLIC_URL_" + strings.ToUpper(strings.ReplaceAll(service, "-", "_"))
	if url := strings.TrimSpace(os.Getenv(key)); url != "" {
		return strings.TrimRight(url, "/")
	}
	if pattern := strings.TrimSpace(os.Getenv("PUBLIC_URL_PATTERN")); pattern != "" {
		return strings.TrimRight(strings.ReplaceAll(pattern, "{service}", service), "/")
	}
	return "/" + service
}

// PublicRootURL is where browsers reach the landing page, without a trailing
// slash: PUBLIC_ROOT_URL, or empty for this host.
func PublicRootURL() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("PUBLIC_ROOT_URL")), "/")
}

// LinkFuncs are the template functions PublicLinks refers to. They read the
// settings when a page is rendered, after the command line is parsed.
func LinkFuncs() template.FuncMap {
	return template.FuncMap{"publicURL": PublicURL, "publicRoot": PublicRootURL}
}

var serviceLink = regexp.MustCompile(`"/(customer|democomp|order|pricing|product|messages|calculator|observability|seed)(/[^"]*)?"`)

// PublicLinks rewrites the root-relative links of an HTML template to other
// services, the landing page and its stylesheet into calls of LinkFuncs, so
// they also work when each service has its own hostname. Without the
// PUBLIC_* settings the rendered page is unchanged.
func PublicLinks(html string) string {
	html = strings.ReplaceAll(html, `href="/"`, `href="{{publicRoot}}/"`)
	html = strings.ReplaceAll(html, `"/assets/demo.css"`, `"{{publicRoot}}/assets/demo.css"`)
	return serviceLink.ReplaceAllString(html, `"{{publicURL "$1"}}$2"`)
}

// IndexPattern is the ServeMux pattern of a page served at path, which is
// empty when the service owns its hostname: then only / itself.
func IndexPattern(path string) string {
	if path == "" {
		return "/{$}"
	}
	return path
}
