// Package migrate applies a service's versioned database migrations with
// goose (https://github.com/pressly/goose). Every Go service with a database
// has an identical copy; the migrations themselves are SQL files in the
// service's migrations package, embedded into the binary.
package migrate

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

// goose records the applied migrations in VersionTable. The apps' roles may
// create schemas in their own database but no tables in public, so it lives
// in a schema of its own; the first migration creates the service's schema.
const (
	versionSchema = "goose"
	VersionTable  = versionSchema + ".goose_db_version"
)

// lockID is the PostgreSQL advisory lock Up holds while it migrates (the
// services' other advisory locks use 726912846306 and up).
const lockID int64 = 726912846300

// Up applies the migrations in fsys that the database of pool lacks. Every
// replica calls it on start. They take turns, so only the first applies
// anything; the lock is released when Up returns or the connection drops.
func Up(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	defer conn.Release()
	if _, err = conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, lockID); err != nil {
		return fmt.Errorf("acquire migration lock: %w", err)
	}
	defer func() {
		if _, err := conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, lockID); err != nil {
			// Released anyway when the connection closes.
			conn.Conn().Close(context.WithoutCancel(ctx))
		}
	}()

	provider, err := NewProvider(ctx, pool, fsys)
	if err != nil {
		return err
	}
	defer provider.Close()
	results, err := provider.Up(ctx)
	if err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	for _, result := range results {
		slog.InfoContext(ctx, "applied database migration", "migration", result.Source.Path,
			"duration_ms", result.Duration.Milliseconds())
	}
	version, err := provider.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("read database version: %w", err)
	}
	slog.InfoContext(ctx, "database schema up to date", "version", version, "applied", len(results))
	return nil
}

// NewProvider returns a goose provider for the migrations in fsys on the
// database of pool, for Up and for tests. It takes no lock itself. Closing
// the provider leaves pool open.
func NewProvider(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) (*goose.Provider, error) {
	// goose creates its table, but not the schema around it.
	if _, err := pool.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS `+versionSchema); err != nil {
		return nil, fmt.Errorf("create schema %s: %w", versionSchema, err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, stdlib.OpenDBFromPool(pool), fsys,
		goose.WithTableName(VersionTable))
	if err != nil {
		return nil, fmt.Errorf("load migrations: %w", err)
	}
	return provider, nil
}
