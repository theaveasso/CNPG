package main

import (
	"log/slog"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/logging"
)

type Config struct {
	Env             string // dev or prod
	HTTPAddr        string
	ShutdownTimeout time.Duration
	LogLevel        slog.Level
	LogFormat       string
	DBURL           string
	DBMaxConns      int
	NatsURL         string
	PrivateKeyFile  string
	AccessTTL       time.Duration
	RefreshTTL      time.Duration
}

func loadConfig(env *config.Env) (Config, error) {
	c := Config{
		Env:             env.OneOf("APP_ENV", "dev", "dev", "prod"),
		HTTPAddr:        env.String("AUTH_HTTP_ADDR", ":8082"),
		ShutdownTimeout: env.Duration("AUTH_SHUTDOWN_TIMEOUT", 10*time.Second),
		LogLevel:        config.Parse(env, "LOG_LEVEL", slog.LevelDebug, logging.ParseLevel),
		DBURL:           env.Required("AUTH_DATABASE_URL"),
		DBMaxConns:      env.Int("AUTH_DB_MAX_CONNS", 10),
		NatsURL:         env.Required("AUTH_NATS_URL"),
		PrivateKeyFile:  env.Required("AUTH_PRIVATE_KEY_FILE"),
		AccessTTL:       env.Duration("AUTH_ACCESS_TOKEN_TTL", 15*time.Minute),
		RefreshTTL:      env.Duration("AUTH_REFRESH_TOKEN_TTL", 30*24*time.Hour),
	}

	format := "text"
	if c.Env == "prod" {
		format = "json"
	}
	c.LogFormat = env.OneOf("LOG_FORMAT", format, "text", "json")

	if c.DBMaxConns < 1 || c.DBMaxConns > 100 {
		env.Invalid("AUTH_DB_MAX_CONNS", "must be between 1 and 100")
	}

	if c.AccessTTL < time.Minute || c.AccessTTL > time.Hour {
		env.Invalid("AUTH_ACCESS_TOKEN_TTL", "must be between 1m and 1h")
	}
	if c.RefreshTTL <= c.AccessTTL {
		env.Invalid("AUTH_REFRESH_TOKEN_TTL", "must be longer than AUTH_ACCESS_TOKEN_TTL")
	}

	return c, env.Err()
}
