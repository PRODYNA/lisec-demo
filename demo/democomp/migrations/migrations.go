// Package migrations holds the service's database migrations, embedded into
// the binary and applied on start (internal/migrate). Add a change as a new
// file with the next number; never edit a migration that has been deployed.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
