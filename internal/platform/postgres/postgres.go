package postgres

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Options struct {
	URL        string
	OwnerURL   string // who runs the migrations, or empty if it is the same user
	MaxConns   int
	Migrations fs.FS
	Migrate    bool // apply the migrations first, instead of only checking they were
}

// Open returns a pool on a database that has every migration this build needs.
func Open(ctx context.Context, o Options) (*pgxpool.Pool, error) {
	if o.Migrate {
		if _, err := MigrateAs(ctx, o.OwnerURL, o.URL, o.Migrations); err != nil {
			return nil, err
		}
	}
	pool, err := NewPool(ctx, o.URL, int32(o.MaxConns))
	if err != nil {
		return nil, err
	}
	if err := CheckSchema(ctx, pool, o.Migrations); err != nil {
		pool.Close()
		return nil, err
	}
	warnIfTooPowerful(ctx, pool)
	return pool, nil
}

func NewPool(ctx context.Context, dsn string, maxConns int32) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("postgres: parse dsn: %w", err)
	}

	// Pool sizing
	cfg.MinConns = min(2, maxConns)
	cfg.MaxConns = maxConns

	// Recycle connections now and then
	cfg.MaxConnLifetime = time.Hour
	cfg.MaxConnLifetimeJitter = 5 * time.Minute
	cfg.MaxConnIdleTime = 15 * time.Minute
	cfg.HealthCheckPeriod = 30 * time.Second
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	cfg.ConnConfig.Tracer = queryTracer{}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("postgres: create pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres: ping: %w", err)
	}
	return pool, nil
}

// warnIfTooPowerful is for an .env from before the services had roles of their own.
func warnIfTooPowerful(ctx context.Context, pool *pgxpool.Pool) {
	var user string
	var super bool
	err := pool.QueryRow(ctx, "SELECT current_user, rolsuper FROM pg_roles WHERE rolname = current_user").Scan(&user, &super)
	if err == nil && super {
		slog.Warn("this service signs in to Postgres as a superuser: use its own role, as in .env.example", "user", user)
	}
}
