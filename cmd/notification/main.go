package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/theaveasso/cnpg/db"
	"github.com/theaveasso/cnpg/internal/notification"
	"github.com/theaveasso/cnpg/internal/platform/cli"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/health"
	"github.com/theaveasso/cnpg/internal/platform/httpx"
	"github.com/theaveasso/cnpg/internal/platform/logging"
	"github.com/theaveasso/cnpg/internal/platform/natsx"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
	"github.com/theaveasso/cnpg/internal/platform/telemetry"
	"github.com/theaveasso/cnpg/internal/transfer/transferevents"
	"github.com/theaveasso/cnpg/internal/wallet/walletevents"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

var version = "dev"

func main() {
	replay := flag.Bool("replay-dead-letters", false, "send the dead letters again, and exit")
	cli.Main(cli.Service{
		Name:        "notification",
		Version:     version,
		ProbeAddr:   probeAddr,
		DatabaseURL: databaseURL,
		Migrations:  db.Migrations("notification"),
		Run:         func() error { return run(*replay) },
	})
}

func run(replay bool) error {
	cfg, err := loadConfig(config.New(os.LookupEnv))
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := logging.New(os.Stdout, logging.Options{
		Service: "notification",
		Version: version,
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
	})
	slog.SetDefault(logger)
	logger.Info("starting", "env", cfg.Env, "log_level", cfg.LogLevel.String())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	stopTracing, err := telemetry.Setup(context.Background(), telemetry.Options{Service: "notification", Version: version, Env: cfg.Env})
	if err != nil {
		return err
	}
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		if err := stopTracing(flushCtx); err != nil {
			logger.Error("flush traces", "err", err)
		}
	}()

	pool, err := postgres.Open(ctx, postgres.Options{
		URL:        cfg.DBUrl,
		MaxConns:   cfg.DBMaxConns,
		Migrations: db.Migrations("notification"),
		Migrate:    cfg.MigrateOnStart,
	})
	if err != nil {
		return err
	}
	defer pool.Close()

	notifier := notification.NewNotifier(
		notification.NewStore(pool),
		notification.NewCachedUsers(notification.AuthUsers{BaseURL: cfg.AuthURL, Client: &http.Client{
			Timeout:   5 * time.Second,
			Transport: otelhttp.NewTransport(http.DefaultTransport),
		}}, time.Minute),
		notification.SMTP{Addr: cfg.SMTPAddr, From: "no-reply@cnpg.example"},
		logger,
	)
	if replay {
		n, err := notifier.Replay(ctx)
		if err != nil {
			return fmt.Errorf("replay dead letters: %w", err)
		}
		logger.Info("dead letters replayed", "sent", n)
		return nil
	}

	nc, err := natsx.Connect(cfg.NatsUrl, "notification", logger)
	if err != nil {
		return err
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		return fmt.Errorf("jetstream: %w", err)
	}

	for _, stream := range []jetstream.StreamConfig{transferevents.StreamConfig(), walletevents.StreamConfig()} {
		if err := natsx.EnsureStream(ctx, js, stream); err != nil {
			return err
		}
	}
	for stream, subject := range map[string]string{
		transferevents.Stream: "transfer.>",
		walletevents.Stream:   walletevents.TransferCompleted,
	} {
		cc, err := notifier.Consume(ctx, js, stream, subject)
		if err != nil {
			return err
		}
		defer func() {
			cc.Drain()
			<-cc.Closed()
		}()
	}

	// Its work arrives through NATS, so without NATS it isn't ready.
	probes := health.New(logger,
		health.Require("postgres", pool.Ping),
		health.Require("nats", natsx.Connected(nc)),
	)
	mux := http.NewServeMux()
	probes.Register(mux)
	mux.Handle("GET /metrics", promhttp.Handler())

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           httpx.Chain(httpx.Routes(mux), httpx.Observe(), httpx.RequestID, httpx.Recover(logger)),
		ReadHeaderTimeout: 5 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
	logger.Info("notification listening", "addr", cfg.HTTPAddr)
	return httpx.Serve(probes.Drain(ctx, cfg.DrainDelay), srv, cfg.ShutdownTimeout)
}
