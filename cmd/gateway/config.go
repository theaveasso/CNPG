package main

import (
	"log/slog"
	"strings"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/clientip"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/logging"
)

// Config is everything the gateway reads from its environment.
type Config struct {
	Env             string // dev or prod
	HTTPAddr        string
	MetricsAddr     string
	InternalAddr    string // the profiler
	ShutdownTimeout time.Duration
	DrainDelay      time.Duration // how long readiness fails before the servers stop
	LogLevel        slog.Level
	LogFormat       string
	WalletAddr      string
	TransferAddr    string
	RedisURL        string
	PublicKeyFile   string
	IPLimit         int
	UserLimit       int
	Origins         []string
	AuthAddr        string // host:port
	WebhookAddr     string // host:port
	WalletHTTPAddr  string // host:port
	TLSDir          string
	TrustedProxies  clientip.Proxies // may say who the client is
}

func loadConfig(env *config.Env) (Config, error) {
	c := Config{
		Env:             env.OneOf("APP_ENV", "dev", "dev", "prod"),
		HTTPAddr:        env.String("GATEWAY_HTTP_ADDR", ":8080"),
		MetricsAddr:     probeAddr(env),
		InternalAddr:    env.String("GATEWAY_INTERNAL_ADDR", ":9088"),
		ShutdownTimeout: env.Duration("GATEWAY_SHUTDOWN_TIMEOUT", 10*time.Second),
		DrainDelay:      env.Duration("GATEWAY_DRAIN_DELAY", 0),
		LogLevel:        config.Parse(env, "LOG_LEVEL", slog.LevelInfo, logging.ParseLevel),
		WalletAddr:      env.String("GATEWAY_WALLET_ADDR", "dns:///localhost:9081"),
		TransferAddr:    env.String("GATEWAY_TRANSFER_ADDR", "dns:///localhost:9083"),
		RedisURL:        env.String("GATEWAY_REDIS_URL", "redis://localhost:6379/0"),
		PublicKeyFile:   env.Required("GATEWAY_AUTH_PUBLIC_KEY_FILE"),
		IPLimit:         env.Int("GATEWAY_IP_LIMIT", 20),
		UserLimit:       env.Int("GATEWAY_USER_LIMIT", 120),
		Origins:         strings.Split(env.String("GATEWAY_CORS_ORIGINS", "http://localhost:5173"), ","),
		AuthAddr:        env.String("GATEWAY_AUTH_ADDR", "localhost:9082"),
		WebhookAddr:     env.String("GATEWAY_WEBHOOK_ADDR", "localhost:9085"),
		WalletHTTPAddr:  env.String("GATEWAY_WALLET_HTTP_ADDR", "localhost:9091"),
		TLSDir:          env.String("GATEWAY_TLS_DIR", "secrets/tls/gateway"),
		TrustedProxies:  config.Parse(env, "GATEWAY_TRUSTED_PROXIES", nil, clientip.ParseProxies),
	}
	env.Retired("GATEWAY_AUTH_URL", "GATEWAY_AUTH_ADDR")
	env.Retired("GATEWAY_WEBHOOK_URL", "GATEWAY_WEBHOOK_ADDR")
	env.Retired("GATEWAY_WALLET_URL", "GATEWAY_WALLET_HTTP_ADDR")

	format := "text"
	if c.Env == "prod" {
		format = "json"
	}
	c.LogFormat = env.OneOf("LOG_FORMAT", format, "text", "json")

	if c.IPLimit < 1 || c.UserLimit < 1 {
		env.Invalid("GATEWAY_IP_LIMIT, GATEWAY_USER_LIMIT", "must be at least 1 a minute")
	}
	return c, env.Err()
}

func probeAddr(env *config.Env) string {
	return env.String("GATEWAY_METRICS_ADDR", ":9080")
}
