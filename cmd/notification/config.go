package main

import (
	"log/slog"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/cli"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/logging"
)

type Config struct {
	Env             string
	HTTPAddr        string
	InternalAddr    string // the profiler
	ShutdownTimeout time.Duration
	DrainDelay      time.Duration // how long readiness fails before the servers stop
	LogLevel        slog.Level
	LogFormat       string
	DBUrl           string
	OwnerURL        string // who runs the migrations
	DBMaxConns      int
	MigrateOnStart  bool
	NatsUrl         string
	SMTPAddr        string
	AuthAddr        string // host:port of the auth service
	TLSDir          string
}

func loadConfig(env *config.Env) (Config, error) {
	c := Config{
		Env:             env.OneOf("APP_ENV", "dev", "dev", "prod"),
		HTTPAddr:        probeAddr(env),
		InternalAddr:    env.String("NOTIFICATION_INTERNAL_ADDR", ":9084"),
		ShutdownTimeout: env.Duration("NOTIFICATION_SHUTDOWN_TIMEOUT", 15*time.Second),
		DrainDelay:      env.Duration("NOTIFICATION_DRAIN_DELAY", 0),
		LogLevel:        config.Parse(env, "LOG_LEVEL", slog.LevelDebug, logging.ParseLevel),
		DBUrl:           databaseURL(env),
		OwnerURL:        cli.OwnerURL(env, "notification"),
		DBMaxConns:      env.Int("NOTIFICATION_DB_MAX_CONNS", 10),
		NatsUrl:         env.Required("NOTIFICATION_NATS_URL"),
		SMTPAddr:        env.Required("NOTIFICATION_SMTP_ADDR"),
		AuthAddr:        env.String("NOTIFICATION_AUTH_ADDR", "localhost:9082"),
		TLSDir:          env.String("NOTIFICATION_TLS_DIR", "secrets/tls/notification"),
	}
	env.Retired("NOTIFICATION_AUTH_URL", "NOTIFICATION_AUTH_ADDR")

	c.MigrateOnStart = env.Bool("MIGRATE_ON_START", c.Env == "dev")

	format := "text"
	if c.Env == "prod" {
		format = "json"
	}
	c.LogFormat = env.OneOf("LOG_FORMAT", format, "text", "json")

	if c.DBMaxConns < 1 || c.DBMaxConns > 100 {
		env.Invalid("NOTIFICATION_DB_MAX_CONNS", "must be between 1 and 100")
	}
	return c, env.Err()
}

func databaseURL(env *config.Env) string {
	return env.Required("NOTIFICATION_DATABASE_URL")
}

func probeAddr(env *config.Env) string {
	return env.String("NOTIFICATION_HTTP_ADDR", ":8084")
}
