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
	GRPCAddr        string
	ShutdownTimeout time.Duration
	DrainDelay      time.Duration // how long readiness fails before the servers stop
	LogLevel        slog.Level
	LogFormat       string
	DBUrl           string
	DBMaxConns      int
	MigrateOnStart  bool
	RedisUrl        string
	NatsUrl         string
	PublicKeyFile   string
	TransferKeyFile string
}

func loadConfig(env *config.Env) (Config, error) {
	c := Config{
		Env:             env.OneOf("APP_ENV", "dev", "dev", "prod"),
		HTTPAddr:        probeAddr(env),
		GRPCAddr:        env.String("WALLET_GRPC_ADDR", ":9081"),
		ShutdownTimeout: env.Duration("WALLET_SHUTDOWN_TIMEOUT", 10*time.Second),
		DrainDelay:      env.Duration("WALLET_DRAIN_DELAY", 0),
		DBUrl:           databaseURL(env),
		DBMaxConns:      env.Int("WALLET_DB_MAX_CONNS", 10),
		RedisUrl:        env.Required("WALLET_REDIS_URL"),
		NatsUrl:         env.Required("WALLET_NATS_URL"),
		LogLevel:        config.Parse(env, "LOG_LEVEL", slog.LevelDebug, logging.ParseLevel),
		PublicKeyFile:   env.Required("WALLET_AUTH_PUBLIC_KEY_FILE"),
		TransferKeyFile: env.Required("WALLET_TRANSFER_PUBLIC_KEY_FILE"),
	}

	c.MigrateOnStart = env.Bool("MIGRATE_ON_START", c.Env == "dev")

	format := "text"
	if c.Env == "prod" {
		format = "json"
	}
	c.LogFormat = env.OneOf("LOG_FORMAT", format, "text", "json")

	if c.DBMaxConns < 1 || c.DBMaxConns > 100 {
		env.Invalid("WALLET_DB_MAX_CONNS", "must be between 1 and 100")
	}
	return c, env.Err()
}

func databaseURL(env *config.Env) string {
	return env.Required("WALLET_DATABASE_URL")
}

func probeAddr(env *config.Env) string {
	return env.String("WALLET_HTTP_ADDR", ":8081")
}
