package postgres

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/golang-migrate/migrate/v4"
	migratepgx "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

// How long one copy of a service waits while another one migrates.
const migrateLockTimeout = 10 * time.Minute

const undefinedTable = "42P01"

// Migrate applies the migrations the database doesn't have yet and returns its version.
// Any number of copies can call it at once: a Postgres advisory lock lets one work while
// the rest wait. A database that is ahead of files is left alone, so an old version can
// still start during a rollout or after a rollback. When ctx ends, the migration that is
// running finishes, and no new one starts.
func Migrate(ctx context.Context, dsn string, files fs.FS) (uint, error) {
	src, err := iofs.New(files, ".")
	if err != nil {
		return 0, fmt.Errorf("migrate: read files: %w", err)
	}
	latest, err := latestVersion(src)
	if err != nil {
		return 0, err
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return 0, fmt.Errorf("migrate: parse dsn: %w", err)
	}
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second

	database := stdlib.OpenDB(*cfg.ConnConfig)
	defer database.Close()
	driver, err := migratepgx.WithInstance(database, &migratepgx.Config{
		// The migrate command names its lock after the URL's path, slash included.
		// With the same name, it and the services wait for each other.
		DatabaseName: "/" + cfg.ConnConfig.Database,
	})
	if err != nil {
		return 0, fmt.Errorf("migrate: %w", err)
	}
	m, err := migrate.NewWithInstance("iofs", src, "pgx5", driver)
	if err != nil {
		return 0, fmt.Errorf("migrate: %w", err)
	}
	defer m.Close()
	m.LockTimeout = migrateLockTimeout
	defer context.AfterFunc(ctx, func() { m.GracefulStop <- true })()

	err = m.Up()
	var dirty migrate.ErrDirty
	switch {
	case errors.As(err, &dirty):
		return 0, dirtyError(uint(dirty.Version))
	case err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, fs.ErrNotExist):
		return 0, fmt.Errorf("migrate: %w", err)
	}

	version, _, versionErr := m.Version()
	switch {
	case versionErr != nil && !errors.Is(versionErr, migrate.ErrNilVersion):
		return 0, fmt.Errorf("migrate: %w", versionErr)
	case version >= latest:
		return version, nil
	case ctx.Err() != nil:
		return version, fmt.Errorf("migrate: stopped at version %d of %d: %w", version, latest, ctx.Err())
	default:
		return version, fmt.Errorf("migrate: stopped at version %d of %d: %w", version, latest, err)
	}
}

// CheckSchema fails when the database is missing any of the migrations in files.
func CheckSchema(ctx context.Context, pool *pgxpool.Pool, files fs.FS) error {
	src, err := iofs.New(files, ".")
	if err != nil {
		return fmt.Errorf("schema: read files: %w", err)
	}
	latest, err := latestVersion(src)
	if err != nil {
		return err
	}

	var version uint
	var dirty bool
	err = pool.QueryRow(ctx, "SELECT version, dirty FROM schema_migrations").Scan(&version, &dirty)
	var pgErr *pgconn.PgError
	missing := errors.Is(err, pgx.ErrNoRows) || errors.As(err, &pgErr) && pgErr.Code == undefinedTable
	switch {
	case err != nil && !missing:
		return fmt.Errorf("schema: %w", err)
	case version < latest:
		return fmt.Errorf("schema is at version %d, and this build needs %d: run it with -migrate first", version, latest)
	case dirty && version == latest:
		return dirtyError(version)
	}
	return nil
}

func dirtyError(version uint) error {
	return fmt.Errorf("migration %d failed before it finished: check the schema, then set its real version with make migrate-force", version)
}

func latestVersion(src source.Driver) (uint, error) {
	version, err := src.First()
	if err != nil {
		return 0, fmt.Errorf("migrate: no migrations: %w", err)
	}
	for {
		next, err := src.Next(version)
		if errors.Is(err, fs.ErrNotExist) {
			return version, nil
		}
		if err != nil {
			return 0, fmt.Errorf("migrate: %w", err)
		}
		version = next
	}
}
