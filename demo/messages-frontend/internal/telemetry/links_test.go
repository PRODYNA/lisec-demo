package telemetry

import (
	"html/template"
	"strings"
	"testing"
)

const linksPage = `<a href="/">home</a><link href="/assets/demo.css"><a href="/customer">c</a><a href="/customer/api/graphql">g</a><a href="/observability/web/logs?stream=default">o</a>`

func renderLinks(t *testing.T) string {
	t.Helper()
	var out strings.Builder
	page := template.Must(template.New("links").Funcs(LinkFuncs()).Parse(PublicLinks(linksPage)))
	if err := page.Execute(&out, nil); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestPublicLinksUnchangedOnOneHost(t *testing.T) {
	if got := renderLinks(t); got != linksPage {
		t.Fatalf("links changed without PUBLIC_* settings:\n got %s\nwant %s", got, linksPage)
	}
}

func TestPublicLinksWithHostnames(t *testing.T) {
	t.Setenv("PUBLIC_URL_PATTERN", "https://{service}.demo.example.com")
	t.Setenv("PUBLIC_ROOT_URL", "https://demo.example.com/")
	t.Setenv("PUBLIC_URL_OBSERVABILITY", "https://observability.example.com")
	got := renderLinks(t)
	for _, want := range []string{
		`href="https://demo.example.com/"`,
		`href="https://demo.example.com/assets/demo.css"`,
		`href="https://customer.demo.example.com"`,
		`href="https://customer.demo.example.com/api/graphql"`,
		`href="https://observability.example.com/web/logs?stream=default"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
}

func TestIndexPattern(t *testing.T) {
	if IndexPattern("") != "/{$}" || IndexPattern("/customer") != "/customer" {
		t.Fatal("unexpected index pattern")
	}
}
