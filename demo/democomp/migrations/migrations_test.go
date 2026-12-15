package migrations_test

import (
	"context"
	"testing"

	"demo/democomp/internal/migrate"
	"demo/democomp/internal/migrate/migratetest"
	"demo/democomp/migrations"
)

// The migrations apply to an empty database, a second run changes nothing,
// and they roll back completely and apply again.
func TestMigrations(t *testing.T) {
	ctx := context.Background()
	pool := migratetest.Pool(t, migrations.FS)
	provider, err := migrate.NewProvider(ctx, pool, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	defer provider.Close()
	if results, err := provider.Up(ctx); err != nil || len(results) != 0 {
		t.Fatalf("second run applied %d migrations: %v", len(results), err)
	}
	if _, err := provider.DownTo(ctx, 0); err != nil {
		t.Fatalf("roll back: %v", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("apply after roll back: %v", err)
	}
}
