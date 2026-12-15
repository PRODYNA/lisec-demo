package telemetry

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestDBNamespaceIncludesSchema(t *testing.T) {
	for url, want := range map[string]string{
		"postgres://u:p@localhost/democomp?search_path=product":            "democomp|product",
		"postgres://u:p@localhost/democomp?search_path=%22order%22,public": "democomp|order",
		"postgres://u:p@localhost/democomp":                                "democomp",
	} {
		config, err := pgx.ParseConfig(url)
		if err != nil {
			t.Fatal(err)
		}
		if got := dbNamespace(config); got != want {
			t.Errorf("dbNamespace(%q) = %q, want %q", url, got, want)
		}
	}
	if got := dbNamespace(nil); got != "" {
		t.Errorf("dbNamespace(nil) = %q", got)
	}
}
