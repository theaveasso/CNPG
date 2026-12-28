package main

import (
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/transfer/risk"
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
	RedisURL        string
	Limits          risk.Limits
	Rates           risk.Rates
	ReviewTimeout   time.Duration // then a transfer in review fails
	Reviewers       []uuid.UUID   // users who may review transfers
}

func loadConfig(env *config.Env) (Config, error) {
	limits := risk.DefaultLimits()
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
		RedisURL:        env.String("TRANSFER_REDIS_URL", "redis://localhost:6379/0"),
		Limits: risk.Limits{
			MaxCount:       env.Int("TRANSFER_RISK_MAX_COUNT", limits.MaxCount),
			CountWindow:    env.Duration("TRANSFER_RISK_COUNT_WINDOW", limits.CountWindow),
			MaxAmount:      int64(env.Int("TRANSFER_RISK_MAX_AMOUNT", int(limits.MaxAmount))),
			AmountWindow:   env.Duration("TRANSFER_RISK_AMOUNT_WINDOW", limits.AmountWindow),
			ReviewAbove:    int64(env.Int("TRANSFER_RISK_REVIEW_ABOVE", int(limits.ReviewAbove))),
			FirstTimeAbove: int64(env.Int("TRANSFER_RISK_FIRST_TIME_ABOVE", int(limits.FirstTimeAbove))),
			NewWalletAge:   env.Duration("TRANSFER_RISK_NEW_WALLET_AGE", limits.NewWalletAge),
		},
		Rates:         config.Parse(env, "TRANSFER_RISK_USD_RATES", risk.DefaultRates(), risk.ParseRates),
		ReviewTimeout: env.Duration("TRANSFER_REVIEW_TIMEOUT", 24*time.Hour),
		Reviewers:     config.Parse(env, "TRANSFER_REVIEWERS", nil, parseReviewers),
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
	if err := c.Limits.Check(); err != nil {
		env.Invalid("TRANSFER_RISK_*", err.Error())
	}
	if c.ReviewTimeout < time.Second {
		env.Invalid("TRANSFER_REVIEW_TIMEOUT", "must be at least 1s")
	}
	return c, env.Err()
}

func parseReviewers(list string) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	for s := range strings.SplitSeq(list, ",") {
		id, err := uuid.Parse(strings.TrimSpace(s))
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func databaseURL(env *config.Env) string {
	return env.Required("TRANSFER_DATABASE_URL")
}

func probeAddr(env *config.Env) string {
	return env.String("TRANSFER_METRICS_ADDR", ":8083")
}
