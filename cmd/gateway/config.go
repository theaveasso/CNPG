package main

import (
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/logging"
)

// Config is everything the gateway reads from its environment.
type Config struct {
	Env             string // dev or prod
	HTTPAddr        string
	MetricsAddr     string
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
	AuthURL         *url.URL
	WebhookURL      *url.URL
	WalletURL       *url.URL
}

func loadConfig(env *config.Env) (Config, error) {
	c := Config{
		Env:             env.OneOf("APP_ENV", "dev", "dev", "prod"),
		HTTPAddr:        env.String("GATEWAY_HTTP_ADDR", ":8080"),
		MetricsAddr:     probeAddr(env),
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
		AuthURL:         config.Parse(env, "GATEWAY_AUTH_URL", &url.URL{Scheme: "http", Host: "localhost:8082"}, url.Parse),
		WebhookURL:      config.Parse(env, "GATEWAY_WEBHOOK_URL", &url.URL{Scheme: "http", Host: "localhost:8085"}, url.Parse),
		WalletURL:       config.Parse(env, "GATEWAY_WALLET_URL", &url.URL{Scheme: "http", Host: "localhost:8081"}, url.Parse),
	}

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
