package main

import (
	"log/slog"
	"time"

	"github.com/theaveasso/cnpg/internal/auth"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/cli"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/logging"
)

type Config struct {
	Env             string // dev or prod
	HTTPAddr        string // metrics and probes
	InternalAddr    string // the API, for our own services
	TLSDir          string
	ShutdownTimeout time.Duration
	DrainDelay      time.Duration // how long readiness fails before the servers stop
	LogLevel        slog.Level
	LogFormat       string
	DBURL           string
	OwnerURL        string // who runs the migrations
	DBMaxConns      int
	MigrateOnStart  bool
	PrivateKeyFile  string
	AccessTTL       time.Duration
	RefreshTTL      time.Duration
	Limits          auth.LoginLimits
}

func loadConfig(env *config.Env) (Config, error) {
	limits := auth.DefaultLoginLimits()
	c := Config{
		Env:             env.OneOf("APP_ENV", "dev", "dev", "prod"),
		HTTPAddr:        probeAddr(env),
		InternalAddr:    env.String("AUTH_INTERNAL_ADDR", ":9082"),
		TLSDir:          env.String("AUTH_TLS_DIR", "secrets/tls/auth"),
		ShutdownTimeout: env.Duration("AUTH_SHUTDOWN_TIMEOUT", 10*time.Second),
		DrainDelay:      env.Duration("AUTH_DRAIN_DELAY", 0),
		LogLevel:        config.Parse(env, "LOG_LEVEL", slog.LevelDebug, logging.ParseLevel),
		DBURL:           databaseURL(env),
		OwnerURL:        cli.OwnerURL(env, "auth"),
		DBMaxConns:      env.Int("AUTH_DB_MAX_CONNS", 10),
		PrivateKeyFile:  env.Required("AUTH_PRIVATE_KEY_FILE"),
		AccessTTL:       env.Duration("AUTH_ACCESS_TOKEN_TTL", 15*time.Minute),
		RefreshTTL:      env.Duration("AUTH_REFRESH_TOKEN_TTL", 30*24*time.Hour),
		Limits: auth.LoginLimits{
			Account: env.Int("AUTH_LOGIN_ACCOUNT_FAILURES", limits.Account),
			Address: env.Int("AUTH_LOGIN_ADDRESS_FAILURES", limits.Address),
		},
	}

	c.MigrateOnStart = env.Bool("MIGRATE_ON_START", c.Env == "dev")

	format := "text"
	if c.Env == "prod" {
		format = "json"
	}
	c.LogFormat = env.OneOf("LOG_FORMAT", format, "text", "json")

	if c.DBMaxConns < 1 || c.DBMaxConns > 100 {
		env.Invalid("AUTH_DB_MAX_CONNS", "must be between 1 and 100")
	}

	if c.AccessTTL < time.Minute || c.AccessTTL > authn.MaxTTL {
		env.Invalid("AUTH_ACCESS_TOKEN_TTL", "must be between 1m and 1h")
	}
	if c.RefreshTTL <= c.AccessTTL {
		env.Invalid("AUTH_REFRESH_TOKEN_TTL", "must be longer than AUTH_ACCESS_TOKEN_TTL")
	}

	if c.Limits.Account < 1 || c.Limits.Address < 1 {
		env.Invalid("AUTH_LOGIN_ACCOUNT_FAILURES, AUTH_LOGIN_ADDRESS_FAILURES", "must be at least 1")
	}

	return c, env.Err()
}

func databaseURL(env *config.Env) string {
	return env.Required("AUTH_DATABASE_URL")
}

func probeAddr(env *config.Env) string {
	return env.String("AUTH_HTTP_ADDR", ":8082")
}
