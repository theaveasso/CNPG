package main

import (
	"log/slog"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/logging"
)

type Config struct {
	Env             string
	GRPCAddr        string
	MetricsAddr     string
	ShutdownTimeout time.Duration
	DrainDelay      time.Duration // how long readiness fails before the servers stop
	LogLevel        slog.Level
	LogFormat       string
	DBUrl           string
	DBMaxConns      int
	MigrateOnStart  bool
	WalletAddr      string
	NatsUrl         string
	PublicKeyFile   string
	PrivateKeyFile  string
}

func loadConfig(env *config.Env) (Config, error) {
	c := Config{
		Env:             env.OneOf("APP_ENV", "dev", "dev", "prod"),
		GRPCAddr:        env.String("TRANSFER_GRPC_ADDR", ":9083"),
		MetricsAddr:     probeAddr(env),
		ShutdownTimeout: env.Duration("TRANSFER_SHUTDOWN_TIMEOUT", 15*time.Second),
		DrainDelay:      env.Duration("TRANSFER_DRAIN_DELAY", 0),
		LogLevel:        config.Parse(env, "LOG_LEVEL", slog.LevelDebug, logging.ParseLevel),
		DBUrl:           databaseURL(env),
		DBMaxConns:      env.Int("TRANSFER_DB_MAX_CONNS", 10),
		WalletAddr:      env.String("TRANSFER_WALLET_ADDR", "dns:///localhost:9081"),
		PublicKeyFile:   env.Required("TRANSFER_AUTH_PUBLIC_KEY_FILE"),
		PrivateKeyFile:  env.Required("TRANSFER_PRIVATE_KEY_FILE"),
		NatsUrl:         env.Required("TRANSFER_NATS_URL"),
	}

	c.MigrateOnStart = env.Bool("MIGRATE_ON_START", c.Env == "dev")

	format := "text"
	if c.Env == "prod" {
		format = "json"
	}
	c.LogFormat = env.OneOf("LOG_FORMAT", format, "text", "json")

	if c.DBMaxConns < 1 || c.DBMaxConns > 100 {
		env.Invalid("TRANSFER_DB_MAX_CONNS", "must be between 1 and 100")
	}
	return c, env.Err()
}

func databaseURL(env *config.Env) string {
	return env.Required("TRANSFER_DATABASE_URL")
}

func probeAddr(env *config.Env) string {
	return env.String("TRANSFER_METRICS_ADDR", ":8083")
}
