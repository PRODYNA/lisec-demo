// Package migratetest gives a test a PostgreSQL database of its own with the
// service's migrations applied.
package migratetest

import (
	"context"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"demo/democomp/internal/migrate"
)

// EnvURL names the variable with the URL of a PostgreSQL database whose user
// may create databases. Without it, tests that need a database are skipped.
const EnvURL = "TEST_DATABASE_URL"

// URL creates a database on the server of $TEST_DATABASE_URL, applies the
// migrations in fsys, and returns the database's URL. The database is dropped
// after the test.
func URL(t testing.TB, fsys fs.FS) string {
	t.Helper()
	server := os.Getenv(EnvURL)
	if server == "" {
		t.Skipf("set %s to a PostgreSQL database whose user may create databases", EnvURL)
	}
	ctx := context.Background()
	name := fmt.Sprintf("test_%d_%d", os.Getpid(), time.Now().UnixNano())
	admin := func(sql string) {
		t.Helper()
		conn, err := pgx.Connect(ctx, server)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	admin("CREATE DATABASE " + name)
	t.Cleanup(func() { admin("DROP DATABASE " + name + " WITH (FORCE)") })

	u, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrate.Up(ctx, pool, fsys); err != nil {
		t.Fatal(err)
	}
	return u.String()
}

// Pool is URL with a pool for the database, closed after the test.
func Pool(t testing.TB, fsys fs.FS) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), URL(t, fsys))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}
