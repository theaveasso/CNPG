package main

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/theaveasso/cnpg/internal/platform/cli"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/webhook"
)

type Config struct {
	Env             string
	HTTPAddr        string // metrics and probes
	InternalAddr    string // the API, for the gateway
	TLSDir          string
	ShutdownTimeout time.Duration
	DrainDelay      time.Duration // how long readiness fails before the servers stop
	LogLevel        slog.Level
	LogFormat       string
	DBUrl           string
	OwnerURL        string // who runs the migrations
	DBMaxConns      int
	MigrateOnStart  bool
	NatsUrl         string
	PublicKeyFile   string
	SecretKeyFile   string
	AllowPrivate    bool
	Timeout         time.Duration
	MaxEndpoints    int
	SecretOverlap   time.Duration
	Worker          webhook.WorkerOptions
}

func loadConfig(env *config.Env) (Config, error) {
	c := Config{
		Env:             env.OneOf("APP_ENV", "dev", "dev", "prod"),
		HTTPAddr:        probeAddr(env),
		InternalAddr:    env.String("WEBHOOK_INTERNAL_ADDR", ":9085"),
		TLSDir:          env.String("WEBHOOK_TLS_DIR", "secrets/tls/webhook"),
		ShutdownTimeout: env.Duration("WEBHOOK_SHUTDOWN_TIMEOUT", 15*time.Second),
		DrainDelay:      env.Duration("WEBHOOK_DRAIN_DELAY", 0),
		LogLevel:        config.Parse(env, "LOG_LEVEL", slog.LevelInfo, logging.ParseLevel),
		DBUrl:           databaseURL(env),
		OwnerURL:        cli.OwnerURL(env, "webhook"),
		DBMaxConns:      env.Int("WEBHOOK_DB_MAX_CONNS", 10),
		NatsUrl:         env.String("WEBHOOK_NATS_URL", "nats://localhost:4222"),
		PublicKeyFile:   env.String("WEBHOOK_AUTH_PUBLIC_KEY_FILE", "secrets/auth_ed25519.pub.pem"),
		SecretKeyFile:   env.String("WEBHOOK_SECRET_KEY_FILE", "secrets/webhook.key"),
		AllowPrivate:    env.Bool("WEBHOOK_ALLOW_PRIVATE_ADDRESSES", false),
		Timeout:         env.Duration("WEBHOOK_TIMEOUT", 10*time.Second),
		MaxEndpoints:    env.Int("WEBHOOK_MAX_ENDPOINTS", 10),
		SecretOverlap:   env.Duration("WEBHOOK_SECRET_OVERLAP", 24*time.Hour),
		Worker: webhook.WorkerOptions{
			Schedule:     config.Parse(env, "WEBHOOK_RETRY_SCHEDULE", webhook.Schedule, parseSchedule),
			Concurrency:  env.Int("WEBHOOK_CONCURRENCY", 200),
			PerEndpoint:  env.Int("WEBHOOK_ENDPOINT_CONCURRENCY", 4),
			DisableAfter: env.Duration("WEBHOOK_DISABLE_AFTER", 24*time.Hour),
			Retention:    env.Duration("WEBHOOK_RETENTION", 30*24*time.Hour),
		},
	}

	c.MigrateOnStart = env.Bool("MIGRATE_ON_START", c.Env == "dev")

	format := "text"
	if c.Env == "prod" {
		format = "json"
	}
	c.LogFormat = env.OneOf("LOG_FORMAT", format, "text", "json")

	if c.DBMaxConns < 1 || c.DBMaxConns > 100 {
		env.Invalid("WEBHOOK_DB_MAX_CONNS", "must be between 1 and 100")
	}
	if c.AllowPrivate && c.Env == "prod" {
		env.Invalid("WEBHOOK_ALLOW_PRIVATE_ADDRESSES", "is for local development, and APP_ENV is prod")
	}
	if c.Timeout <= 0 || c.Timeout > webhook.MaxTimeout {
		env.Invalid("WEBHOOK_TIMEOUT", fmt.Sprintf("must be more than 0s, and at most %s", webhook.MaxTimeout))
	}
	if c.MaxEndpoints < 1 {
		env.Invalid("WEBHOOK_MAX_ENDPOINTS", "must be at least 1")
	}
	if c.SecretOverlap < 0 || c.SecretOverlap > webhook.MaxSecretOverlap {
		env.Invalid("WEBHOOK_SECRET_OVERLAP", fmt.Sprintf("must be between 0s and %s", webhook.MaxSecretOverlap))
	}
	if c.Worker.Concurrency < 1 || c.Worker.PerEndpoint < 1 {
		env.Invalid("WEBHOOK_CONCURRENCY, WEBHOOK_ENDPOINT_CONCURRENCY", "must be at least 1")
	}
	if c.Worker.DisableAfter <= 0 {
		env.Invalid("WEBHOOK_DISABLE_AFTER", "must be more than 0s")
	}
	var retries time.Duration
	for _, wait := range c.Worker.Schedule {
		retries += wait
	}
	if c.Worker.Retention <= retries {
		env.Invalid("WEBHOOK_RETENTION", fmt.Sprintf("must be longer than all the retries, %s", retries))
	}
	return c, env.Err()
}

func databaseURL(env *config.Env) string {
	return env.Required("WEBHOOK_DATABASE_URL")
}

func probeAddr(env *config.Env) string {
	return env.String("WEBHOOK_HTTP_ADDR", ":8085")
}

// parseSchedule reads the waits between attempts, like 5s,1m,1h.
func parseSchedule(s string) ([]time.Duration, error) {
	var waits []time.Duration
	for field := range strings.SplitSeq(s, ",") {
		d, err := time.ParseDuration(strings.TrimSpace(field))
		if err != nil {
			return nil, err
		}
		if d < 0 {
			return nil, errors.New("negative wait")
		}
		waits = append(waits, d)
	}
	return waits, nil
}
