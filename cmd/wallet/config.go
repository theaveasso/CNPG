package main

import (
	"log/slog"
	"net/url"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/cli"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/logging"
)

type Config struct {
	Env             string
	HTTPAddr        string // metrics and probes
	InternalAddr    string // statements, for the gateway
	TLSDir          string
	GRPCAddr        string
	ShutdownTimeout time.Duration
	DrainDelay      time.Duration // how long readiness fails before the servers stop
	LogLevel        slog.Level
	LogFormat       string
	DBUrl           string
	OwnerURL        string // who runs the migrations
	DBMaxConns      int
	DBReportConns   int // for statements and reconciliations, on top of DBMaxConns
	MigrateOnStart  bool
	RedisUrl        string
	NatsUrl         string
	PublicKeyFile   string
	TransferKeyFile string
	FXRatesURL      *url.URL // empty: offline rates in dev, and no quotes in prod
	FXFallbackURL   *url.URL
	FXMaxRateAge    time.Duration
	FXQuoteTTL      time.Duration
	FXSpreadBps     int
	FXFeeBps        int
	Jobs            jobsConfig
}

type jobsConfig struct {
	ReconcileEvery  time.Duration
	ReconcileAt     time.Duration // how far into each period: 2h, once a day, is 02:00 UTC
	BalancesEvery   time.Duration
	OutboxRetention time.Duration
}

func loadConfig(env *config.Env) (Config, error) {
	c := Config{
		Env:             env.OneOf("APP_ENV", "dev", "dev", "prod"),
		HTTPAddr:        probeAddr(env),
		InternalAddr:    env.String("WALLET_INTERNAL_ADDR", ":9091"),
		TLSDir:          env.String("WALLET_TLS_DIR", "secrets/tls/wallet"),
		GRPCAddr:        env.String("WALLET_GRPC_ADDR", ":9081"),
		ShutdownTimeout: env.Duration("WALLET_SHUTDOWN_TIMEOUT", 10*time.Second),
		DrainDelay:      env.Duration("WALLET_DRAIN_DELAY", 0),
		DBUrl:           databaseURL(env),
		OwnerURL:        cli.OwnerURL(env, "wallet"),
		DBMaxConns:      env.Int("WALLET_DB_MAX_CONNS", 10),
		DBReportConns:   env.Int("WALLET_DB_REPORT_CONNS", 4),
		RedisUrl:        env.Required("WALLET_REDIS_URL"),
		NatsUrl:         env.Required("WALLET_NATS_URL"),
		LogLevel:        config.Parse(env, "LOG_LEVEL", slog.LevelDebug, logging.ParseLevel),
		PublicKeyFile:   env.Required("WALLET_AUTH_PUBLIC_KEY_FILE"),
		TransferKeyFile: env.Required("WALLET_TRANSFER_PUBLIC_KEY_FILE"),
		FXRatesURL:      config.Parse(env, "WALLET_FX_RATES_URL", nil, url.Parse),
		FXFallbackURL:   config.Parse(env, "WALLET_FX_FALLBACK_URL", nil, url.Parse),
		FXMaxRateAge:    env.Duration("WALLET_FX_MAX_RATE_AGE", time.Hour),
		FXQuoteTTL:      env.Duration("WALLET_FX_QUOTE_TTL", 30*time.Second),
		FXSpreadBps:     env.Int("WALLET_FX_SPREAD_BPS", 25),
		FXFeeBps:        env.Int("WALLET_FX_FEE_BPS", 50),
		Jobs:            loadJobs(env),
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
	if c.DBReportConns < 1 || c.DBReportConns > 100 {
		env.Invalid("WALLET_DB_REPORT_CONNS", "must be between 1 and 100")
	}
	c.checkFX(env)
	return c, env.Err()
}

func (c Config) checkFX(env *config.Env) {
	for key, u := range map[string]*url.URL{"WALLET_FX_RATES_URL": c.FXRatesURL, "WALLET_FX_FALLBACK_URL": c.FXFallbackURL} {
		switch {
		case u == nil:
		case u.Host == "" || (u.Scheme != "http" && u.Scheme != "https"):
			env.Invalid(key, "must be an http or https URL")
		case u.Scheme == "http" && c.Env == "prod":
			env.Invalid(key, "must be https in prod: whoever changes a rate can take our money")
		}
	}
	if c.FXFallbackURL != nil && c.FXRatesURL == nil {
		env.Invalid("WALLET_FX_FALLBACK_URL", "needs WALLET_FX_RATES_URL")
	}
	if c.FXMaxRateAge <= 0 {
		env.Invalid("WALLET_FX_MAX_RATE_AGE", "must be more than 0")
	}
	if c.FXQuoteTTL < time.Second || c.FXQuoteTTL > 15*time.Minute {
		env.Invalid("WALLET_FX_QUOTE_TTL", "must be between 1s and 15m")
	}
	for key, bps := range map[string]int{"WALLET_FX_SPREAD_BPS": c.FXSpreadBps, "WALLET_FX_FEE_BPS": c.FXFeeBps} {
		if bps < 0 || bps > 1000 {
			env.Invalid(key, "must be between 0 and 1000, which is 10%")
		}
	}
}

func loadJobs(env *config.Env) jobsConfig {
	c := jobsConfig{
		ReconcileEvery:  env.Duration("WALLET_RECONCILE_EVERY", 24*time.Hour),
		ReconcileAt:     env.Duration("WALLET_RECONCILE_AT", 2*time.Hour),
		BalancesEvery:   env.Duration("WALLET_BALANCES_EVERY", 5*time.Minute),
		OutboxRetention: env.Duration("WALLET_OUTBOX_RETENTION", 7*24*time.Hour),
	}
	if c.ReconcileEvery < time.Second {
		env.Invalid("WALLET_RECONCILE_EVERY", "must be at least 1s")
	}
	if c.ReconcileAt < 0 {
		env.Invalid("WALLET_RECONCILE_AT", "must not be negative")
	}
	if c.BalancesEvery < time.Second {
		env.Invalid("WALLET_BALANCES_EVERY", "must be at least 1s")
	}
	if c.OutboxRetention < time.Hour {
		env.Invalid("WALLET_OUTBOX_RETENTION", "must be at least 1h")
	}
	return c
}

func databaseURL(env *config.Env) string {
	return env.Required("WALLET_DATABASE_URL")
}

func probeAddr(env *config.Env) string {
	return env.String("WALLET_HTTP_ADDR", ":8081")
}
