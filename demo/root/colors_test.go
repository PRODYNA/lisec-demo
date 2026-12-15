package main

import (
	"strings"
	"testing"
)

func TestLandingColorsMatchApplications(t *testing.T) {
	for _, app := range []string{"customer", "product", "pricing", "order", "democomp", "messages"} {
		if !strings.Contains(page, `class="feature-card" data-app="`+app+`"`) ||
			!strings.Contains(style, `article.feature-card[data-app="`+app+`"] { background: var(--`+app+`-background); }`) {
			t.Errorf("%s landing card does not match its application", app)
		}
	}
	for _, color := range []string{"#fff8df", "#e8f7e9", "#fff0ef", "#eaf3ff", "#f3edff"} {
		if !strings.Contains(style, color) {
			t.Errorf("application color %s missing from stylesheet", color)
		}
	}
	for _, app := range []string{"customer", "product", "pricing", "order", "democomp", "messages"} {
		if !strings.Contains(style, "."+app+"-chip") || !strings.Contains(page, app+"-chip") {
			t.Errorf("%s overview does not use its application color", app)
		}
	}
}
