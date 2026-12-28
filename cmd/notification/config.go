package main

import (
	"log/slog"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/logging"
)

type Config struct {
	Env             string
	HTTPAddr        string
	ShutdownTimeout time.Duration
	LogLevel        slog.Level
	LogFormat       string
	DBUrl           string
	DBMaxConns      int
	NatsUrl         string
	SMTPAddr        string
	SMTPFrom        string
	SMTPUsername    string
	SMTPPassword    string
}

func loadConfig(env *config.Env) (Config, error) {
	c := Config{
		Env:             env.OneOf("APP_ENV", "dev", "dev", "prod"),
		HTTPAddr:        env.String("NOTIFICATION_HTTP_ADDR", ":8084"),
		ShutdownTimeout: env.Duration("NOTIFICATION_SHUTDOWN_TIMEOUT", 15*time.Second),
		LogLevel:        config.Parse(env, "LOG_LEVEL", slog.LevelDebug, logging.ParseLevel),
		DBUrl:           env.Required("NOTIFICATION_DATABASE_URL"),
		DBMaxConns:      env.Int("NOTIFICATION_DB_MAX_CONNS", 10),
		NatsUrl:         env.Required("NOTIFICATION_NATS_URL"),
		SMTPAddr:        env.Required("NOTIFICATION_SMTP_ADDR"),
		SMTPFrom:        env.Required("NOTIFICATION_SMTP_FROM"),
		SMTPUsername:    env.String("NOTIFICATION_SMTP_USERNAME", ""),
		SMTPPassword:    env.String("NOTIFICATION_SMTP_PASSWORD", ""),
	}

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
